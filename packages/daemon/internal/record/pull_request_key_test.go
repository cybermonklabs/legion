package record

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// keyedPullRequest is an open pull request of LEGION-208 in repo, numbered number, on the issue's
// own branch, onto base.
func keyedPullRequest(repo string, number int, base string) PullRequest {
	return PullRequest{Issue: planIssue, Repo: repo, Number: number, Branch: "legion/" + planIssue, Base: base,
		HeadSHA: fmt.Sprintf("head-%d", number), Failing: []string{}, State: PullRequestOpen}
}

// A row of each kind that names a pull request by its number, as the release before this one
// wrote it, carries no repository: that release read each in its issue's repository. Such a row
// still decodes, and it names the issue's repository (D8 of dispatch://INFRA-5910): a merge-queue
// read, a merge-queue removal, a conflict's second read and a merge forward's message. A row of
// this release names the repository it carries, in another repository than the issue's too.
func TestAnOutboxRowOfTheReleaseBeforeReadsInTheIssuesRepository(t *testing.T) {
	const issueRepo, otherRepo = "acme/widgets", "acme/gadgets"
	firstRead := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		kind    OutboxKind
		payload string
	}{
		{OutboxKindMergeQueueRead, `{"number":42,"head":"c0de"}`},
		{OutboxKindMergeQueueRemoval, `{"number":42,"head":"c0de","unread":true}`},
		{OutboxKindConflictConfirm, `{"number":42,"head":"c0de","firstReadAt":"` + firstRead.Format(time.RFC3339) + `"}`},
		{OutboxKindMergeForward, `{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"implementing","pullRequest":42,"why":"` +
			string(ConflictCheckNotGreen) + `"}`},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			for _, tc := range []struct {
				payload, want string
			}{
				{row.payload, issueRepo},
				{row.payload[:len(row.payload)-1] + `,"repo":"` + otherRepo + `"}`, otherRepo},
			} {
				payload, err := DecodeOutboxPayload(OutboxRow{ID: 7, Kind: row.kind, Issue: planIssue, Payload: json.RawMessage(tc.payload)})
				if err != nil {
					t.Fatalf("decode the row %s: %v", tc.payload, err)
				}
				named, ok := payload.(interface{ RepoOf(issueRepo string) string })
				if !ok {
					t.Fatalf("the %s payload %T names no repository of its pull request", row.kind, payload)
				}
				if got := named.RepoOf(issueRepo); got != tc.want {
					t.Fatalf("the row %s names the repository %q, want %q", tc.payload, got, tc.want)
				}
			}
		})
	}
}

// GitHub's draft clock, not a handler's copy or the run's generation, owns the flag.
func TestPullRequestDraftObservationsAreFencedAndSurviveOtherWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	issue := issueFixture(planIssue)
	pr := keyedPullRequest("acme/widgets", 41, issue.DefaultBranch)
	at := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		pr.Draft, pr.DraftAt = true, at
		must(t, records.PutPullRequest(ctx, tx, pr))
		read := func(draft bool, clock time.Time) {
			t.Helper()
			got, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			if got == nil || got.Draft != draft || !got.DraftAt.Equal(clock) {
				t.Fatalf("draft observation = %+v, want draft %t at %s", got, draft, clock)
			}
		}
		read(false, time.Time{})
		for i, row := range []struct {
			name    string
			draft   bool
			at      time.Time
			changed bool
			want    bool
			clock   time.Time
		}{
			{"unclocked first", true, time.Time{}, true, true, time.Time{}},
			{"first clock", false, at, true, false, at},
			{"newer", true, at.Add(time.Minute), true, true, at.Add(time.Minute)},
			{"older", false, at, false, true, at.Add(time.Minute)},
			{"equal", false, at.Add(time.Minute), true, false, at.Add(time.Minute)},
			{"same flag newer clock", false, at.Add(2 * time.Minute), false, false, at.Add(2 * time.Minute)},
			{"zero keeps clock", true, time.Time{}, true, true, at.Add(2 * time.Minute)},
		} {
			// The daemon's own clock, a different instant per row: only a row that changes the flag
			// stamps it.
			recordedAt := at.Add(time.Hour + time.Duration(i)*time.Second)
			before, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			changed, err := records.SetPullRequestDraft(ctx, tx, "ACME/WIDGETS", 41, row.draft, row.at, recordedAt)
			must(t, err)
			if changed != row.changed {
				t.Fatalf("%s: changed = %t, want %t", row.name, changed, row.changed)
			}
			read(row.want, row.clock)
			after, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			wantChangedAt := before.DraftChangedAt
			if row.changed {
				wantChangedAt = recordedAt
			}
			if !after.DraftChangedAt.Equal(wantChangedAt) {
				t.Fatalf("%s: DraftChangedAt = %s, want %s", row.name, after.DraftChangedAt, wantChangedAt)
			}
		}
		stale := pr
		stale.Draft, stale.DraftAt, stale.HeadSHA = false, time.Time{}, "new-head"
		must(t, records.PutPullRequest(ctx, tx, stale))
		read(true, at.Add(2*time.Minute))
		_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
		must(t, err)
		read(true, at.Add(2*time.Minute))
		changed, err := records.SetPullRequestDraft(ctx, tx, "acme/widgets", 9999, true, at, at)
		must(t, err)
		missing, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 9999)
		must(t, err)
		if changed || missing != nil {
			t.Fatalf("absent pull request: changed %t, row %+v; want no write", changed, missing)
		}
	})
}
