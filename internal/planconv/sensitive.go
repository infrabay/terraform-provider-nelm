package planconv

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/resource"
	"github.com/werf/nelm/v2/pkg/resource/spec"
)

// sensitivePathsFor returns the jsonpath-style sensitive paths that
// NormalizeUnstructured must redact for a resource of the given
// GroupVersionKind carrying the given annotations.
//
// It is a thin, pure wrapper around nelm's own resource.GetSensitiveInfo
// (which honors the werf.io/sensitive / werf.io/sensitive-paths annotations
// and nelm's default "Secrets are sensitive" rule), with three deliberate
// overrides:
//
//  1. A core/v1 Secret's data/stringData is redacted UNCONDITIONALLY — even
//     when a (possibly third-party) chart sets werf.io/sensitive: "false" to
//     opt out of nelm's own redaction. nelm's CLI diff is ephemeral, but this
//     provider persists the resources map durably into terraform.tfstate and
//     prints it in `terraform plan` output/CI logs, so honoring an in-chart
//     opt-out would write trivially-decodable base64 credentials to durable
//     state. A Secret's data is sensitive by definition; the opt-out is
//     ignored here on purpose. This also subsumes nelm's default-Secret case
//     below (whose HideAll skeleton we would otherwise have to override):
//     returning explicit paths routes them through RedactSensitiveData to
//     deterministic "<hidden N sensitive bytes, hash sha256[:12]>"
//     placeholders, so a changed key/value still shows as drift, nothing
//     leaks, and the collapse-to-skeleton HideAll shape (which would hide a
//     changed key alongside a changed value) is avoided.
//
//  2. A non-Secret kind annotated werf.io/sensitive=true without
//     werf.io/sensitive-paths keeps the whole-object HideAll skeleton (nelm
//     v1's answer): it is the safe default for a kind with no known field
//     layout, and the resulting NormalizeUnstructured output is still
//     deterministic and free of cleartext.
//
//  3. Only paths from an explicit werf.io/sensitive-paths annotation are
//     taken from nelm verbatim. nelm v2 answers werf.io/sensitive=true and
//     the default Secret with data.* and stringData.* (nelm v1 did so only
//     under its field-sensitive and preview-v2 feature gates): passed
//     through, that would expose a sensitive CR's spec, which has no data
//     field, and redact Secret data a second time.
//
// Before any of this, legacySensitiveAnnotations folds every key nelm v1
// recognised as werf.io/sensitive or werf.io/sensitive-paths into the
// canonical key, so a spelling nelm v2 no longer matches (werf-io/sensitive)
// still redacts what it redacted before.
func sensitivePathsFor(gvk schema.GroupVersionKind, annotations map[string]string) []string {
	annotations = legacySensitiveAnnotations(annotations)
	info := resource.GetSensitiveInfo(gvk.GroupKind(), annotations)
	custom := hasSensitivePathsAnnotation(annotations)

	// Core/v1 Secret: always redact data/stringData, regardless of any
	// werf.io/sensitive opt-out annotation. Guarded on the empty (core) group
	// so a custom CRD that merely happens to be named "Secret" is not swept in.
	if gvk.Group == "" && gvk.Kind == "Secret" {
		paths := []string{"data.*", "stringData.*"}

		// Also honor an explicit werf.io/sensitive-paths annotation IN ADDITION
		// (never the HideAll skeleton — we keep field-level visibility). Only
		// that annotation's paths are unioned: nelm's own default answer for a
		// Secret is data.*/stringData.* again (nelm v1: HideAll), which would
		// redact the placeholders a second time. Without
		// this a Secret that used werf.io/sensitive-paths to redact a non-data
		// field (e.g. an annotation) would leak that field.
		if custom {
			paths = append(paths, info.SensitivePaths...)
		}

		return paths
	}

	if !info.IsSensitive {
		return nil
	}

	if custom {
		return info.SensitivePaths
	}

	// werf.io/sensitive: "true" without werf.io/sensitive-paths: nelm v1's
	// HideAll answer, not nelm v2's data.*/stringData.*.
	return []string{resource.HideAll}
}

