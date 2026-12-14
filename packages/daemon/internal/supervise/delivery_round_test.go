package supervise

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The one place each prompt of a delivery is composed (Delivery.message) ends each task of the
// reviewer with the daemon's two sentences of its review round, and puts the round's contract
// with its Legion footer before them. A task that says it holds them (RoundNamed), as each the
// workflow queues for the reviewer does, keeps its own; a task of the reviewer that does not say so
// is given them naming no commit and no entry, though its own text ends with words of the same
// shape: a task the release before queued, or an operator's. A task of another role, and the
// relaunch's record, which is no task, get neither.
func TestEachTaskOfTheReviewerIsSentEndingWithTheDaemonsSentences(t *testing.T) {
	const (
		reviewed = "5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c"
		launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
		body     = "Continue. Phase: reviewing. Reason: as requested."
	)
	task := body + reviewround.Sentences(reviewed, 2)
	reviewer := Claim{Role: claim.RoleReviewer, Session: "ses-review", ReviewLaunchHead: launched}
	for _, tc := range []struct {
		name      string
		delivery  Delivery
		begins    string
		sentences string
		entry     int64
	}{
		{name: "a reviewer's task with no fact", delivery: Delivery{ID: "outbox:1", Task: task},
			begins: task, sentences: reviewround.Sentences("", 0)},
		{name: "a reviewer's task that names its round", delivery: Delivery{ID: "outbox:2", Task: task, RoundNamed: true},
			begins: body, sentences: reviewround.Sentences(reviewed, 2), entry: 2},
		{name: "an operator's task to the reviewer", delivery: Delivery{ID: "OPERATORID", Task: "look again"},
			begins: "look again", sentences: reviewround.Sentences("", 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := tc.delivery.message(reviewer)
			cut, sentences, named := reviewround.Split(got)
			if !named || sentences != tc.sentences || !strings.HasPrefix(got, tc.begins) {
				t.Fatalf("the reviewer is sent %q, want it to begin %q and end with %q", got, tc.begins, tc.sentences)
			}
			if footer := sentFooter(t, cut); footer.Session != reviewer.Session || footer.Head != launched || footer.Entry != tc.entry {
				t.Fatalf("the reviewer's footer names %+v, want session %s, head %s and entry %d", footer, reviewer.Session, launched, tc.entry)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		delivery Delivery
	}{
		{name: "another role's task", role: claim.RoleImplementer, delivery: Delivery{ID: "outbox:3", Task: task, Phase: phase.Implementing}},
		{name: "the relaunch's record to the reviewer", role: claim.RoleReviewer, delivery: Delivery{ID: relaunchTaskID(), Task: "the record"}},
		{name: "a merger's task outside merging", role: claim.RoleMerger, delivery: Delivery{ID: "outbox:4", Task: task, Phase: phase.Verifying}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := tc.delivery.message(Claim{Role: tc.role}); got != tc.delivery.Task {
				t.Fatalf("the %s is sent %q, want its task as it stands", tc.role, got)
			}
		})
	}
	merging := Delivery{ID: "outbox:5", Task: "Continue. Phase: merging.", Phase: phase.Merging}
	if got, _ := merging.message(Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}); !strings.HasPrefix(got, merging.Task) || !strings.Contains(got, "Dispatch: LEGION-208") {
		t.Fatalf("the merger in merging is sent %q, want its task and then the rules before a merge, naming its issue's Dispatch line", got)
	}
}

// sentFooter is the Legion footer the contract in text gives the reviewer, decoded as intake decodes
// a review's (intake.PullRequestReview's lastLegionFooter and LegionEntry): a JSON object whose
// entry is a string of digits, or absent.
func sentFooter(t *testing.T, text string) sentLegionFooter {
	t.Helper()
	_, line, ok := strings.Cut(text, "<!-- legion:")
	if !ok {
		t.Fatalf("%q gives the reviewer no Legion footer", text)
	}
	line, _, ok = strings.Cut(line, "-->")
	if !ok {
		t.Fatalf("%q gives the reviewer an unclosed Legion footer", text)
	}
	var decoded struct {
		Session string `json:"session"`
		Head    string `json:"head"`
		Entry   string `json:"entry"`
	}
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("the reviewer's Legion footer %q is no JSON object: %v", line, err)
	}
	footer := sentLegionFooter{Session: decoded.Session, Head: decoded.Head}
	if decoded.Entry != "" {
		entry, err := strconv.ParseInt(decoded.Entry, 10, 64)
		if err != nil {
			t.Fatalf("the reviewer's Legion footer names entry %q, which is no number", decoded.Entry)
		}
		footer.Entry = entry
	}
	return footer
}

type sentLegionFooter struct {
	Session, Head string
	Entry         int64
}
