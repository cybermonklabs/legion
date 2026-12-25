package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const reviewCheckRefusesACredential = "text=$(cat)\nprintf '%s' \"$text\" >\"$REVIEW_CHECK_SAW\"\n" +
	"if printf '%s\\n' \"$text\" | grep -Eq 'gh[pousr]_[A-Za-z0-9]{36,}'; then\n" +
	"  echo 'LEAK CHECK: refusing this text: line 1 holds a credential (github-pat)'\n" +
	"  exit 3\n" +
	"fi\n" +
	"exit 0\n"

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func reviewTextStandIn(t *testing.T, script string) (check TextCheck, saw string, log *syncBuffer, logger *slog.Logger) {
	t.Helper()
	standIn := leakguardtest.Write(t, t.TempDir(), script)
	saw = filepath.Join(t.TempDir(), "saw")
	env := []string{"PATH=" + os.Getenv("PATH"), "REVIEW_CHECK_SAW=" + saw}
	check = func(ctx context.Context, text string) error {
		return leakguard.New(leakguard.Options{Check: standIn, Env: env}).Text(ctx, leakguard.TextRequest{Text: text})
	}
	log = &syncBuffer{}
	return check, saw, log, slog.New(slog.NewTextHandler(log, nil))
}

func aFakeGitHubToken() string {
	sum := sha256.Sum256([]byte("a token the review route's test plants"))
	return "ghp_" + hex.EncodeToString(sum[:18])
}

func TestTheLeakCheckRefusesAReviewThatCarriesACredential(t *testing.T) {
	t.Parallel()
	token := aFakeGitHubToken()
	for _, tc := range []struct {
		name    string
		request map[string]any
	}{
		{name: "in its body", request: map[string]any{"event": "request_changes", "body": "Rotate " + token + " before the merge."}},
		{name: "in an inline finding", request: map[string]any{"event": "request_changes", "body": "One finding.",
			"comments": []map[string]any{{"path": "src/main.go", "line": 7, "side": "RIGHT", "body": "This line holds " + token + "."}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check, saw, _, logger := reviewTextStandIn(t, reviewCheckRefusesACredential)
			h, _, github := newReviewHarnessWith(t, func(opts *Options) { opts.ReviewTextCheck, opts.Log = check, logger })
			reviewer := inReview(t, h)
			tc.request["grantId"] = reviewer.grant(t)

			said := refused(t, submitReview(h, tc.request), http.StatusUnprocessableEntity, "REVIEW_TEXT_REFUSED")

			if want := "LEAK CHECK: refusing the review of acme/widgets#42: the shared public leak check refused it"; !strings.Contains(said, want) {
				t.Errorf("the refusal says %q, want it to hold %q", said, want)
			}
			if creates := github.creates(); len(creates) != 0 {
				t.Errorf("GitHub was asked to create %+v, want nothing posted", creates)
			}
			if text, err := os.ReadFile(saw); err != nil || !strings.Contains(string(text), token) {
				t.Errorf("the check saw %q (%v), want the review's text", text, err)
			}
			assertIssuePhase(t, h, phase.Reviewing)
		})
	}
}

func TestACleanReviewIsCheckedThenPosted(t *testing.T) {
	t.Parallel()
	check, saw, log, logger := reviewTextStandIn(t, reviewCheckRefusesACredential)
	h, _, github := newReviewHarnessWith(t, func(opts *Options) { opts.ReviewTextCheck, opts.Log = check, logger })
	reviewer := inReview(t, h)

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes", "body": "The empty list is not covered.",
		"comments": []map[string]any{{"path": "src/main.go", "line": 7, "side": "RIGHT", "body": "Cover the empty list here."}}}))

	if text, err := os.ReadFile(saw); err != nil || string(text) != "The empty list is not covered.\nCover the empty list here." {
		t.Errorf("the check saw %q (%v), want the body and the inline finding", text, err)
	}
	if creates := github.creates(); len(creates) != 1 {
		t.Errorf("GitHub was asked to create %d reviews, want the one", len(creates))
	}
	if strings.Contains(log.String(), "went out unchecked") {
		t.Errorf("the daemon logged a review that went out unchecked: %s", log.String())
	}
	assertIssuePhase(t, h, phase.Implementing)
}

//nolint:paralleltest // it sets XDG_STATE_HOME and LEGION_LEAK_CHECK_DEADLINE of the whole process.
func TestAReviewWhoseLeakCheckDoesNotFinishIsPostedAndRecorded(t *testing.T) {
	for _, tc := range []struct {
		name, script, deadline, why string
	}{
		{name: "a check that cannot finish", script: leakguardtest.CannotFinish, why: "the shared public leak check could not finish (exit 2)"},
		{name: "a check that outlives its bound", script: "cat >/dev/null 2>&1\nsleep 20\nexit 0\n", deadline: "1",
			why: "the leak check ran out of its bound of 1 s (LEGION_LEAK_CHECK_DEADLINE)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			t.Setenv(leakguard.DeadlineVar, tc.deadline)
			check, _, log, logger := reviewTextStandIn(t, tc.script)
			h, _, github := newReviewHarnessWith(t, func(opts *Options) { opts.ReviewTextCheck, opts.Log = check, logger })
			reviewer := inReview(t, h)
			started := time.Now()

			submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}))

			if took := time.Since(started); took > 15*time.Second {
				t.Errorf("the review waited %s for its check", took.Round(time.Second))
			}
			if creates := github.creates(); len(creates) != 1 {
				t.Errorf("GitHub was asked to create %d reviews, want the one", len(creates))
			}
			if logged := log.String(); !strings.Contains(logged, "api: a review went out unchecked: its leak check did not finish") || !strings.Contains(logged, tc.why) {
				t.Errorf("the daemon logged %q, want the review that went out unchecked and %q", logged, tc.why)
			}
			recorded, err := os.ReadFile(filepath.Join(state, "public-leak-check", "misses.jsonl"))
			if want := `"mode":"text","destination":"acme/widgets","why":"` + tc.why + `"}`; err != nil || strings.Count(string(recorded), "\n") != 1 || !strings.Contains(string(recorded), want) {
				t.Errorf("the misses file holds %q (%v), want one record holding %q", recorded, err, want)
			}
		})
	}
}

func TestAReviewWithNoLeakCheckConfiguredIsPosted(t *testing.T) {
	t.Parallel()
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}))
	if creates := github.creates(); len(creates) != 1 {
		t.Errorf("GitHub was asked to create %d reviews, want the one", len(creates))
	}
}
