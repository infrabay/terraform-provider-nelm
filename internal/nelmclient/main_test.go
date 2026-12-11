package nelmclient

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/werf/nelm/v2/pkg/common"
	helmloader "github.com/werf/nelm/v2/pkg/helm/pkg/chart/loader"
)

// TestMain runs the package's tests with every home-derived location nelm
// and Helm write to pointed into one temp dir, removed afterwards, so no
// test reads or writes the developer's or the CI runner's real home:
//
//   - The Docker configuration nelm's registry client reads on every
//     render. isolateHome cannot redirect it: nelm resolves ~/.docker
//     (common.DefaultDockerConfig, which the provider passes as every
//     action's DockerConfig, dockerConfigDir) when its package is
//     initialized, and Docker's configuration directory (DOCKER_CONFIG,
//     else ~/.docker; the registry client's fallback store) on first use,
//     both from the environment the test binary started with. The tests
//     would otherwise read the developer's own Docker configuration, and a
//     malformed one would fail every render.
//   - nelm's chart dependency cache and its locks (~/.werf/local_cache and
//     ~/.werf/service), which the Helm loader resolves from the home
//     directory on first use and then keeps for the process: a test's
//     isolateHome would otherwise fix them inside that test's temp dir,
//     which later tests recreate after its cleanup, and a test run before
//     any isolateHome would fix them in the real home.
//   - Helm's cache, configuration and data directories (XDG_CACHE_HOME,
//     XDG_CONFIG_HOME, XDG_DATA_HOME; nelm's API resource schema cache is
//     under the cache one), HOME and KUBECACHEDIR, for the tests that do not
//     call isolateHome, which still sets its own per test.
func TestMain(m *testing.M) {
	os.Exit(runIsolatedFromHome(m))
}

func runIsolatedFromHome(m *testing.M) int {
	dir, err := os.MkdirTemp("", "nelmclient-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	home := filepath.Join(dir, "home")
	docker := filepath.Join(dir, "docker")

	for key, value := range map[string]string{
		"HOME":            home,
		"DOCKER_CONFIG":   docker,
		"KUBECACHEDIR":    filepath.Join(dir, "kube-cache"),
		"XDG_CACHE_HOME":  filepath.Join(dir, "cache"),
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"),
		"XDG_DATA_HOME":   filepath.Join(dir, "data"),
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

	helmloader.SetLocalCacheDir(filepath.Join(home, ".werf", "local_cache"))
	helmloader.SetServiceDir(filepath.Join(home, ".werf", "service"))

	return m.Run()
}
