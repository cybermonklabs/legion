package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/redact"
)

// labelWriteTimeout bounds one label write through the airlock proxy.
const labelWriteTimeout = 30 * time.Second

// mergeWindowLabels writes mergewindow.HeldLabel of a pull request (mergewindow.LabelWrites)
// through Dispatch's grant of GITHUB_MERGE_WINDOW_LABEL at the secrets broker: each call goes
// through the airlock proxy with the grant's placeholder as its token, which the proxy swaps for
// the profile's token. apiBase is GitHub's REST API.
type mergeWindowLabels struct {
	broker  *brokertokens.Client
	client  *http.Client
	apiBase string
}

// newMergeWindowLabels is the label writer of a gated window: it builds the broker client of
// broker, refusing a deployment that sets no broker, and asks the broker once for
// GITHUB_MERGE_WINDOW_LABEL and reads each of repos through it (brokertokens.Client.Probe), so a
// gate whose profile the broker does not serve, or whose token cannot read a gated repository,
// stops the start rather than failing each write.
func newMergeWindowLabels(ctx context.Context, broker brokertokens.Config, apiBase string, repos []string) (*mergeWindowLabels, error) {
	if broker == (brokertokens.Config{}) {
		return nil, errors.New("DISPATCH_MERGE_WINDOW_CI_GATE names repositories, and no secrets broker is set (DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL, DISPATCH_BROKER_CA_FILE): the label is written through its GITHUB_MERGE_WINDOW_LABEL profile")
	}
	client, err := brokertokens.New(broker)
	if err != nil {
		return nil, err
	}
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	apiBase = strings.TrimRight(apiBase, "/")
	if failed := client.Probe(ctx, apiBase, repos, []string{brokertokens.GITHUB_MERGE_WINDOW_LABEL}); len(failed) > 0 {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: the broker's %s profile does not serve the gated repositories: %w",
			brokertokens.GITHUB_MERGE_WINDOW_LABEL, failed[brokertokens.GITHUB_MERGE_WINDOW_LABEL])
	}
	return &mergeWindowLabels{broker: client, client: client.HTTPClient(), apiBase: apiBase}, nil
}

// AddHeld is POST /repos/{repo}/issues/{number}/labels with HeldLabel, which answers every label
// the pull request holds after it.
func (l *mergeWindowLabels) AddHeld(ctx context.Context, repo string, number int) ([]string, error) {
	body, err := json.Marshal(map[string][]string{"labels": {mergewindow.HeldLabel}})
	if err != nil {
		return nil, err
	}
	labels, _, err := l.write(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number), body)
	return labels, err
}

// RemoveHeld is DELETE /repos/{repo}/issues/{number}/labels/{HeldLabel}, which answers every
// label the pull request holds after it, and 404 where it held no such label
// (mergewindow.ErrHeldLabelAbsent).
func (l *mergeWindowLabels) RemoveHeld(ctx context.Context, repo string, number int) ([]string, error) {
	labels, status, err := l.write(ctx, http.MethodDelete, fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo, number, url.PathEscape(mergewindow.HeldLabel)), nil)
	if status == http.StatusNotFound {
		return nil, mergewindow.ErrHeldLabelAbsent
	}
	return labels, err
}

// write sends one label write under the profile's grant and answers the label names of GitHub's
// answer and its status; any status but 200 is an error.
func (l *mergeWindowLabels) write(ctx context.Context, method, path string, body []byte) ([]string, int, error) {
	grant, err := l.broker.Grant(ctx, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(brokertokens.WithGrant(ctx, grant), labelWriteTimeout)
	defer cancel()
	target := l.apiBase + path
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("%s %s: %w", method, redact.URL(target), err)
	}
	req.Header.Set("Authorization", "Bearer "+grant.Placeholder)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%s %s through the airlock proxy: %w", method, redact.URL(target), redact.Cause(err, l.apiBase))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%s %s: read the answer: %w", method, redact.URL(target), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("%s %s through the airlock proxy answered HTTP %d", method, redact.URL(target), resp.StatusCode)
	}
	var answered []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &answered); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%s %s: decode the labels: %w", method, redact.URL(target), err)
	}
	labels := make([]string, len(answered))
	for i, label := range answered {
		labels[i] = label.Name
	}
	return labels, resp.StatusCode, nil
}