// hasSensitivePathsAnnotation reports whether annotations carry a
// werf.io/sensitive-paths annotation that GetSensitiveInfo answers from (the
// same lookup and non-empty-parse test nelm applies, so the two cannot
// disagree about which branch produced the answer).
func hasSensitivePathsAnnotation(annotations map[string]string) bool {
	_, value, found := spec.FindAnnotationOrLabelByKeyPattern(annotations, common.AnnotationKeyPatternSensitivePaths)

	return found && len(resource.ParseSensitivePaths(value)) > 0
}

// nelm v1's patterns for the two sensitivity annotations. Their dot is not
// escaped, so it matches any character: nelm v1 redacted an object annotated
// werf-io/sensitive: "true" (or werfXio/sensitive) exactly as one annotated
// werf.io/sensitive: "true". nelm v2 escapes the dot
// (common.AnnotationKeyPatternSensitive and ...SensitivePaths) and ignores the
// other spellings, which would print a formerly redacted object in plan
// output and store it in state. The provider keeps nelm v1's recognition.
var (
	legacySensitiveKey      = regexp.MustCompile(`^werf.io/sensitive$`)
	legacySensitivePathsKey = regexp.MustCompile(`^werf.io/sensitive-paths$`)
)

// legacySensitiveAnnotations returns annotations with every key matching
// nelm v1's sensitivity patterns replaced by the canonical key nelm v2
// matches. It returns annotations unchanged when no key other than the
// canonical ones matches.
//
// Several matching keys fail closed, where nelm v1 picked one of them at
// random (map order):
//
//   - werf.io/sensitive: "true" if any matching key says true. A value that
//     is not a boolean is kept, so nelm fails on it as it did in nelm v1
//     (NormalizeUnstructured turns that into an error).
//   - werf.io/sensitive-paths: the union of every matching key's paths.
func legacySensitiveAnnotations(annotations map[string]string) map[string]string {
	var sensitiveKeys, pathsKeys []string

	for key := range annotations {
		switch {
		case legacySensitiveKey.MatchString(key):
			sensitiveKeys = append(sensitiveKeys, key)
		case legacySensitivePathsKey.MatchString(key):
			pathsKeys = append(pathsKeys, key)
		}
	}

	canonicalOnly := func(keys []string, canonical string) bool {
		return len(keys) == 0 || (len(keys) == 1 && keys[0] == canonical)
	}

	if canonicalOnly(sensitiveKeys, common.AnnotationKeyHumanSensitive) &&
		canonicalOnly(pathsKeys, common.AnnotationKeyHumanSensitivePaths) {
		return annotations
	}

	slices.Sort(sensitiveKeys)
	slices.Sort(pathsKeys)

	out := make(map[string]string, len(annotations))

	for key, value := range annotations {
		if !slices.Contains(sensitiveKeys, key) && !slices.Contains(pathsKeys, key) {
			out[key] = value
		}
	}

	if len(sensitiveKeys) > 0 {
		out[common.AnnotationKeyHumanSensitive] = foldSensitiveValues(annotations, sensitiveKeys)
	}

	var paths []string

	for _, key := range pathsKeys {
		for _, path := range resource.ParseSensitivePaths(annotations[key]) {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}

	if len(paths) > 0 {
		out[common.AnnotationKeyHumanSensitivePaths] = joinSensitivePaths(paths)
	}

	return out
}

// foldSensitiveValues folds the werf.io/sensitive values under keys into one:
// the first value that is not a boolean (nelm rejects it), else "true" if any
// value is true, else "false".
func foldSensitiveValues(annotations map[string]string, keys []string) string {
	anyTrue := false

	for _, key := range keys {
		value := strings.TrimSpace(annotations[key])

		sensitive, err := strconv.ParseBool(value)
		if err != nil {
			return value
		}

		anyTrue = anyTrue || sensitive
	}

	return strconv.FormatBool(anyTrue)
}

// joinSensitivePaths is the inverse of resource.ParseSensitivePaths: it
// escapes backslashes and commas inside each path and joins them with commas.
func joinSensitivePaths(paths []string) string {
	escaper := strings.NewReplacer(`\`, `\\`, `,`, `\,`)

	escaped := make([]string, len(paths))
	for i, path := range paths {
		escaped[i] = escaper.Replace(path)
	}

	return strings.Join(escaped, ",")
}
