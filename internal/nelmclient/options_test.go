package nelmclient

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/werf/nelm/v2/pkg/common"
)

// TestActionOptions_PinNelmV1Behavior pins every option build of a nelm
// action that fetches or renders a chart (Plan, Install, Render, Template)
// and the uninstall to the options whose nelm v2 defaults differ from nelm
// v1's behavior:
//
//   - DockerConfig is ~/.docker (common.DefaultDockerConfig, through
//     dockerConfigDir). nelm v2 reads the registry credentials file
//     DockerConfig/config.json, so with DockerConfig unset it reads
//     ./config.json: a config.json in Terraform's working directory (the
//     root module) would be read before ~/.docker/config.json, and one that
//     is no Docker configuration would fail the action. nelm v1 read
//     ~/.docker/config.json. A configured registries block still wins
//     (RegistryCredentialsPath).
//   - DefaultDeletePropagation is Foreground (nelm v2: Background).
//   - DropInvalidAnnotationsAndLabels: nelm v1 dropped a non-string
//     annotation or label value with a warning; nelm v2 fails the render.
//   - NoResourceValidation: nelm v1 did not validate rendered resources
//     against its built-in schemas.
//   - DefaultPatchesDisable: nelm v1 read no patches.yaml.
func TestActionOptions_PinNelmV1Behavior(t *testing.T) {
	dockerDir := t.TempDir()

	orig := common.DefaultDockerConfig
	common.DefaultDockerConfig = dockerDir
	t.Cleanup(func() { common.DefaultDockerConfig = orig })

	c := NewClient(Config{})
	spec := ReleaseSpec{Name: "app", Namespace: "apps", Version: "1.0.0", HistoryLimit: 7, StorageDriver: "secret"}
	repo := chartRepoOptions("", time.Minute)
	values := common.ValuesOptions{}
	opDir := t.TempDir()

	for _, registryConfig := range []string{"", "/op/registries.json"} {
		plan := c.planInstallOptions(spec, "/chart", repo, values, registryConfig, opDir, time.Minute)
		install := c.installOptions(spec, "/chart", repo, values, registryConfig, opDir, time.Minute)
		render := renderOptions(spec, "/chart", repo, values, registryConfig, opDir)

		for name, got := range map[string]struct {
			dockerConfig, registryCredentials string
			dropInvalid, patchesDisable       bool
		}{
			"plan":    {plan.DockerConfig, plan.RegistryCredentialsPath, plan.DropInvalidAnnotationsAndLabels, plan.DefaultPatchesDisable},
			"install": {install.DockerConfig, install.RegistryCredentialsPath, install.DropInvalidAnnotationsAndLabels, install.DefaultPatchesDisable},
			"render":  {render.DockerConfig, render.RegistryCredentialsPath, render.DropInvalidAnnotationsAndLabels, render.DefaultPatchesDisable},
		} {
			if got.dockerConfig != dockerDir {
				t.Errorf("%s (registries %q): DockerConfig = %q, want %q", name, registryConfig, got.dockerConfig, dockerDir)
			}

			if got.registryCredentials != registryConfig {
				t.Errorf("%s: RegistryCredentialsPath = %q, want the per-op registries file %q", name, got.registryCredentials, registryConfig)
			}

			if !got.dropInvalid {
				t.Errorf("%s: DropInvalidAnnotationsAndLabels is off", name)
			}

			if !got.patchesDisable {
				t.Errorf("%s: DefaultPatchesDisable is off", name)
			}
		}

		for name, rt := range map[string]common.ReleaseInstallRuntimeOptions{
			"plan":    plan.ReleaseInstallRuntimeOptions,
			"install": install.ReleaseInstallRuntimeOptions,
		} {
			if rt.DefaultDeletePropagation != "Foreground" {
				t.Errorf("%s: DefaultDeletePropagation = %q, want Foreground", name, rt.DefaultDeletePropagation)
			}

			if !rt.NoResourceValidation {
				t.Errorf("%s: NoResourceValidation is off", name)
			}

			if rt.ReleaseStorageDriver != spec.StorageDriver {
				t.Errorf("%s: ReleaseStorageDriver = %q, want %q", name, rt.ReleaseStorageDriver, spec.StorageDriver)
			}
		}

		if install.ReleaseHistoryLimit != spec.HistoryLimit {
			t.Errorf("install: ReleaseHistoryLimit = %d, want %d", install.ReleaseHistoryLimit, spec.HistoryLimit)
		}
	}

	uninstall := c.uninstallOptions("secret", opDir, time.Minute)

	if uninstall.DefaultDeletePropagation != "Foreground" {
		t.Errorf("uninstall: DefaultDeletePropagation = %q, want Foreground", uninstall.DefaultDeletePropagation)
	}

	if !uninstall.DefaultPatchesDisable {
		t.Error("uninstall: DefaultPatchesDisable is off")
	}
}

// TestRegistryCredentialsPath_DefaultsToDockerConfig pins the credentials
// file the provider's own chart download (fetchChart) reads when no
// registries block is configured: DockerConfig/config.json, as nelm's
// actions read it with the DockerConfig the provider passes them.
func TestRegistryCredentialsPath_DefaultsToDockerConfig(t *testing.T) {
	dockerDir := t.TempDir()

	orig := common.DefaultDockerConfig
	common.DefaultDockerConfig = dockerDir
	t.Cleanup(func() { common.DefaultDockerConfig = orig })

	if got, want := registryCredentialsPath(""), filepath.Join(dockerDir, "config.json"); got != want {
		t.Errorf("registryCredentialsPath(\"\") = %q, want %q", got, want)
	}

	if got := registryCredentialsPath("/op/registries.json"); got != "/op/registries.json" {
		t.Errorf("registryCredentialsPath with registries = %q, want the registries file", got)
	}
}

// TestNormalizeKubeVersion pins nelm v1's kube_version handling: nelm v1
// parsed the version and passed "v" plus the full version on, so v1.30
// rendered .Capabilities.KubeVersion as v1.30.0; nelm v2 passes the string
// through as given. No kube_version is nelm v1's default, v1.20.0, not nelm
// v2's.
func TestNormalizeKubeVersion(t *testing.T) {
	if common.DefaultLocalKubeVersion == defaultKubeVersion {
		t.Logf("nelm's offline default is %s again; defaultKubeVersion may be dropped", defaultKubeVersion)
	}

	for in, want := range map[string]string{
		"":              "v1.20.0",
		"v1.30":         "v1.30.0",
		"1.30":          "v1.30.0",
		"1.30.2":        "v1.30.2",
		"v1.31.0-gke.1": "v1.31.0-gke.1",
		"not-a-version": "not-a-version",
	} {
		if got := normalizeKubeVersion(in); got != want {
			t.Errorf("normalizeKubeVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
