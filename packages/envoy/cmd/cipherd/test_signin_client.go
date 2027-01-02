//go:build cipher_test_time_unit

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/signinends"
)

func init() {
	newSignInClient = func(list config.SignInList, _ []signinends.Kind) (signinends.Client, error) {
		return testSignInClient{url: strings.TrimSuffix(list.URL, "/"), http: &http.Client{Timeout: 10 * time.Second}}, nil
	}
}

// testSignInClient asks a signinendstest.Service over HTTP. It checks no signature.
type testSignInClient struct {
	url  string
	http *http.Client
}

type testSignInAnswer struct {
	Changes     signinends.Changes
	Page        signinends.Page
	Restart     *signinends.RestartError
	Unsupported *signinends.UnsupportedKindError
}

func (c testSignInClient) Changes(ctx context.Context, after signinends.Position) (signinends.Changes, error) {
	answer, err := c.ask(ctx, "/changes", after)
	return answer.Changes, err
}

func (c testSignInClient) Snapshot(ctx context.Context, from signinends.Cursor) (signinends.Page, error) {
	answer, err := c.ask(ctx, "/snapshot", from)
	return answer.Page, err
}

func (c testSignInClient) ask(ctx context.Context, path string, asked any) (answer testSignInAnswer, err error) {
	body, err := json.Marshal(asked)
	if err != nil {
		return answer, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(body))
	if err != nil {
		return answer, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return answer, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return answer, fmt.Errorf("the sign-in service answers %s", response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return answer, err
	}
	switch {
	case answer.Restart != nil:
		return answer, answer.Restart
	case answer.Unsupported != nil:
		return answer, answer.Unsupported
	}
	return answer, nil
}
