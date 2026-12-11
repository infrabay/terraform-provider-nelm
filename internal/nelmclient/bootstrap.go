package nelmclient

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/werf/logboek"
	"github.com/werf/nelm/v2/pkg/action"
	"github.com/werf/nelm/v2/pkg/featgate"
	helmloader "github.com/werf/nelm/v2/pkg/helm/pkg/chart/loader"
	"github.com/werf/nelm/v2/pkg/log"
)

var (
	initOnce sync.Once
	initErr  error
	tempRoot string
)

// Init performs the process-wide, one-time Nelm bootstrap:
//
//  1. action.SetupLogging (ColorMode off) — must be called exactly once per
//     process, never per-CRUD-call, or nelm's global logging/color/klog
//     state gets clobbered mid-operation. In nelm v2 it also makes the
//     process-wide log/slog default logger, which Helm 4 logs through, write
//     through nelm's logger with the ctx given here, so Helm's messages
//     would reach the provider process's stdout/stderr (which Terraform
//     logs) unscrubbed: past captureCtx's per-call buffer and the provider's
//     set_sensitive scrubbing, and a Helm values-merge warning prints the
//     value it ignores, which can come from set_sensitive. nelm v1's Helm 3
//     logged to the standard library logger, which SetupLogging discards at
//     this level. discardHelmLogs restores that, and muteDefaultLogger
//     silences nelm's messages logged with a context that carries no
//     logger of captureCtx's.
//  2. pinGates — every nelm feature gate is forced off, so the provider's
//     behavior never depends on NELM_FEAT_* in the environment Terraform
//     runs in.
//  3. A per-process 0700 temp-directory root under which every action gets
//     its own per-op subdirectory (removed by that action; see actions.go),
//     avoiding the temp-dir leak that results from never setting
//     TempDirPath. The root itself is removed by Shutdown.
//  4. helmloader.NoChartLockWarning cleared — nelm's chart loader logs it
//     as a warning for every chart that declares dependencies but has
//     neither Chart.lock nor requirements.lock (nelm v1 printed it to the
//     process's stdout), where it would pad the nelm output folded into
//     every error (tailErr) with a line that is no error. nelm's own
//     ReleaseGet clears it the same way, but only once it has run.
//
// Init is idempotent: the underlying setup runs exactly once via sync.Once,
// no matter how many times or from how many goroutines Init is called. It
// MUST be the only caller of action.SetupLogging and any featgate.*.Enable()
// or Disable() in this codebase (CONTRACTS.md global-state rule).
func Init(ctx context.Context) error {
	initOnce.Do(func() {
		action.SetupLogging(ctx, log.InfoLevel, action.SetupLoggingOptions{
			ColorMode:      log.LogColorModeOff,
			LogIsParseable: true,
		})

		discardHelmLogs()

		muteDefaultLogger()

		pinGates()

		helmloader.NoChartLockWarning = ""

		dir, err := os.MkdirTemp("", "tf-nelm-*")
		if err != nil {
			initErr = fmt.Errorf("create nelm temp root: %w", err)
			return
		}

		tempRoot = dir
	})

	return initErr
}

// discardHelmLogs makes the process-wide log/slog default logger, and with
// it the standard library logger (slog.SetDefault redirects it), drop every
// record, as nelm v1's SetupLogging dropped the standard library logger's
// output at Info level. Only Helm's code logs through them; nelm's own
// messages go through its logger (log.Default), which this leaves alone.
func discardHelmLogs() {
	slog.SetDefault(slog.New(slog.DiscardHandler))
}

// muteDefaultLogger mutes logboek's default logger, which writes to the
// process's stdout and stderr and which nelm's logger (log.Default) uses for
// a context that carries no logger. Every nelm call the provider makes for a
// chart gets one of captureCtx's, but nelm does not pass it everywhere: Helm's
// dependency build (helmdownloader.Manager, used by refuseWerfData and by
// nelm's own chart loading) downloads each dependency with no context, so
// nelm logs the digest it resolves an OCI dependency's tag to ("Resolved
// chart ... to digest ...") to the default logger. Muted, such messages are
// dropped instead of reaching the process output, which Terraform logs.
// History passes nelm a context without a logger too, but nelm v2.4.0's
// history read logs nothing: a storage object it cannot read fails it.
//
// The mute does not cover what does not go through a logger. nelm's own
// chart render builds a chart directory's locked dependencies with a
// Manager whose Out is os.Stdout ("Saving 1 charts", "Downloading ...");
// the rule that keeps that build from running is fetchChart's: it builds
// the dependencies first, into nelm's dependency cache, wherever a nelm
// action would build them (CONTRACTS.md, "Global-state rules").
func muteDefaultLogger() {
	logboek.DefaultLogger().Streams().Mute()
}

// pinGates disables every nelm feature gate. An unforced gate reads
// NELM_FEAT_<NAME> from the process environment, which a provider inherits
// from Terraform, where teams that also run the nelm CLI may export them.
// nelm v2.4.0 has two, both off by default and both pinned off:
// periodic-stack-traces (prints goroutine stack traces to the process output
// every few seconds) and adopt-deckhouse-controller-fields (takes over the
// managed fields of the legacy "deckhouse-controller" field manager, which
// would change what a plan of a release once deployed by that Helm 3 engine
// shows). nelm v2 made every nelm v1 gate the provider pinned (remote-charts
// on; resource-validation, clean-null-fields, field-sensitive and the rest
// off) its unconditional behavior; the options the provider sets
// (runtimeOptions, installOptions) and the provider's own redaction
// (planconv) restore nelm v1's behavior where nelm v2 allows it. A gate a
// later nelm adds is off too, until it is reviewed.
func pinGates() {
	for _, g := range featgate.FeatGates {
		g.Disable()
	}
}

// TempRoot returns the process-wide temp directory root created by Init.
// Init must have returned successfully before TempRoot is meaningful.
func TempRoot() string {
	return tempRoot
}

// Shutdown removes the per-process temp root Init created, including anything
// a timed-out nelm worker wrote after its operation's cleanup. main calls it
// once providerserver.Serve returns — go-plugin's Serve returns (it does not
// os.Exit) when Terraform shuts the provider down gracefully — so only a
// SIGKILL or a crash leaves the root behind. Without it every provider
// process (one per configured provider per plan or apply walk) left a
// tf-nelm-* directory in $TMPDIR. A no-op when Init never ran; no Client
// method may be used afterwards.
func Shutdown() {
	// Synchronizes with Init's write of tempRoot (sync.Once's Do returns only
	// after the first call's function has completed).
	initOnce.Do(func() {})

	if tempRoot != "" {
		_ = os.RemoveAll(tempRoot)
	}
}
