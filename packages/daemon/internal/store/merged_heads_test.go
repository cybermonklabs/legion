package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const mergedHeadsProject = "legion"

func mergedHead(digit string) string { return strings.Repeat(digit, 40) }

type mergedHeadsRecord struct {
	t  *testing.T
	st *Store
}

func (r mergedHeadsRecord) write(what string, write func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error) {
	r.t.Helper()
	if err := Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return write(ctx, tx, record.NewStore())
	}); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r mergedHeadsRecord) issue(key, tree string) {
	r.t.Helper()
	putRunIssue(r.t, r.st, record.Issue{Key: key, Project: "LEGION", Tree: tree, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
}

func (r mergedHeadsRecord) merged(key string, number int, head string) {
	r.t.Helper()
	r.write("record the merge of "+key, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: number, Head: head, HeadConfirmed: true, SHA: mergedHead("e"), Base: "main", Repo: "acme/widgets"})
		return err
	})
}

func (r mergedHeadsRecord) pullRequest(key, branch string, number int, head string, state record.PullRequestState) {
	r.t.Helper()
	r.write("record pull request #"+branch, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: key, Repo: "acme/widgets", Number: number,
			Branch: branch, HeadSHA: head, HeadConfirmed: state == record.PullRequestMerged, Failing: []string{}})
	})
}

func (r mergedHeadsRecord) queuedStart(key, tree, head string) {
	r.t.Helper()
	row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: tree, Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Implement the next change.",
		StartAt: &record.StartAt{Bookmark: "legion/" + key, Base: "main", MergedHead: head}}, time.Now().UTC())
	if err != nil {
		r.t.Fatalf("encode the start of %s: %v", key, err)
	}
	r.write("queue the start of "+key, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.Enqueue(ctx, tx, row)
	})
}

func (r mergedHeadsRecord) nextChange(key string, number int, head string) {
	r.t.Helper()
	putRunIssue(r.t, r.st, record.Issue{Key: key, Project: "LEGION", Tree: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: key, Phase: phase.Admitted, Generation: 2, NextChange: 2, NextChanges: 1, Status: "todo", Rank: "U",
		LastDispatchSeq: 1, NextChangeStart: record.Merge{Number: number, Base: "main", Head: head}})
}

func (r mergedHeadsRecord) linkedMerge(key string, number int, head string) {
	r.t.Helper()
	r.write("record the linked merge of "+key, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: number, Head: head, SHA: mergedHead("e"), Base: "main", Repo: "acme/deploy"})
		return err
	})
}

