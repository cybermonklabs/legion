//go:build legion_worker

package main

import (
	"context"
	"io"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func registerLegacyGh(*cobra.Command, io.Writer, io.Writer) {}

func configurePrePushGitHub(options *leakguard.Options, _ string, _ io.Writer) (func(int), func(context.Context) (int, bool)) {
	// Workers never turn a failed socket read into a direct API request.
	options.NoDirectGitHub = true
	return nil, nil
}

func prepareGitForkRead(context.Context, ghrepo.Repository, io.Writer) gitForkSource {
	return gitForkSource{socketOnly: true}
}

func setLegacyGhDeadline(*exec.Cmd, context.Context) {}
