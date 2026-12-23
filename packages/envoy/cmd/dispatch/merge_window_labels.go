package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// mergeWindowLabels writes mergewindow.HeldLabel of a pull request (mergewindow.LabelWrites)
// through Dispatch's grant of GITHUB_MERGE_WINDOW_LABEL at the secrets broker. Each write goes out
// on gitHub, an App client whose calls go through the airlock proxy with the grant its context
// carries, and carries the grant's placeholder as its token, which the proxy swaps for the
// profile's token. The placeholder is registered as a token of App 5341240's installation, so the
// client holds, records and counts each write under that installation, as the merge bot's writes
// through the broker are.
type mergeWindowLabels struct {
	broker *brokertokens.Client
	gitHub *githubapp.Client
}

// newMergeWindowLabels is the merge window's label writer through broker, Dispatch's session at
// the secrets broker (openBroker), nil where no broker is set, on an App client of app with
// options, the process's rate limits and count of calls to GitHub. Where gated, the repositories of
// DISPATCH_MERGE_WINDOW_CI_GATE, names any, it refuses a deployment with no broker, and asks the
// broker once for GITHUB_MERGE_WINDOW_LABEL and reads each gated repository through it
// (brokertokens.Client.Probe), so a gate whose profile the broker does not serve, or whose token
// cannot read a gated repository, stops the start rather than failing each write. With no gated
// repository the writer only removes the window's own labels, and the start asks the broker
// nothing. With no broker and no gated repository it is nil.
func newMergeWindowLabels(ctx context.Context, broker *brokertokens.Client, app *auth.AppConfig, apiBase string, gated []string, options ...githubapp.Option) (mergewindow.LabelWrites, error) {
	if broker == nil {
		if len(gated) > 0 {
			return nil, errors.New("DISPATCH_MERGE_WINDOW_CI_GATE names repositories, and no secrets broker is set (DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL, DISPATCH_BROKER_CA_FILE): the label is written through its GITHUB_MERGE_WINDOW_LABEL profile")
		}
		return nil, nil
	}
	if len(gated) > 0 {
		if failed := broker.Probe(ctx, apiBase, gated, []string{brokertokens.GITHUB_MERGE_WINDOW_LABEL}); len(failed) > 0 {
			return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: the broker's %s profile does not serve the gated repositories: %w",
				brokertokens.GITHUB_MERGE_WINDOW_LABEL, failed[brokertokens.GITHUB_MERGE_WINDOW_LABEL])
		}
	}
	gitHub, err := githubapp.New(app, apiBase, append(slices.Clip(options), githubapp.WithHTTPClient(broker.HTTPClient()))...)
	if err != nil {
		return nil, err
	}
	if gitHub == nil {
		return nil, errors.New("the merge window's label writes need the GitHub App's key")
	}
	return &mergeWindowLabels{broker: broker, gitHub: gitHub}, nil
}

// AddHeld is POST /repos/{repo}/issues/{number}/labels with HeldLabel, which answers every label
// the pull request holds after it.
func (l *mergeWindowLabels) AddHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, repo, func(ctx context.Context, token, owner, name string) ([]string, error) {
		return l.gitHub.AddIssueLabel(ctx, token, owner, name, number, mergewindow.HeldLabel)
	})
}

// RemoveHeld is DELETE /repos/{repo}/issues/{number}/labels/{HeldLabel}, which answers every
// label the pull request holds after it, and mergewindow.ErrHeldLabelAbsent where GitHub says it
// held no such label.
func (l *mergeWindowLabels) RemoveHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, repo, func(ctx context.Context, token, owner, name string) ([]string, error) {
		return l.gitHub.RemoveIssueLabel(ctx, token, owner, name, number, mergewindow.HeldLabel)
	})
}

// write makes one label write of repo, call, under the profile's grant (brokertokens.Call). It
// answers mergewindow.ErrHeldLabelAbsent for GitHub's answer that the label was not there, and takes
// the grant's credentials out of every other error (brokertokens.Grant.Redact). An error of a write
// never sent (the shared rate limit held it, or no grant came), or one GitHub answered with a 4xx
// refusal other than 408, wraps mergewindow.ErrHeldLabelNotWritten (labelWriteNotMade); a 408, a
// server error or no answer leaves open whether GitHub made the write, and wraps nothing.
func (l *mergeWindowLabels) write(ctx context.Context, repo string, call func(ctx context.Context, token, owner, name string) ([]string, error)) ([]string, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", mergewindow.ErrHeldLabelNotWritten, err)
	}
	ctx, grant, err := brokertokens.Call(ctx, l.broker, l.gitHub, owner, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", mergewindow.ErrHeldLabelNotWritten, err)
	}
	labels, err := call(ctx, grant.Placeholder, owner, name)
	switch {
	case err == nil:
		return labels, nil
	case errors.Is(err, githubapp.ErrLabelAbsent):
		return nil, mergewindow.ErrHeldLabelAbsent
	}
	text := grant.Redact(err.Error())
	if labelWriteNotMade(err) {
		return nil, fmt.Errorf("%w: %s", mergewindow.ErrHeldLabelNotWritten, text)
	}
	return nil, errors.New(text)
}

// labelWriteNotMade is whether err, a label write's error from the App client, says GitHub
// certainly did not make the write: it answered with a 4xx refusal, a rate limit at a 4xx among
// them, or the shared rate limit held the write, so it was never sent. A 408 is not such an answer:
// GitHub can answer it after it made the write, as the window's check-run writes take it.
func labelWriteNotMade(err error) bool {
	if limit, limited := githubapp.AsRateLimit(err); limited {
		return limit.Held || refusedStatus(limit.Status)
	}
	status := (*githubapp.StatusError)(nil)
	return errors.As(err, &status) && refusedStatus(status.Status)
}

// refusedStatus is whether status is a 4xx that GitHub answers only for a write it did not make.
func refusedStatus(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusRequestTimeout
}
