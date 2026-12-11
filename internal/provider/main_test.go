package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/werf/nelm/v2/pkg/common"
	helmloader "github.com/werf/nelm/v2/pkg/helm/pkg/chart/loader"
)

// TestMain runs the package's tests, the acceptance tests included, with
// the home-directory locations the in-process nelm code writes or must not
// read pointed into one temp dir, removed afterwards:
//
//   - The Docker configuration nelm's registry client reads on every
//     render: DOCKER_CONFIG, and common.DefaultDockerConfig, which nelm
//     resolves to ~/.docker when its package is initialized, before any
//     test can set the environment (as in internal/nelmclient's TestMain).
//     A malformed ~/.docker/config.json would otherwise fail every test
//     that renders a chart ("construct registry client").
//   - nelm's chart dependency cache and its locks (~/.werf/local_cache and
//     ~/.werf/service), which the Helm loader resolves from the home
//     directory on first use and keeps for the process.
//   - Helm's cache directory (XDG_CACHE_HOME: the repository index and
//     content caches, nelm's API resource schema cache) and client-go's
//     discovery cache (KUBECACHEDIR).
//
// Only the XDG cache directory is redirected: the suite writes nothing to
// XDG_CONFIG_HOME or XDG_DATA_HOME (nelm only reads Helm's
// repositories.yaml and registry configuration there), while OpenTofu reads
// its CLI configuration from XDG_CONFIG_HOME/opentofu/tofurc when there is
// neither ~/.tofurc nor ~/.terraformrc, and looks for provider plugins in
// XDG_DATA_HOME/opentofu/plugins. Redirecting those would silently drop a
// developer's CLI configuration (a mirror, a plugin cache) or local plugins
// from `make testacc-tofu`.
//
// Every variable here is inherited by the processes the acceptance tests
// start too: terraform or tofu, the provider plugins they launch (the
// hashicorp/helm plugin of the migration tests), kubectl and helm. HOME
// itself stays: the acceptance tests read the one kubeconfig they are
// pinned to from ~/.kube/config (testKubeconfigPath), and the offline ones
// point HOME at a temp dir of their own (clearKubeEnv).
func TestMain(m *testing.M) {
	os.Exit(runIsolatedFromHomeCaches(m))
}

func runIsolatedFromHomeCaches(m *testing.M) int {
	dir, err := os.MkdirTemp("", "provider-caches-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	docker := filepath.Join(dir, "docker")

	for key, value := range map[string]string{
		"DOCKER_CONFIG":  docker,
		"KUBECACHEDIR":   filepath.Join(dir, "kube-cache"),
		"XDG_CACHE_HOME": filepath.Join(dir, "cache"),
	} {
		if err := os.MkdirAll(value, 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}

		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	common.DefaultDockerConfig = docker

	helmloader.SetLocalCacheDir(filepath.Join(dir, "werf", "local_cache"))
	helmloader.SetServiceDir(filepath.Join(dir, "werf", "service"))

	return m.Run()
}
