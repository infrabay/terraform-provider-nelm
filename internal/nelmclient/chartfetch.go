package nelmclient

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	nelmchart "github.com/werf/nelm/v2/pkg/chart"
	"github.com/werf/nelm/v2/pkg/common"
)

// maxChartRepoRequestTimeout caps one chart-repository or registry HTTP
// request (helm's own getter default). Left at zero, nelm applies no request
// timeout at all — http.Client{Timeout: 0} on a transport with no
// response-header timeout — so a server that accepts the connection and then
// stops sending hangs the fetch forever.
const maxChartRepoRequestTimeout = 2 * time.Minute

// chartRepoOptions builds the chart-repository connection options shared by
// Plan, Install and Render (both fetchChart and the nelm action get the same
// ones). repoURL is NormalizeChartRef's repository URL, never the raw
// spec.Repository: an oci:// repository is folded into the chart reference.
// timeout is the operation's timeout: one request may take at most that
// long, and never more than maxChartRepoRequestTimeout.
func chartRepoOptions(repoURL string, timeout time.Duration) common.ChartRepoConnectionOptions {
	requestTimeout := maxChartRepoRequestTimeout
	if timeout > 0 && timeout < requestTimeout {
		requestTimeout = timeout
	}

	return common.ChartRepoConnectionOptions{
		ChartRepoRequestTimeout: requestTimeout,
		ChartRepoURL:            repoURL,
	}
}

// dockerConfigDir is the Docker configuration directory every nelm action
// gets as DockerConfig: nelm's own default, ~/.docker. Left empty, nelm makes
// the registry credentials file "config.json" relative to the process's
// working directory — Terraform's root module directory — and reads that
// first: a config.json there that is not a Docker configuration fails the
// action, and one that is overrides ~/.docker/config.json. (Credentials are
// still found without it: nelm's registry client always falls back to the
// Docker store, $DOCKER_CONFIG/config.json else ~/.docker/config.json.)
// nelm v1 read ~/.docker/config.json first (common.DefaultRegistryCredentialsPath,
// which ignored DOCKER_CONFIG) and fell back to the same Docker store, so
// this keeps nelm v1's lookup exactly. A var only so tests can point it at an
// empty directory.
var dockerConfigDir = func() string { return common.DefaultDockerConfig }

// registryCredentialsPath is the Docker config.json an OCI pull reads first:
// the per-op file writeRegistryConfig wrote for the provider's registries, or
// else dockerConfigDir()'s config.json — exactly what nelm resolves from
// RegistryCredentialsPath and DockerConfig, so fetchChart and the nelm action
// authenticate alike.
func registryCredentialsPath(registryConfig string) string {
	if registryConfig != "" {
		return registryConfig
	}

	return filepath.Join(dockerConfigDir(), "config.json")
}

// fetchChart makes chartRef a local chart for the nelm action and checks it
// before nelm sees it. A remote reference is downloaded into its own
// directory under opDir and the archive's absolute path returned, which the
// caller hands to nelm as the chart: nelm treats an absolute path as a local
// chart and skips its own download. A local reference is returned unchanged.
// Either way the chart is then refused if it or any of its dependencies is a
// chart published by werf v3 or Nelm v2 (refuseWerfData), with
// buildDependencies saying whether the nelm action will build a chart
// directory's locked dependencies (Plan, Install and Render) or not
// (Template, see noDependencyBuild).
//
// The download is nelm v2's own (chart.DownloadChart, with a registry client
// built as nelm builds it, see newRegistryClient), so every reference
// resolves and authenticates as in the nelm action: oci:// (pulled by one
// manifest digest), a repository URL plus chart name (the repository's basic
// auth sent only to its own scheme and host unless pass-credentials says
// otherwise, its TLS options), and repo/name against the `helm repo add`
// config and index cache under helm's XDG directories, which stay where
// nelm reads them. nelm's provenance default applies ("never"). Into a
// per-op directory: nelm v1 downloaded into the shared helm repository cache
// under a file named only <chart>-<version>.tgz, where two operations
// fetching different charts with the same name and version (Terraform runs
// up to 10 per provider process; parallel CI jobs share a HOME) could load
// each other's archive. nelm v2 itself downloads into a private directory
// too, and only reads helm's content cache, which is keyed by the archive's
// digest.
//
// The fetch and the check are bounded by ctx, which carries the operation's
// deadline (withOperationDeadline), so they spend the same budget as the
// nelm action after them. Neither takes the context everywhere (the
// dependency build and the chart loader take none), so they run in a
// goroutine that is abandoned when the bound fires. An abandoned fetch
// writes only under opDir, which the caller's cleanup removes, and in the
// dependency cache nelm itself uses.
func fetchChart(ctx context.Context, opDir, chartRef, version string, repo common.ChartRepoConnectionOptions, registryConfig string, buildDependencies bool) (string, error) {
	type fetchResult struct {
		path string
		err  error
	}

	done := make(chan fetchResult, 1)

	go func() {
		// A panic in helm's download or load code on this goroutine would
		// otherwise crash the provider plugin, aborting every concurrent
		// resource.
		defer func() {
			if r := recover(); r != nil {
				done <- fetchResult{err: fmt.Errorf("recovered from a panic: %v\n%s", r, debug.Stack())}
			}
		}()

		path, err := prepareChart(ctx, opDir, chartRef, version, repo, registryConfig, buildDependencies)
		done <- fetchResult{path: path, err: err}
	}()

	select {
	case res := <-done:
		return res.path, res.err
	case <-ctx.Done():
		if isLocalChartRef(chartRef) {
			return "", fmt.Errorf("load chart %q: %w", chartRef, context.Cause(ctx))
		}

		return "", fmt.Errorf("download chart %q: %w", chartRef, context.Cause(ctx))
	}
}

// prepareChart is fetchChart's unbounded download and check.
func prepareChart(ctx context.Context, opDir, chartRef, version string, repo common.ChartRepoConnectionOptions, registryConfig string, buildDependencies bool) (string, error) {
	registryClient, err := newRegistryClient(chartRef, repo, registryCredentialsPath(registryConfig))
	if err != nil {
		return "", err
	}

	chartPath := chartRef

	if !isLocalChartRef(chartRef) {
		dir := filepath.Join(opDir, "chart")
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", fmt.Errorf("create chart download dir: %w", err)
		}

		chartPath, err = nelmchart.DownloadChart(ctx, chartRef, registryClient, dir, nelmchart.DownloadChartOptions{
			ChartRepoConnectionOptions: repo,
			ChartProvenanceStrategy:    common.DefaultChartProvenanceStrategy,
			ChartVersion:               version,
		})
		if err != nil {
			// Not wrapped: when the download fails, nelm's error starts
			// with "download chart <reference>". When the lookup of a
			// repository chart's URL fails first, it starts with
			// "construct chart downloader: get chart URL:", and Helm's
			// error after it names the chart only when the repository's
			// index lacks it ("<chart> not found in <repository URL>
			// repository"); an unreachable or invalid repository is named
			// by its URL alone ("looks like <repository URL> is not a
			// valid chart repository or cannot be reached").
			return "", err
		}
	}

	if err := refuseWerfData(ctx, chartPath, registryClient, buildDependencies); err != nil {
		return "", err
	}

	return chartPath, nil
}

// isLocalChartRef is nelm's local-vs-remote chart classification
// (pkg/chart/chart_render.go isLocalChart): an absolute path, or anything
// starting with "." (which covers "./" and "../").
func isLocalChartRef(chartRef string) bool {
	return filepath.IsAbs(chartRef) || strings.HasPrefix(chartRef, ".")
}