func (r mergedHeadsRecord) delivery(key, tree string, role claim.Role, head string) {
	r.t.Helper()
	ctx := context.Background()
	token, err := claim.NewToken(mergedHeadsProject, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	c := tmuxClaim(token)
	c.Tree, c.Issue, c.Role = tree, key, role
	if _, err := r.st.PutClaim(ctx, c); err != nil {
		r.t.Fatalf("put the claim %s: %v", token, err)
	}
	pending := supervise.Delivery{ID: "outbox:7", Task: "Implement the next change.", Phase: phase.Implementing, QueuedAt: at(1)}
	if head != "" {
		pending.StartAt = supervise.StartAt{Bookmark: "legion/" + key, Base: "main", MergedHead: head}
	}
	if err := r.st.PutDelivery(ctx, token, pending); err != nil {
		r.t.Fatalf("put the delivery of %s: %v", token, err)
	}
}

func TestMergedHeadsAreConfirmedOwnRepositoryHeads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	r := mergedHeadsRecord{t: t, st: st}
	snapshot, started, delivered, task := mergedHead("9"), mergedHead("1"), mergedHead("2"), mergedHead("3")
	startMerge, linked := mergedHead("a"), mergedHead("b")
	for _, tc := range []struct {
		name  string
		issue string
		seed  func(issue string)
		want  []string
	}{
		{name: "the merge snapshot's head", issue: "LEGION-801", want: []string{snapshot},
			seed: func(issue string) { r.issue(issue, issue); r.merged(issue, 7, snapshot) }},
		{name: "the snapshot's head while a new pull request of the issue stands open on its branch", issue: "LEGION-802", want: []string{snapshot},
			seed: func(issue string) {
				r.issue(issue, issue)
				r.pullRequest(issue, "legion/"+issue, 7, snapshot, record.PullRequestMerged)
				r.pullRequest(issue, "legion/"+issue, 8, mergedHead("4"), record.PullRequestOpen)
			}},
		{name: "the snapshot's head and another merged pull request's, in order", issue: "LEGION-815", want: []string{task, snapshot},
			seed: func(issue string) {
				r.issue(issue, issue)
				r.merged(issue, 10, snapshot)
				r.pullRequest(issue, "legion/"+issue+"-a", 11, task, record.PullRequestMerged)
			}},
		{name: "a queued start authorizes no exclusion beside the confirmed snapshot", issue: "LEGION-803", want: []string{snapshot},
			seed: func(issue string) {
				r.issue(issue, issue)
				r.merged(issue, 7, snapshot)
				r.queuedStart(issue, issue, started)
			}},
		{name: "the head of the merge a next change starts from, beside a snapshot of a linked merge of another repository", issue: "LEGION-811",
			want: nil,
			seed: func(issue string) {
				r.nextChange(issue, 7, startMerge)
				r.linkedMerge(issue, 6990, linked)
			}},
		{name: "a pending delivery authorizes no exclusion beside the confirmed snapshot", issue: "LEGION-805", want: []string{snapshot},
			seed: func(issue string) {
				r.issue("LEGION-804", "LEGION-804")
				r.issue(issue, "LEGION-804")
				r.merged(issue, 7, snapshot)
				r.delivery(issue, "LEGION-804", claim.RoleImplementer, delivered)
				r.delivery("LEGION-804", "LEGION-804", claim.RoleImplementer, mergedHead("5"))
			}},
		{name: "a task's merged pull request's head, and not an open or a closed one's", issue: "LEGION-806", want: []string{task},
			seed: func(issue string) {
				r.issue(issue, issue)
				r.pullRequest(issue, "legion/"+issue+"-a", 1, task, record.PullRequestMerged)
				r.pullRequest(issue, "legion/"+issue+"-b", 2, mergedHead("6"), record.PullRequestOpen)
				r.pullRequest(issue, "legion/"+issue+"-c", 3, mergedHead("7"), record.PullRequestClosed)
			}},
		{name: "none for a record that names no merged head", issue: "LEGION-807",
			seed: func(issue string) {
				r.issue(issue, issue)
				r.merged(issue, 7, "c0de")
				r.pullRequest(issue, "legion/"+issue, 8, mergedHead("8"), record.PullRequestOpen)
				r.queuedStart(issue, issue, "")
				r.delivery(issue, issue, claim.RoleImplementer, "")
				r.delivery(issue, issue, claim.RoleTester, "not-a-commit")
			}},
		{name: "each head once where every place names it", issue: "LEGION-808", want: []string{snapshot},
			seed: func(issue string) {
				r.issue(issue, issue)
				r.pullRequest(issue, "legion/"+issue+"-a", 9, snapshot, record.PullRequestMerged)
				r.merged(issue, 9, snapshot)
				r.queuedStart(issue, issue, snapshot)
				r.delivery(issue, issue, claim.RoleImplementer, snapshot)
			}},
		{name: "nothing of another issue", issue: "LEGION-810",
			seed: func(issue string) {
				r.issue(issue, issue)
				r.issue("LEGION-809", "LEGION-809")
				r.merged("LEGION-809", 7, snapshot)
				r.pullRequest("LEGION-809", "legion/LEGION-809-a", 1, task, record.PullRequestMerged)
				r.queuedStart("LEGION-809", "LEGION-809", started)
				r.delivery("LEGION-809", "LEGION-809", claim.RoleImplementer, delivered)
			}},
		{name: "a queued start alone authorizes no exclusion", issue: "LEGION-812",
			seed: func(issue string) { r.issue(issue, issue); r.queuedStart(issue, issue, started) }},
		{name: "a next change alone authorizes no exclusion", issue: "LEGION-813",
			seed: func(issue string) { r.nextChange(issue, 7, startMerge) }},
		{name: "a pending delivery alone authorizes no exclusion", issue: "LEGION-814",
			seed: func(issue string) { r.issue(issue, issue); r.delivery(issue, issue, claim.RoleImplementer, delivered) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.t = t
			tc.seed(tc.issue)
			got, err := st.MergedHeads(context.Background(), mergedHeadsProject, tc.issue)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("MergedHeads(%s) = %q, %v; want %q", tc.issue, got, err, tc.want)
			}
		})
	}
	if got, err := st.MergedHeads(context.Background(), "acme", "LEGION-801"); err != nil || got != nil {
		t.Fatalf("MergedHeads of acme's LEGION-801 = %q, %v; want none: legion records it", got, err)
	}
}

