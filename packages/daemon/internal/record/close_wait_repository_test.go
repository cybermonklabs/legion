package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

func TestRepositoryScopedBranchChecksKeepTheirOwnSubjects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, head, answer, reason string
		merged, unconfirmed              bool
		want                             CloseWait
	}{
		{name: "an open matching part at the source merge head", repo: cwLinkedRepo, head: cwOtherHead,
			answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "the final matching merge before another source branch merged", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes},
		{name: "a failed final matching merge keeps its deciding result", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsNo, reason: dispatch.PassStandsReasonFail,
			want: CloseWait{Checks: []CheckWait{{Check: "source-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "part-result", Commit: cwPartHead}}}},
		{name: "a foreign subject at the identical source SHA", repo: cwRepo, head: cwOtherHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a foreign subject at another SHA", repo: cwRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a final matching subject under its old repository name", repo: "acme/old-infra", head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes},
		{name: "a matching part waits when the selected source merge head is unconfirmed", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, unconfirmed: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := Merge{Number: 9, Repo: cwLinkedRepo, Head: cwOtherHead, HeadConfirmed: !tc.unconfirmed,
				SHA: cwEarlierSHA, Base: "source-release", MergedAt: cwEntered.Add(-time.Hour)}
			subject := cwSubject(tc.head, 8, tc.merged, tc.answer, tc.reason, "part-result")
			subject.Basis.Repo = tc.repo
			check := cwPart("source-part", subject)
			check.CIRepo = " Acme/Old-Infra.git "
			encoded, err := json.Marshal(CheckReadAnswer{
				Results: cwResults(check), AtMergeHead: cwAtHead("source-part", cwPass),
			})
			if err != nil {
				t.Fatal(err)
			}
			facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(), Merges: []Merge{source}, Entered: cwEntered,
				Renames: ghrepo.MustRenames(ghrepo.MustRename("acme/old-infra", cwLinkedRepo)),
				Read:    &CheckRead{ReadAt: cwEntered.Add(time.Minute), Answer: encoded}}
			if got := CloseWaitOf(facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CloseWaitOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}
