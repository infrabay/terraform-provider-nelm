package nelmclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/werf/nelm/v2/pkg/common"
	helmchart "github.com/werf/nelm/v2/pkg/helm/pkg/chart"
	helmloader "github.com/werf/nelm/v2/pkg/helm/pkg/chart/loader"
	helmdownloader "github.com/werf/nelm/v2/pkg/helm/pkg/downloader"
	helmgetter "github.com/werf/nelm/v2/pkg/helm/pkg/getter"
	"github.com/werf/nelm/v2/pkg/helm/pkg/helmpath"
	helmregistry "github.com/werf/nelm/v2/pkg/helm/pkg/registry"
	"github.com/werf/nelm/v2/pkg/werfdata"
)

// ErrWerfDataChart is returned by Plan, Install, Render and Template for a
// chart published by werf v3 or Nelm v2: one with a .werf-data directory, in
// the chart itself or in any dependency nelm loads with it. Nelm v2 installs
// such a chart with the values, secret values and patches recorded in
// .werf-data at publish time; the provider takes every input from the
// configuration (and its plan from a render that must match the install), so
// it refuses the chart rather than deploy inputs nobody configured. Nelm
// v1.32.0, which the provider used before, refused it too (for a non-empty
// .werf-data/metadata.yaml apiVersion).
var ErrWerfDataChart = errors.New("charts published by werf v3 or Nelm v2 (with a " + werfdata.DirName + " directory) are not supported")

// refuseWerfData loads the local chart at chartPath, a directory or an
// archive, the way nelm's render loads it, and returns an error wrapping
// ErrWerfDataChart if the chart or any of its dependencies has .werf-data
// files: dependencies vendored under charts/ (unpacked or archived, at any
// depth), file:// dependencies and, with buildDependencies, the locked
// dependencies nelm builds for a chart directory that lacks them (built with
// nelm's own dependency manager into nelm's dependency cache, which the nelm
// action then reuses). Without buildDependencies the chart directory is
// loaded as nelm's chart stub type, as Template has nelm load it
// (noDependencyBuild), which loads no dependency beyond charts/.
//
// Presence decides, not the content: nelm v2 reads every .werf-data
// directory as publish-time inputs (its migration guide asks to rename an
// unrelated directory of that name), so the provider cannot render such a
// chart as configured either way.
func refuseWerfData(ctx context.Context, chartPath string, registryClient *helmregistry.Client, buildDependencies bool) error {
	loadOpts := common.ChartLoadOptions{
		// Secret values are not needed to find .werf-data, and decrypting
		// them would need the key nelm never gets from the provider.
		NoSecrets: true,
	}

	if info, err := os.Stat(chartPath); err == nil && info.IsDir() {
		if buildDependencies {
			loadOpts.ChartType = common.LegacyChartTypeChart
			loadOpts.ChartDepsDownloader = &helmdownloader.Manager{
				Out:               io.Discard,
				ChartPath:         chartPath,
				Verify:            helmdownloader.VerifyNever,
				Getters:           helmgetter.Getters(),
				RegistryClient:    registryClient,
				RepositoryConfig:  helmpath.ConfigPath("repositories.yaml"),
				RepositoryCache:   helmpath.CachePath("repository"),
				ContentCache:      helmpath.CachePath("content"),
				AllowMissingRepos: true,
			}
		} else {
			loadOpts.ChartType = common.LegacyChartTypeChartStub
		}
	}

	loaded, err := helmloader.Load(common.ContextWithHelmOptions(ctx, common.HelmOptions{ChartLoadOpts: loadOpts}), chartPath)
	if err != nil {
		return fmt.Errorf("load chart %s: %w", chartPath, err)
	}

	return refuseWerfDataInTree(loaded)
}

// refuseWerfDataInTree is refuseWerfData's walk over a loaded chart and its
// dependencies.
func refuseWerfDataInTree(chrt helmchart.Charter) error {
	acc, err := helmchart.NewAccessor(chrt)
	if err != nil {
		return fmt.Errorf("access chart: %w", err)
	}

	if len(acc.WerfDataFiles()) > 0 {
		if acc.IsRoot() {
			return fmt.Errorf("chart %q: %w", acc.Name(), ErrWerfDataChart)
		}

		return fmt.Errorf("dependency %q of the chart: %w", acc.ChartFullPath(), ErrWerfDataChart)
	}

	for _, dep := range acc.Dependencies() {
		if err := refuseWerfDataInTree(dep); err != nil {
			return err
		}
	}

	return nil
}
