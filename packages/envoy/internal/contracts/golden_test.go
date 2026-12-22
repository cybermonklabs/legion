package contracts

import (
	"bytes"
	"encoding/json"
	"flag"
	"github.com/sjawhar/envoy/internal/contracts/fixturetest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGoldens = flag.Bool("update", false, "update golden files")

type githubEnvelopeGolden struct {
	Topic          string          `json:"topic"`
	PayloadSummary string          `json:"payload_summary"`
	Payload        json.RawMessage `json:"payload"`
}
type githubGoldenFixture struct{ name, event string }

// The top-level goldens remain the daemon's single-envelope contract. Recorded deliveries replay
// every fan-out copy and the actual CI mapper output in recorded/, including intentional no-output
// observations. A newly recorded wildcard action joins the table without a shared event list.
var githubEnvelopeGoldenFixtures = func() []githubGoldenFixture {
	fixtures := []githubGoldenFixture{
		{"pull-request-opened", "pull_request"}, {"pull-request-opened-dotted-repository", "pull_request"},
		{"pull-request-synchronize", "pull_request"}, {"pull-request-closed-merged", "pull_request"},
		// A pull request that left the merge queue, with GitHub's reason for it.
		{"pull-request-dequeued", "pull_request"},
		{"issue-comment-created", "issue_comment"}, {"issue-comment-pr-created", "issue_comment"}, {"issue-comment-pr-legion-footer", "issue_comment"},
		{"pull-request-review-submitted", "pull_request_review"}, {"pull-request-review-comment-created", "pull_request_review_comment"},
		{"push", "push"}, {"check-run-actions-job-without-pr", "check_run"}, {"workflow-run-completed", "workflow_run"},
	}
	entries, err := os.ReadDir(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded"))
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		stem, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		event, _, _ := strings.Cut(stem, "-")
		fixtures = append(fixtures, githubGoldenFixture{"recorded/" + stem, event})
	}
	return fixtures
}()

//nolint:paralleltest // under -update it rewrites the goldens, which TestGithubTopicKindsHoldEveryTokenAfterTheRepository reads.
func TestGithubEnvelopeGoldens(t *testing.T) {
	written := map[string]bool{}
	for _, fixture := range githubEnvelopeGoldenFixtures {
		written[fixture.name+".json"] = true
		t.Run(fixture.name, func(t *testing.T) {
			raw := fixturetest.Github(t, githubGoldenDeliveries, fixture.name)
			body, err := DecodeGithubEvent(fixture.event, raw)
			if err != nil {
				t.Fatalf("decode typed body: %v", err)
			}
			input := GithubEnvelopeInput{Event: fixture.event, Delivery: "golden-" + fixture.name, Body: body}
			var got any
			goldenOf := func(item Envelope) githubEnvelopeGolden {
				if !json.Valid([]byte(item.Payload)) {
					t.Fatalf("invalid payload on %s: %q", item.Topic, item.Payload)
				}
				return githubEnvelopeGolden{item.Topic, item.PayloadSummary, json.RawMessage(item.Payload)}
			}
			if strings.Contains(fixture.name, "/") {
				items := GithubEnvelopes(input, "@legion")
				envelopes := make([]githubEnvelopeGolden, 0, len(items))
				for _, item := range items {
					envelopes = append(envelopes, goldenOf(item))
				}
				observations := GithubCIObservations(fixture.event, body, "")
				if observations == nil {
					observations = []CIObservation{}
				}
				got = struct {
					Envelopes      []githubEnvelopeGolden `json:"envelopes"`
					CIObservations []CIObservation        `json:"ci_observations"`
				}{envelopes, observations}
			} else {
				got = goldenOf(GithubEnvelope(input))
			}
			encoded, err := json.MarshalIndent(got, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			encoded = append(encoded, '\n')
			path := filepath.Join(githubGoldens, fixture.name+".json")
			if *updateGoldens {
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, encoded, 0644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encoded, want) {
				t.Fatalf("normalized output mismatch in %s\ngot:\n%s\nwant:\n%s\nupdate with go test -run TestGithubEnvelopeGoldens ./internal/contracts/ -update", path, encoded, want)
			}
		})
	}
	listed := 0
	err := filepath.WalkDir(githubGoldens, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == githubGoldens {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		listed++
		name, err := filepath.Rel(githubGoldens, path)
		if err != nil {
			return err
		}
		if !written[filepath.ToSlash(name)] {
			t.Errorf("%s holds %s, which this test does not write", githubGoldens, name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if listed == 0 {
		t.Fatal("no golden was read")
	}
}
