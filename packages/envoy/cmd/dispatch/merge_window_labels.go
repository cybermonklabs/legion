package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type mergeWindowLabels struct {
	broker *brokertokens.Client
	gitHub *githubapp.Client
	probes *mergeBrokerProbes
}

func ciGateWithoutBroker(gated []string) error {
	if len(gated) == 0 {
		return nil
	}
	return errors.New("DISPATCH_MERGE_WINDOW_CI_GATE names repositories, and no secrets broker is set (DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL, DISPATCH_BROKER_CA_FILE, DISPATCH_BROKER_SERVICE_ACCOUNT): the label is written through its GITHUB_MERGE_WINDOW_LABEL profile")
}

func newMergeWindowLabels(ctx context.Context, broker *brokertokens.Client, app *auth.AppConfig, apiBase string, gated []string, options ...githubapp.Option) (mergewindow.LabelWrites, error) {
	probes := newMergeBrokerProbes(broker, apiBase, clock.Real(), slog.Default())
	labels, err := newMergeWindowLabelsWith(ctx, probes, app, gated, options...)
	if err == nil {
		probes.startRecovery(ctx)
	}
	return labels, err
}

func newMergeWindowLabelsWith(ctx context.Context, probes *mergeBrokerProbes, app *auth.AppConfig, gated []string, options ...githubapp.Option) (mergewindow.LabelWrites, error) {
	broker := probes.broker
	if broker == nil {
		return nil, ciGateWithoutBroker(gated)
	}
	if len(gated) > 0 {
		err := probes.askProfile(ctx, gated, brokertokens.GITHUB_MERGE_WINDOW_LABEL, true)
		if errors.Is(err, errStartStopped) {
			return nil, err
		}
		switch {
		case errors.Is(err, errBrokerProbeCap):
			for _, repo := range gated {
				probes.park(repo, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
			}
		case err != nil:
			return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: the broker's %s profile does not serve the gated repositories: %w",
				brokertokens.GITHUB_MERGE_WINDOW_LABEL, err)
		}
	}
	gitHub, err := githubapp.New(app, probes.apiBase, append(slices.Clip(options), githubapp.WithHTTPClient(broker.HTTPClient()))...)
	if err != nil {
		return nil, err
	}
	if gitHub == nil {
		return nil, errors.New("the merge window's label writes need the GitHub App's key")
	}
	return &mergeWindowLabels{broker: broker, gitHub: gitHub, probes: probes}, nil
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

func (l *mergeWindowLabels) write(ctx context.Context, repo string, call func(ctx context.Context, token, owner, name string) ([]string, error)) ([]string, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", mergewindow.ErrHeldLabelNotWritten, err)
	}
	if err := l.probes.beforeWrite(ctx, repo); err != nil {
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

func labelWriteNotMade(err error) bool {
	if limit, limited := githubapp.AsRateLimit(err); limited {
		return limit.Held || refusedStatus(limit.Status)
	}
	status := (*githubapp.StatusError)(nil)
	return errors.As(err, &status) && refusedStatus(status.Status)
}

func refusedStatus(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusRequestTimeout
}
