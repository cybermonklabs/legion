package notify

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

const capturedKeptAnswersDir = "testdata/publish-kept"

var capturedKeptAnswerRules = map[string]capturedAnswerRule{
	"200-holder":                  {reading: readHolder, status: 200, fields: map[string]any{"holder": "ses_capture_holder", "holder_state": "live"}},
	"202-unclaimed":               {reading: readKept, status: 202, fields: map[string]any{"kept": true, "kept_reason": "unclaimed"}},
	"403-capability":              {reading: readRefusedByHolder, status: 403, fields: map[string]any{"reason": "capability", "holder": "ses_capture_holder"}},
	"403-publish-denied":          {reading: readPublishDenied, status: 403, errorHas: listenerwire.PublishDeniedPrefix},
	"503-maybe-stored-in-process": {reading: readAnswerLost, status: 503, retryAfter: "1", fields: map[string]any{"code": listenerwire.CodeMaybeStored}},
}

// TestEveryKeptPublishAnswerHasACapturedFixture holds each kept answer's fixture to its rule and
// to the listener commit listener.rev declares, then replays it: PublishKeptNotice sends the
// captured request's bytes again and reads the captured answer as the rule's reading says. With
// capture.sh's two variables set (capturedRun) it judges that run's directory against the
// listener commit the run built instead, so a kept capture and the committed set pass one judge.
func TestEveryKeptPublishAnswerHasACapturedFixture(t *testing.T) {
	t.Parallel()
	fixtures, captured, err := capturedRun()
	if err != nil {
		t.Fatal(err)
	}
	if !captured {
		raw, err := os.ReadFile(filepath.Join(capturedKeptAnswersDir, "listener.rev"))
		if err != nil {
			t.Fatalf("read the kept captures' listener pin: %v", err)
		}
		pin := strings.TrimSuffix(string(raw), "\n")
		if !capturedCommit.MatchString(pin) {
			t.Fatalf("%s/listener.rev names %q, not the full commit of the listener its fixtures were captured from", capturedKeptAnswersDir, pin)
		}
		fixtures = capturedFixtures{dir: capturedKeptAnswersDir, listener: pin}
	}
	fixtures.kept = true
	for _, problem := range unlistedCaptureProblems(fixtures.dir, capturedKeptAnswerRules) {
		t.Error(problem)
	}
	for _, id := range slices.Sorted(maps.Keys(capturedKeptAnswerRules)) {
		rule := capturedKeptAnswerRules[id]
		if status, _, _ := strings.Cut(id, "-"); status != strconv.Itoa(rule.status) {
			t.Errorf("the kept answer %s is listed as a %d", id, rule.status)
		}
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			if problems := capturedFixtureProblems(fixtures, id); len(problems) != 0 {
				t.Fatal(strings.Join(problems, "\n"))
			}
			fixture, sent, err := publishfixture.Read(fixtures.dir, id)
			if err != nil {
				t.Fatal(err)
			}
			delivery, replayed, err := replayPublishCapture(t, fixture, sent, true)
			if !bytes.Equal(replayed, sent) {
				t.Errorf("replayed request = %q, want the captured bytes %q", replayed, sent)
			}
			var accepted bool
			switch rule.reading {
			case readHolder:
				accepted = err == nil && delivery == (Delivery{Holder: "ses_capture_holder"})
			case readKept:
				accepted = err == nil && delivery == (Delivery{Kept: true})
			case readRefusedByHolder:
				var refused ErrRefusedByHolder
				accepted = errors.As(err, &refused) && refused.Holder == "ses_capture_holder" && !errors.Is(err, ErrAnswerLost)
			case readPublishDenied:
				var denied ErrPublishDenied
				accepted = errors.As(err, &denied) && !errors.Is(err, ErrAnswerLost)
			case readAnswerLost:
				accepted = errors.Is(err, ErrAnswerLost)
			}
			if !accepted {
				t.Fatalf("kept publish of %s = %+v, %v", id, delivery, err)
			}
		})
	}
}
