package nelmclient

import (
	"context"
	"errors"
	"io/fs"
	stdlog "log"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/werf/nelm/v2/pkg/featgate"
)

// TestInit_PinsEveryFeatureGate is the regression test for nelm feature gates
// following the environment Terraform runs in: an unforced gate reads
// NELM_FEAT_<NAME>, so an exported NELM_FEAT_PREVIEW_V2=true (common where the
// nelm CLI is also used) once switched werf.io/sensitive redaction to its v2
// data/stringData-only form, among other behavior changes. After Init every
// gate is off, whatever the environment says.
func TestInit_PinsEveryFeatureGate(t *testing.T) {
	if len(featgate.FeatGates) == 0 {
		t.Fatal("nelm declares no feature gates: the test checks nothing")
	}

	for _, g := range featgate.FeatGates {
		t.Setenv(g.EnvVarName(), "true")
	}

	if err := Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	for _, g := range featgate.FeatGates {
		if g.Enabled() {
			t.Errorf("feature gate %q: Enabled() = true with %s=%q, want false",
				g.Name, g.EnvVarName(), os.Getenv(g.EnvVarName()))
		}
	}
}

// TestInit_DiscardsHelmLogs pins nelm v1's handling of Helm's own log
// output: nelm v2's SetupLogging routes the log/slog default logger, which
// Helm 4 logs through, to the process output with no per-call capture, and
// a Helm values-merge warning prints the value it ignores, which can come
// from set_sensitive. After Init, slog and the standard library logger drop
// every record, as with nelm v1.
func TestInit_DiscardsHelmLogs(t *testing.T) {
	if err := Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		if slog.Default().Enabled(context.Background(), level) {
			t.Errorf("slog default logger enabled at %s after Init, want every record dropped", level)
		}
	}

	// slog.SetDefault redirects the standard library logger to the handler,
	// so its records must not reach the process output either.
	if w := stdlog.Writer(); w == os.Stdout || w == os.Stderr {
		t.Errorf("standard library logger writes to the process output after Init")
	}
}

// TestShutdown_RemovesTempRoot is the regression test for the per-process
// temp root outliving every provider process: per-op directories were
// removed, but nothing removed the tf-nelm-* root itself, so each provider
// process (one per configured provider per plan or apply walk) left one in
// $TMPDIR, plus whatever a timed-out nelm worker wrote after its cleanup.
func TestShutdown_RemovesTempRoot(t *testing.T) {
	if err := Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	root := TempRoot()

	// Init runs once per process: put the root back afterwards so later tests
	// in this binary still have one.
	t.Cleanup(func() {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Errorf("recreate temp root: %v", err)
		}
	})

	// A leftover like the ones a timed-out nelm worker writes after its
	// operation's cleanup already ran.
	dir, _, err := newOpDir("nelm-leftover-")
	if err != nil {
		t.Fatalf("newOpDir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "late.yaml"), []byte("late"), 0o600); err != nil {
		t.Fatalf("write leftover: %v", err)
	}

	Shutdown()

	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temp root %s still exists after Shutdown (stat: %v)", root, err)
	}
}
