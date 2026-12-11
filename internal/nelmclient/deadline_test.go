package nelmclient

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/werf/nelm/v2/pkg/action"
)

// TestPlanAndInstall_ChartPreparationSharesTheTimeout is the regression test
// for an operation's timeout being spent twice on the forward work: fetchChart
// had a deadline of its own, and the nelm action then got the whole timeout
// again, so a slow chart download or dependency build followed by a stalled
// deploy took the timeout twice before nelm's failure handling (which has a
// budget of its own) even started. The chart download here takes prepDelay
// and the nelm action stalls until its context ends: the operation must end
// one timeout after it started, and nelm must still get the whole timeout as
// its Timeout, the budget of its failure handling and rollback.
func TestPlanAndInstall_ChartPreparationSharesTheTimeout(t *testing.T) {
	// Each check below sits halfway between the fixed behavior and the old
	// one, prepDelay/2 (750 ms) from either, so a slow CI runner does not
	// fail it.
	const (
		timeout   = 3 * time.Second
		prepDelay = 1500 * time.Millisecond
	)

	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	type observed struct {
		deadline time.Time
		timeout  time.Duration
	}

	// stall is the replaced nelm action: it bounds its context by its Timeout
	// as nelm does, records what it got and blocks until the context ends, as
	// a deploy stuck on readiness does.
	stall := func(seen *observed, ctx context.Context, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		seen.deadline, _ = ctx.Deadline()
		seen.timeout = timeout
		<-ctx.Done()

		return context.Cause(ctx)
	}

	ops := map[string]func(c *Client, spec ReleaseSpec, seen *observed) error{
		"Plan": func(c *Client, spec ReleaseSpec, seen *observed) error {
			orig := releasePlanInstallAction
			t.Cleanup(func() { releasePlanInstallAction = orig })

			releasePlanInstallAction = func(ctx context.Context, _, _ string, opts action.ReleasePlanInstallOptions) (*action.PlanArtifact, error) {
				return nil, stall(seen, ctx, opts.Timeout)
			}

			_, err := c.Plan(ctx, spec, timeout)

			return err
		},
		"Install": func(c *Client, spec ReleaseSpec, seen *observed) error {
			orig := releaseInstallAction
			t.Cleanup(func() { releaseInstallAction = orig })

			releaseInstallAction = func(ctx context.Context, _, _ string, opts action.ReleaseInstallOptions) (*action.ReleaseInstallResultV1, error) {
				return nil, stall(seen, ctx, opts.Timeout)
			}

			return c.Install(ctx, spec, timeout)
		},
	}

	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			c := NewClient(fakeKubeConfig(t))

			archive := chartArchive(t, "app", "1.0.0", "repo")
			repo := chartRepoServer(t, "app", "1.0.0", archive, func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(prepDelay)
				_, _ = w.Write(archive)
			})

			spec := ReleaseSpec{Name: "app", Namespace: "default", Chart: "app", Repository: repo.URL, Version: "1.0.0"}

			var seen observed

			start := time.Now()
			err := op(c, spec, &seen)
			elapsed := time.Since(start)

			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want the operation's deadline", err)
			}

			// The deadline is set a moment after start, and before the
			// download: a deadline set after it would be prepDelay later.
			if limit := start.Add(timeout + prepDelay/2); seen.deadline.After(limit) {
				t.Errorf("the nelm action's deadline is %s after the operation started, want about the %s timeout: chart preparation got a budget of its own",
					seen.deadline.Sub(start), timeout)
			}

			if seen.timeout != timeout {
				t.Errorf("the nelm action's Timeout = %s, want the whole %s (its failure-handling budget)", seen.timeout, timeout)
			}

			if elapsed >= timeout+prepDelay/2 {
				t.Errorf("the operation took %s, want about its %s timeout (chart preparation took %s of it)", elapsed, timeout, prepDelay)
			}
		})
	}
}
