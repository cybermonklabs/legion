// cmd/cipherd/meter_sources_test.go
// What the GitHub meter's passes read (meterSources): the github-app and github-installations
// secrets the live policy serves, each value read from the secret store at each pass. The row runs
// the meter on them against the GitHub stand-in, in this process, with no broker and no database.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubmeter"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// failingRead is a store whose read of one source, failing, fails as a store that does not
// answer does, and which reads every other source from Reader.
type failingRead struct {
	secretstore.Reader
	failing string
}

func (r failingRead) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if source == r.failing {
		return "", errors.New("the secret store did not answer")
	}
	return r.Reader.Read(ctx, source, opts)
}

// recordsOf is every JSON record logged in written whose msg is message.
func recordsOf(t *testing.T, written, message string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.Lines(written) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a logged line is no JSON object: %q", line)
		}
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

// TestTheMeterReadsEveryOtherSourceBesideOneItCannotRead: two github-app secrets the policy serves,
// APP_GOOD and APP_BAD, whose value the store does not answer at the pass. The pass reads APP_GOOD
// all the same: the stand-in's installation of its App gets its line, with GitHub's quota and no
// error, and one warning names APP_BAD and why, never a value.
//
// The named revert: fail the pass's sources on the secret it cannot read, and the meter reads no
// source at all, so the good App's installation gets no line.
func TestTheMeterReadsEveryOtherSourceBesideOneItCannotRead(t *testing.T) {
	t.Parallel()
	value := policytest.TypeValue(policy.TypeGitHubApp)
	local := memory.New(
		policytest.TypeSecret("APP_GOOD", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, value),
		policytest.TypeSecret("APP_BAD", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, value),
	)
	current := policytest.ProfiledCurrent(t, local, policytest.ProfilesFile(policytest.AppProfile("APP_GOOD"), policytest.AppProfile("APP_BAD")))
	for _, name := range []string{"APP_GOOD", "APP_BAD"} {
		if _, served := current.Get().Secrets[name]; !served {
			t.Fatalf("the policy serves no %s; want both Apps served, so the pass reads both", name)
		}
	}
	_, bad, _, err := policy.ParseTypeSource(current.Get().Secrets["APP_BAD"].Source)
	if err != nil {
		t.Fatal(err)
	}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41}})
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.AnswerCipherd)

	warnings, lines := &cmdtest.LockedBuffer{}, &cmdtest.LockedBuffer{}
	meter := githubmeter.New(githubmeter.Options{
		Base:    service.URL(),
		Sources: meterSources(current, failingRead{Reader: local, failing: bad}, slog.New(slog.NewJSONHandler(warnings, nil))),
		Log:     slog.New(slog.NewJSONHandler(lines, nil)),
	})
	meter.BeginLast()()

	var good []map[string]any
	for _, line := range recordsOf(t, lines.String(), githubrate.Msg) {
		if line["installation_id"] == "41" {
			good = append(good, line)
		}
	}
	if len(good) != 1 || good[0]["error"] != nil || good[0]["core_used"] == nil {
		t.Fatalf("the pass wrote %v of the good App's installation 41; want one line with GitHub's quota and no error:\n%s", good, lines.String())
	}
	warned := recordsOf(t, warnings.String(), "githubmeter: the meter's pass reads its other sources without this one, whose value it could not read")
	if len(warned) != 1 || warned[0]["secret"] != "APP_BAD" || warned[0]["level"] != slog.LevelWarn.String() || !strings.Contains(fmt.Sprint(warned[0]["error"]), "did not answer") {
		t.Errorf("the pass warned %v; want one warning naming APP_BAD and the store's failure:\n%s", warned, warnings.String())
	}
	if strings.Contains(warnings.String(), "PRIVATE KEY") {
		t.Errorf("a warning holds the App's private key:\n%s", warnings.String())
	}
}
