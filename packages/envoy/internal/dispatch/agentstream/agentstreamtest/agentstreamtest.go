// Package agentstreamtest provides a core NATS hub with real per-session grants.
package agentstreamtest

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// Hub starts NATS with Dispatch's user and one natsgrant.Session user per ID.
// It returns the URL, a connection as Dispatch, and the user seeds by session ID.
func Hub(t *testing.T, sessions ...string) (string, *nats.Conn, map[string]string) {
	t.Helper()
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = strconv.Quote(subject)
		}
		return strings.Join(quoted, ", ")
	}
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return fmt.Sprintf("{ allow: [%s] }", quote(allow))
		}
		return fmt.Sprintf("{ allow: [%s], deny: [%s] }", quote(allow), quote(deny))
	}
	seeds := map[string]string{}
	entries := make([]string, 0, len(sessions))
	for _, sessionID := range sessions {
		seed, public := testnkeys.User(t)
		seeds[sessionID] = seed
		grant, err := natsgrant.Session(sessionID)
		if err != nil {
			t.Fatalf("the grant of %s: %v", sessionID, err)
		}
		entries = append(entries, fmt.Sprintf("{ nkey: %q, permissions: { publish: %s, subscribe: %s } }",
			public, rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny)))
	}
	config := fmt.Sprintf(`authorization {
  users = [
    { user: dispatch, password: dispatch }
    %s
  ]
}
`, strings.Join(entries, "\n    "))
	_, uri := testnats.StartConfig(t, config, nil, false)
	dispatch, err := nats.Connect(uri, nats.UserInfo("dispatch", "dispatch"))
	if err != nil {
		t.Fatalf("connect as Dispatch's user: %v", err)
	}
	t.Cleanup(dispatch.Close)
	return uri, dispatch, seeds
}

type StopCase struct {
	Name  string          `json:"name"`
	Valid bool            `json:"valid"`
	Value json.RawMessage `json:"value"`
}

// StopCases reads the shared wire fixtures from the API and agentstream packages' directories.
func StopCases(t *testing.T) (interrupts, answers []StopCase) {
	t.Helper()
	const path = "../../../../contracts/fixtures/agent-stream-stop.json"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fixtures struct {
		Interrupts []StopCase `json:"interrupts"`
		Answers    []StopCase `json:"interruptAnswers"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if len(fixtures.Interrupts) == 0 || len(fixtures.Answers) == 0 {
		t.Fatal("the shared wire fixture needs interrupt and answer cases")
	}
	return fixtures.Interrupts, fixtures.Answers
}
