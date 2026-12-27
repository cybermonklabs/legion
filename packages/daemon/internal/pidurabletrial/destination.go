package pidurabletrial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	effectReply           = "dispatch.reply"
	effectDispatchComment = "dispatch.comment"
	effectGHComment       = "gh.comment"
	effectPassOn          = "legion.pass_on"
	effectDecision        = "legion.decision"
	effectWake            = "legion.wake"
	effectEnvoySend       = "envoy.send"
	effectEnvoyPublish    = "envoy.publish"
)

const destinationTimeout = 10 * time.Minute

type effect struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Body   string `json:"body"`
	Source string `json:"source"`
	URL    string `json:"url,omitempty"`
	At     any    `json:"at,omitempty"`
}

type destination struct {
	url    string
	source string
	client *http.Client
}

func newDestination(address, subcommand string) *destination {
	return &destination{
		url: strings.TrimRight(address, "/") + "/effects", source: fmt.Sprintf("%s:%d", subcommand, os.Getpid()),
		client: &http.Client{Timeout: destinationTimeout, Transport: &http.Transport{DisableKeepAlives: true}},
	}
}

func (d *destination) post(ctx context.Context, kind, key, body string) (effect, error) {
	sent := effect{Kind: kind, Key: key, Body: body, Source: d.source}
	encoded, err := json.Marshal(sent)
	if err != nil {
		return effect{}, err
	}
	var written effect
	if err := d.call(ctx, http.MethodPost, d.url, bytes.NewReader(encoded), http.StatusCreated, &written); err != nil {
		return effect{}, err
	}
	sent.ID, sent.URL, sent.At = written.ID, written.URL, time.Now().UTC().Format(time.RFC3339)
	return sent, nil
}

func (d *destination) list(ctx context.Context, kind string) ([]effect, error) {
	var listed struct {
		Effects []effect `json:"effects"`
	}
	err := d.call(ctx, http.MethodGet, d.url+"?"+url.Values{"kind": {kind}}.Encode(), nil, http.StatusOK, &listed)
	return listed.Effects, err
}

func (d *destination) call(ctx context.Context, method, address string, body io.Reader, want int, into any) error {
	request, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	switch {
	case err != nil:
		return fmt.Errorf("%s %s: %w", method, address, err)
	case response.StatusCode != want:
		return fmt.Errorf("%s %s answered %s: %s", method, address, response.Status, bytes.TrimSpace(raw))
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s %s: %w", method, address, err)
	}
	return nil
}
