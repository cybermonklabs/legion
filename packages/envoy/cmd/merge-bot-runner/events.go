package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// eventSettings reads what the runner's event publisher needs from getenv: the bus's servers, the
// file holding this runner's service token, the Legion project token its subjects name, and the
// deployment's SOCKS5 proxy where it gives one. Every one is required but the proxy: a runner that
// published nothing would leave the merge bot waiting for events that never come, so it refuses to
// start rather than run silently.
//
//	NATS_URLS                          the bus's servers, comma-separated (required)
//	MERGE_BOT_RUNNER_NATS_TOKEN_FILE   the runner's projected service token (required)
//	MERGE_BOT_RUNNER_PROJECT_TOKEN     the Legion project token of its event subjects (required)
//	ENVOY_NATS_SOCKS5_PROXY            the deployment's proxy to the bus, where it has one
func eventSettings(getenv func(string) string) (runner.EventSettings, error) {
	s := runner.EventSettings{
		TokenFile:    getenv("MERGE_BOT_RUNNER_NATS_TOKEN_FILE"),
		ProjectToken: getenv("MERGE_BOT_RUNNER_PROJECT_TOKEN"),
		Proxy:        getenv("ENVOY_NATS_SOCKS5_PROXY"),
	}
	for url := range strings.SplitSeq(getenv("NATS_URLS"), ",") {
		if url = strings.TrimSpace(url); url != "" {
			s.URLs = append(s.URLs, url)
		}
	}
	for _, required := range []struct {
		name  string
		empty bool
	}{
		{"NATS_URLS", len(s.URLs) == 0},
		{"MERGE_BOT_RUNNER_NATS_TOKEN_FILE", s.TokenFile == ""},
		{"MERGE_BOT_RUNNER_PROJECT_TOKEN", s.ProjectToken == ""},
	} {
		if required.empty {
			return runner.EventSettings{}, fmt.Errorf("%s is required: the runner reports every run by its events", required.name)
		}
	}
	return s, nil
}
