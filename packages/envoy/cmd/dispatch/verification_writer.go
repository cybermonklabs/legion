package main

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

type verificationWriterRun interface {
	CatchUp(ctx context.Context) error
	Run(ctx context.Context, leases duty.Leases, wake <-chan struct{})
}

func (state *startupState) verificationWriter(gitHub *githubapp.Client) (*verification.Writer, string) {
	return nil, ""
}

func (state *startupState) startVerificationWriter() {}

func (state *startupState) runVerificationWriter(writer verificationWriterRun, clk clock.Clock) {}
