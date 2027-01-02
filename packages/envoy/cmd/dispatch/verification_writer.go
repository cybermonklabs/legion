package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

// verificationWriterRun is what the writer's job calls on verification.Writer.
type verificationWriterRun interface {
	Run(ctx context.Context, leases duty.Leases, wake <-chan struct{})
}

func (state *startupState) captureVerificationHeadRecoveryStart() error {
	if !state.boot.Verification || len(state.boot.VerificationRepos) == 0 || !state.runner.allows(jobVerificationWriter) {
		return nil
	}
	return state.database.Pool.QueryRow(state.ctx, `select clock_timestamp()`).Scan(&state.verificationReadSince)
}

// verificationWriter builds the writer of the Dispatch verification check run. It builds none,
// and gives no reason, where DISPATCH_VERIFICATION is off, DISPATCH_VERIFICATION_REPOS holds no
// entry, or this process's roles run no writer. It builds none and gives the reason where
// gitHub, the merge window's primary App client, is missing or names no App id: the writer posts
// its runs as that App, and keys each stored post by the App's id. It also needs the API's
// canonical origin to link each stored decision.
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
	deps := state.appCtx.APIDeps()
	origin := deps.Origins.Canonical()
	if origin == "" {
		return nil, "the check runs it posts need a canonical origin to link to each stored decision"
	}
	pool, log, clk := state.database.Pool, slog.Default(), clock.Real()
	return &verification.Writer{
		AppID:  gitHub.AppID(),
		Reader: apidelivery.NewVerificationReader(deps),
		// No LogPrefix: the publisher logs each post under its own prefix, and the writer logs the
		// post with its repository and pull request; the writer's prefix there would log it twice.
		Publisher: &mergewindow.CheckPublisher{Pool: pool, GitHub: gitHub, CheckName: checknames.DispatchVerificationCheck,
			Tables: mergewindow.CheckRunTables, Log: log, Clock: clk},
		Repos:             boot.VerificationRepos,
		Log:               log,
		Clock:             clk,
		Origin:            origin,
		HeadRecoverySince: state.verificationReadSince,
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
	state.runVerificationWriter(writer)
}

// runVerificationWriter starts the writer's job: it runs under the job's own lease caller, woken by
// the owed channel. Each pass of the writer catches up first, so no catch-up runs here.
func (state *startupState) runVerificationWriter(writer verificationWriterRun) {
	ctx, lease, wake := state.ctx, state.leases.jobs[jobVerificationWriter], state.wakes.verificationOwed
	state.runner.startJob(jobVerificationWriter, func() {
		writer.Run(ctx, lease, wake)
	})
}
