package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

// The writer's job retries a catch-up that failed after verificationCatchUpRetry, and doubles the
// wait after each further failure up to verificationCatchUpRetryMax. The run starts only after a
// catch-up succeeds, so a head whose marks predate the boot is never left undecided.
const (
	verificationCatchUpRetry    = time.Second
	verificationCatchUpRetryMax = time.Minute
)

// verificationWriterRun is what the writer's job calls on verification.Writer.
type verificationWriterRun interface {
	CatchUp(ctx context.Context) error
	Run(ctx context.Context, leases duty.Leases, wake <-chan struct{})
}

// verificationWriter builds the writer of the Dispatch verification check run. It builds none,
// and gives no reason, where DISPATCH_VERIFICATION is off, DISPATCH_VERIFICATION_REPOS holds no
// entry, or this process's roles run no writer. It builds none and gives the reason where
// gitHub, the merge window's primary App client, is missing or names no App id: the writer posts
// its runs as that App, and keys each stored post by the App's id. The writer links each stored
// decision on the canonical origin of the origins the API reads links at (DISPATCH_SERVER_URL),
// and on none where the boot has no server URL.
func (state *startupState) verificationWriter(gitHub *githubapp.Client) (*verification.Writer, string) {
	boot := state.boot
	if !boot.Verification || len(boot.VerificationRepos) == 0 || !state.runner.allows(jobVerificationWriter) {
		return nil, ""
	}
	switch {
	case gitHub == nil:
		return nil, "the check runs it posts need the GitHub App private key (DISPATCH_APP_PEM_B64)"
	case gitHub.AppID() == 0:
		return nil, "the check runs it posts need the GitHub App's numeric id (DISPATCH_APP_ID)"
	}
	pool, log, clk := state.database.Pool, slog.Default(), clock.Real()
	deps := state.appCtx.APIDeps()
	return &verification.Writer{
		AppID:  gitHub.AppID(),
		Pool:   pool,
		Reader: apidelivery.NewVerificationReader(deps),
		// No LogPrefix: the publisher logs each post under its own prefix, and the writer logs the
		// post with its repository and pull request; the writer's prefix there would log it twice.
		Publisher: &mergewindow.CheckPublisher{Pool: pool, GitHub: gitHub, CheckName: checknames.DispatchVerificationCheck,
			Tables: mergewindow.CheckRunTables, Log: log, Clock: clk},
		Repos:  boot.VerificationRepos,
		Log:    log,
		Clock:  clk,
		Origin: deps.Origins.Canonical(),
	}, ""
}

// startVerificationWriter starts the writer's job where verificationWriter builds one on the
// merge window's primary App client, and logs why it is off where it builds none for a reason.
func (state *startupState) startVerificationWriter() {
	writer, off := state.verificationWriter(state.appCtx.GitHub())
	entries := make([]string, len(state.boot.VerificationRepos))
	for i, entry := range state.boot.VerificationRepos {
		entries[i] = entry.Repo + "=" + entry.Project
	}
	if writer == nil {
		if off != "" {
			slog.Info("dispatch: verification writer off: "+off, "repositories", entries)
		}
		return
	}
	slog.Info("dispatch: verification writer on", "repositories", entries, "check", checknames.DispatchVerificationCheck, "app_id", writer.AppID,
		"origin", writer.Origin)
	state.runVerificationWriter(writer, clock.Real())
}

// runVerificationWriter starts the writer's job: it catches up until a catch-up succeeds, then
// runs under the job's own lease caller, woken by the owed channel.
func (state *startupState) runVerificationWriter(writer verificationWriterRun, clk clock.Clock) {
	ctx, lease, wake := state.ctx, state.leases.jobs[jobVerificationWriter], state.wakes.verificationOwed
	state.runner.startJob(jobVerificationWriter, func() {
		for wait := verificationCatchUpRetry; ; wait = min(2*wait, verificationCatchUpRetryMax) {
			err := writer.CatchUp(ctx)
			if err == nil {
				break
			}
			slog.Error("dispatch: verification writer catch-up failed", "retry_in", wait, "error", err)
			if clk.Sleep(ctx, wait) != nil {
				return
			}
		}
		writer.Run(ctx, lease, wake)
	})
}
