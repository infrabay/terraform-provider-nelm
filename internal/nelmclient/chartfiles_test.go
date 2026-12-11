package nelmclient

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// tgz packs files (slash-separated names) as a gzipped tar archive.
func tgz(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range files {
			if !yield(name) {
				return
			}
		}
	}) {
		content := files[name]

		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}

		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// werfDataCharts returns chart directories (and one archive) with a
// .werf-data directory in the chart itself or in a vendored dependency, by
// case name, plus "clean", a chart with none.
func werfDataCharts(t *testing.T) map[string]string {
	t.Helper()

	const (
		appChart   = "apiVersion: v2\nname: app\nversion: 0.1.0\n"
		cm         = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-{{ .Chart.Name }}\n"
		werfData   = "apiVersion: v1\n"
		subChart   = "apiVersion: v2\nname: sub\nversion: 1.0.0\n"
		withSubDep = "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n- name: sub\n  version: 1.0.0\n"
	)

	dir := t.TempDir()
	charts := map[string]string{}

	write := func(name string, files map[string]string) {
		chart := filepath.Join(dir, name, "app")
		writeChartFiles(t, chart, files)
		charts[name] = chart
	}

	write("clean", map[string]string{"Chart.yaml": appChart, "templates/cm.yaml": cm})

	write("root", map[string]string{
		"Chart.yaml":               appChart,
		"templates/cm.yaml":        cm,
		".werf-data/metadata.yaml": werfData,
	})

	// The chart's .helmignore cannot hide .werf-data from nelm: nelm reads
	// it whatever the ignore rules say.
	write("root, helmignored", map[string]string{
		"Chart.yaml":               appChart,
		".helmignore":              ".werf-data/\n",
		"templates/cm.yaml":        cm,
		".werf-data/metadata.yaml": werfData,
	})

	write("vendored subchart directory", map[string]string{
		"Chart.yaml":                          withSubDep,
		"templates/cm.yaml":                   cm,
		"charts/sub/Chart.yaml":               subChart,
		"charts/sub/templates/cm.yaml":        cm,
		"charts/sub/.werf-data/metadata.yaml": werfData,
	})

	write("vendored subchart archive", map[string]string{
		"Chart.yaml":        withSubDep,
		"templates/cm.yaml": cm,
		"charts/sub-1.0.0.tgz": string(tgz(t, map[string]string{
			"sub/Chart.yaml":               subChart,
			"sub/templates/cm.yaml":        cm,
			"sub/.werf-data/metadata.yaml": werfData,
		})),
	})

	// nelm loads a file:// dependency only from a chart that locks it.
	write("file:// dependency", map[string]string{
		"Chart.yaml":        "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n- name: sub\n  version: 1.0.0\n  repository: file://../sub\n",
		"Chart.lock":        "dependencies:\n- name: sub\n  repository: file://../sub\n  version: 1.0.0\ndigest: sha256:0\ngenerated: \"2026-01-01T00:00:00Z\"\n",
		"templates/cm.yaml": cm,
	})
	writeChartFiles(t, filepath.Join(dir, "file:// dependency", "sub"), map[string]string{
		"Chart.yaml":               subChart,
		"templates/cm.yaml":        cm,
		".werf-data/metadata.yaml": werfData,
	})

	archive := filepath.Join(dir, "app-0.1.0.tgz")
	if err := os.WriteFile(archive, tgz(t, map[string]string{
		"app/Chart.yaml":               appChart,
		"app/templates/cm.yaml":        cm,
		"app/.werf-data/metadata.yaml": werfData,
	}), 0o600); err != nil {
		t.Fatal(err)
	}

	charts["root archive"] = archive

	return charts
}

// TestRefuseWerfData pins which charts the provider refuses: any with a
// .werf-data file in the chart or a dependency nelm loads with it, whether
// or not nelm builds the chart's dependencies.
func TestRefuseWerfData(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	isolateHome(t)

	for name, chart := range werfDataCharts(t) {
		for _, build := range []bool{true, false} {
			// The stub type loads no file:// dependency: nothing for the
			// render to install from it either.
			wantRefused := name != "clean" && (name != "file:// dependency" || build)

			err := refuseWerfData(ctx, chart, nil, build)

			if got := errors.Is(err, ErrWerfDataChart); got != wantRefused {
				t.Errorf("%s (buildDependencies %v): refuseWerfData = %v, want refused %v", name, build, err, wantRefused)
			}

			if !wantRefused && err != nil {
				t.Errorf("%s (buildDependencies %v): unexpected error: %v", name, build, err)
			}
		}
	}
}

// TestActions_RefuseWerfDataCharts checks every chart-consuming action
// refuses a chart with .werf-data before nelm sees it: the plan and the
// install of nelm_release, its render, and nelm_template's render.
func TestActions_RefuseWerfDataCharts(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	c := NewClient(fakeKubeConfig(t))
	charts := werfDataCharts(t)

	for _, name := range []string{"root", "vendored subchart archive"} {
		spec := ReleaseSpec{Name: "app", Namespace: "default", Chart: charts[name]}

		_, planErr := c.Plan(ctx, spec, 30*time.Second)
		installErr := c.Install(ctx, spec, 30*time.Second)
		_, renderErr := c.Render(ctx, spec, 30*time.Second)
		_, templateErr := c.Template(ctx, spec, TemplateOptions{}, 30*time.Second)

		for action, err := range map[string]error{"Plan": planErr, "Install": installErr, "Render": renderErr, "Template": templateErr} {
			if !errors.Is(err, ErrWerfDataChart) {
				t.Errorf("%s of a chart with .werf-data (%s): err = %v, want ErrWerfDataChart", action, name, err)
			}
		}
	}
}

// TestLocalChartFiles_HelmIgnore pins localChartFiles to nelm's chart loader:
// the chart's .helmignore and helm's default rules leave files out, except
// .werf-data files, and every file's UTF-8 byte-order mark is dropped.
func TestLocalChartFiles_HelmIgnore(t *testing.T) {
	chart := filepath.Join(t.TempDir(), "app")

	writeChartFiles(t, chart, map[string]string{
		"Chart.yaml":               "apiVersion: v2\nname: app\nversion: 0.1.0\n",
		".helmignore":              "ignored.txt\nsecrets/\n.werf-data/\n",
		"ignored.txt":              "ignored",
		"secrets/key.txt":          "ignored",
		"kept.txt":                 "\xEF\xBB\xBFkept",
		"templates/cm.yaml":        "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n",
		".werf-data/metadata.yaml": "apiVersion: v1\n",
	})

	files, err := localChartFiles(chart)
	if err != nil {
		t.Fatalf("localChartFiles: %v", err)
	}

	var names []string

	for _, f := range files {
		names = append(names, f.Name)

		if f.Name == "kept.txt" && string(f.Data) != "kept" {
			t.Errorf("kept.txt = %q, want the byte-order mark dropped", f.Data)
		}
	}

	slices.Sort(names)

	want := []string{".helmignore", ".werf-data/metadata.yaml", "Chart.yaml", "kept.txt", "templates/cm.yaml"}
	if !slices.Equal(names, want) {
		t.Errorf("files = %q, want %q", names, want)
	}

	for _, name := range names {
		if strings.Contains(name, `\`) {
			t.Errorf("file name %q is not slash-separated", name)
		}
	}
}
