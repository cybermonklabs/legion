package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

const proofSourceProbeDeniedRepo = "theorem-labs/machcsl-riscv"

type proofSourceProbeScopeError struct{}

func (proofSourceProbeScopeError) Error() string {
	return "the source credential read the out-of-scope repository"
}
func (proofSourceProbeScopeError) ExitCode() int { return 4 }

func runMergeProofsSourceCheck(ctx context.Context) error {
	if os.Getenv(mergeProofSourceModeSetting) != "bound" {
		return mergeProofUsageError{message: mergeProofSourceModeSetting + " must be bound for the source check"}
	}
	endpoint := os.Getenv("EVENT_JOBS_CLICKHOUSE_URL")
	login := eventstoreaccess.Login{User: os.Getenv("EVENT_JOBS_CLICKHOUSE_USER"), Password: os.Getenv("EVENT_JOBS_CLICKHOUSE_PASSWORD")}
	sourceFile, tokenFile := os.Getenv(mergeProofSourcesSetting), os.Getenv("GITHUB_TOKEN_FILE")
	if endpoint == "" || login.User == "" || login.Password == "" || sourceFile == "" {
		return mergeProofUsageError{message: "the source check needs the read-only ClickHouse login and source selections"}
	}
	selected, err := readBoundProofSources(sourceFile)
	if err != nil {
		return err
	}
	store, err := newClickhouseGitStore(ctx, endpoint, login)
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "merge-proofs-source-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	git := gitFactsJob{git: "git", gitEnv: gitEnvironment(home, ""), home: home}
	return checkBoundProofSources(ctx, store.client, git, "https://github.com", proofSourceProbeDeniedRepo, selected, tokenFile, time.Now)
}

func checkBoundProofSources(ctx context.Context, store *eventstoreaccess.Client, git gitFactsJob, gitBase, deniedRepo string,
	selected []proofSourceSelection, tokenFile string, now func() time.Time,
) error {
	lsRemote := func(repository, ref, token string) ([]byte, error) {
		cmd := git.gitCommand(ctx, git.home, "-c", "http.followRedirects=false", "ls-remote", "--exit-code", "--", gitBase+"/"+repository+".git", ref)
		cmd.Env = gitEnvironment(git.home, token)
		return commandOutput(cmd, "ls-remote")
	}
	for _, selection := range selected {
		bindings, err := readProofSourceBindings(ctx, store, selection.proofSourcePair)
		if err != nil {
			return err
		}
		for _, binding := range bindings {
			if selection.anchorFor(binding.RepositoryID, len(bindings)) == "" {
				return binding.deferSource("source_binding_unknown")
			}
			if _, err := git.gitOutput(ctx, git.home, "check-ref-format", binding.DefaultRef); err != nil {
				return binding.deferSource("source_binding_unknown")
			}
			provider := boundProofToken{store: store, binding: binding, selected: selected, file: tokenFile, now: now}
			token, err := provider.forPath(ctx, "/"+binding.Repository+".git")
			if err != nil {
				return err
			}
			out, err := lsRemote(binding.Repository, binding.DefaultRef, token)
			fields := strings.Fields(string(out))
			if err != nil || len(fields) != 2 || !commitid.Valid(fields[0]) || fields[1] != binding.DefaultRef {
				return fmt.Errorf("the source check could not read the exact ref of repository ID %d", binding.RepositoryID)
			}
			slog.InfoContext(ctx, "merge proofs: authorized ref read", "repository_id", binding.RepositoryID, "ref", binding.DefaultRef)
			token, err = provider.current(ctx)
			if err != nil {
				return err
			}
			if _, err := lsRemote(deniedRepo, "HEAD", token); err == nil {
				return proofSourceProbeScopeError{}
			} else if !strings.Contains(err.Error(), "Repository not found") &&
				!strings.Contains(err.Error(), "The requested URL returned error: 403") &&
				!strings.Contains(err.Error(), "The requested URL returned error: 404") {
				return errors.New("the out-of-scope source check did not observe a GitHub access refusal")
			}
			slog.InfoContext(ctx, "merge proofs: out-of-scope repository read refused", "repository_id", binding.RepositoryID)
		}
	}
	return nil
}