func TestMergedHeadsRequireConfirmedOwnRepositoryEvidence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	r := mergedHeadsRecord{t: t, st: st}
	for i, tc := range []struct {
		name, head, repo, github, source, state string
		pull, confirmed, want                   bool
	}{
		{name: "unconfirmed snapshot", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/widgets"},
		{name: "confirmed SHA-1 snapshot", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/widgets", confirmed: true, want: true},
		{name: "confirmed SHA-256 snapshot", head: strings.Repeat("b", 64), repo: "acme/widgets", source: "acme/widgets", confirmed: true, want: true},
		{name: "case insensitive snapshot", head: strings.Repeat("a", 40), repo: "acme/old", github: "Acme/Widgets", source: "ACME/widgets", confirmed: true, want: true},
		{name: "linked snapshot", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/linked", confirmed: true},
		{name: "missing issue identity", head: strings.Repeat("a", 40), source: "acme/widgets", confirmed: true},
		{name: "missing snapshot identity", head: strings.Repeat("a", 40), repo: "acme/widgets", confirmed: true},
		{name: "unconfirmed merged pull", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "merged"},
		{name: "confirmed SHA-1 pull", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "merged", confirmed: true, want: true},
		{name: "confirmed SHA-256 pull", head: strings.Repeat("b", 64), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "merged", confirmed: true, want: true},
		{name: "case insensitive pull", head: strings.Repeat("a", 40), repo: "acme/old", github: "Acme/Widgets", source: "ACME/widgets", pull: true, state: "merged", confirmed: true, want: true},
		{name: "linked pull", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/linked", pull: true, state: "merged", confirmed: true},
		{name: "missing pull issue identity", head: strings.Repeat("a", 40), source: "acme/widgets", pull: true, state: "merged", confirmed: true},
		{name: "reopened pull", head: strings.Repeat("a", 40), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "open", confirmed: true},
		{name: "closed pull", head: strings.Repeat("c", 40), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "closed", confirmed: true},
		{name: "short id", head: strings.Repeat("a", 39), repo: "acme/widgets", source: "acme/widgets", confirmed: true},
		{name: "long id", head: strings.Repeat("a", 65), repo: "acme/widgets", source: "acme/widgets", confirmed: true},
		{name: "uppercase id", head: strings.Repeat("A", 64), repo: "acme/widgets", source: "acme/widgets", confirmed: true},
		{name: "SHA-1 zeros", head: strings.Repeat("0", 40), repo: "acme/widgets", source: "acme/widgets", confirmed: true},
		{name: "SHA-256 zeros", head: strings.Repeat("0", 64), repo: "acme/widgets", source: "acme/widgets", pull: true, state: "merged", confirmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.t = t
			key := fmt.Sprintf("LEGION-%d", 900+i)
			r.issue(key, key)
			r.write("seed recorded merge evidence", func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := tx.Exec(ctx, `update issues set repo=$2, github_repo=$3 where key=$1`, key, tc.repo, tc.github); err != nil {
					return err
				}
				if !tc.pull {
					_, err := tx.Exec(ctx, `update issues set merge_number=7, merge_repo=$2, merge_head=$3, merge_head_confirmed=$4 where key=$1`,
						key, tc.source, tc.head, tc.confirmed)
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: tc.source, Number: 1000 + i,
					Branch: "legion/" + key, HeadSHA: tc.head, State: record.PullRequestState(tc.state), Failing: []string{}}); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update pull_requests set head_confirmed=$3 where issue=$1 and number=$2`, key, 1000+i, tc.confirmed)
				return err
			})
			var want []string
			if tc.want {
				want = []string{tc.head}
			}
			if got, err := st.MergedHeads(t.Context(), mergedHeadsProject, key); err != nil || !slices.Equal(got, want) {
				t.Fatalf("MergedHeads = %q, %v; want %q", got, err, want)
			}
		})
	}
}
