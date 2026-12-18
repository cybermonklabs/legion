package record

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// reviewAssignmentFixture is an assignment of pull request number of acme/widgets at head to the
// reviewer of issue, written by its tree's architect at the generation of issueFixture.
func reviewAssignmentFixture(issue string, number int, head string) ReviewAssignment {
	return ReviewAssignment{Issue: issue, Generation: 3, TreeGeneration: 3, Repo: "acme/widgets", Number: number, Head: head,
		AssignedBy: "legion-LEGION-301-architect", AssignedAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)}
}

// readReviewAssignment is issue's assignment as the store reads it back, nil where it holds none.
func readReviewAssignment(t *testing.T, records *Postgres, tx pgx.Tx, issue string) *ReviewAssignment {
	t.Helper()
	assigned, err := records.ReviewAssignmentOf(context.Background(), tx, issue)
	must(t, err)
	return assigned
}

// An issue holds one assignment: the newest replaces the one before it, and the assignment of
// another issue is that issue's alone. An issue with none reads none.
func TestAReviewAssignmentReplacesTheIssuesLastOne(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue, other := issueFixture("LEGION-301"), issueFixture("LEGION-302")
	first := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
	second := reviewAssignmentFixture(issue.Key, 43, strings.Repeat("b", 40))
	second.AssignedAt = first.AssignedAt.Add(time.Hour)
	others := reviewAssignmentFixture(other.Key, 44, strings.Repeat("c", 40))
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, writeIssue(ctx, tx, records, other))
		if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
			t.Fatalf("the assignment of %s before any = %+v, want none", issue.Key, got)
		}
		must(t, records.PutReviewAssignment(ctx, tx, first))
		must(t, records.PutReviewAssignment(ctx, tx, others))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, first) {
			t.Fatalf("the assignment of %s = %+v, want %+v", issue.Key, got, first)
		}
		must(t, records.PutReviewAssignment(ctx, tx, second))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, second) {
			t.Fatalf("the assignment of %s after a second = %+v, want the second alone, %+v", issue.Key, got, second)
		}
		if got := readReviewAssignment(t, records, tx, other.Key); got == nil || !reflect.DeepEqual(*got, others) {
			t.Fatalf("the assignment of %s = %+v, want its own, %+v", other.Key, got, others)
		}
	})
	if got := first.PullRequest(); !reflect.DeepEqual(got, PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 42, HeadSHA: first.Head}) {
		t.Fatalf("the pull request of the first assignment = %+v, want acme/widgets#42 of %s at its head", got, issue.Key)
	}
}

// An assignment is of the run it was written in: each clear of a generation that covers its issue
// deletes it, the clear of a next change among them, and leaves another issue's assignment as it
// stands.
func TestEachClearOfAGenerationDeletesTheReviewAssignment(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	for _, tc := range []struct {
		name  string
		clear func(tx pgx.Tx, issue Issue) error
	}{
		{name: "the clear of a next change", clear: func(tx pgx.Tx, issue Issue) error {
			return records.ClearChangeGeneration(ctx, tx, issue.Key, issue.Generation)
		}},
		{name: "the clear of the issue's generation", clear: func(tx pgx.Tx, issue Issue) error {
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			return err
		}},
		{name: "the clear of the tree's generation", clear: func(tx pgx.Tx, issue Issue) error {
			_, err := records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			issue, other := issueFixture("LEGION-301"), issueFixture("LEGION-302")
			assigned := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
			others := reviewAssignmentFixture(other.Key, 44, strings.Repeat("c", 40))
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issue))
				must(t, writeIssue(ctx, tx, records, other))
				must(t, records.PutReviewAssignment(ctx, tx, assigned))
				must(t, records.PutReviewAssignment(ctx, tx, others))
			})
			inTx(t, st, func(tx pgx.Tx) { must(t, tc.clear(tx, issue)) })
			inTx(t, st, func(tx pgx.Tx) {
				if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
					t.Fatalf("the assignment of %s after %s = %+v, want none", issue.Key, tc.name, got)
				}
				if got := readReviewAssignment(t, records, tx, other.Key); got == nil || !reflect.DeepEqual(*got, others) {
					t.Fatalf("the assignment of %s after %s of %s = %+v, want its own, %+v", other.Key, tc.name, issue.Key, got, others)
				}
			})
		})
	}
}

// An assignment is bound to the generation it was authorized at: a write for a generation the issue
// no longer stands at records nothing (ErrReviewAssignmentStale), and an assignment whose issue
// moved to another generation without a clear reads none. The control reads the assignment at the
// generation it names.
func TestAReviewAssignmentIsOfItsGeneration(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-301")
	assigned := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
	stale := reviewAssignmentFixture(issue.Key, 43, strings.Repeat("b", 40))
	stale.Generation = issue.Generation - 1
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		if err := records.PutReviewAssignment(ctx, tx, stale); !errors.Is(err, ErrReviewAssignmentStale) {
			t.Fatalf("an assignment at generation %d of %s, which stands at %d = %v, want ErrReviewAssignmentStale", stale.Generation, issue.Key, issue.Generation, err)
		}
		if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
			t.Fatalf("the stale assignment of %s was recorded: %+v", issue.Key, got)
		}
		must(t, records.PutReviewAssignment(ctx, tx, assigned))
		if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, assigned) {
			t.Fatalf("control: the assignment of %s at its generation = %+v, want %+v", issue.Key, got, assigned)
		}
		if _, err := tx.Exec(ctx, "update issues set generation = generation + 1 where key = $1", issue.Key); err != nil {
			t.Fatal(err)
		}
		if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
			t.Fatalf("the assignment of %s once it moved past generation %d = %+v, want none", issue.Key, assigned.Generation, got)
		}
	})
}

// An assignment is bound to the run of its issue's tree as well: a write for a run the tree's root
// no longer runs records nothing (ErrReviewAssignmentStale), and an assignment whose tree's root
// took a new run, as a re-admission gives it, reads none while the issue keeps its own generation.
// The control reads the assignment at the run it names.
func TestAReviewAssignmentIsOfItsTreesRun(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-301")
	assigned := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
	stale := reviewAssignmentFixture(issue.Key, 43, strings.Repeat("b", 40))
	stale.TreeGeneration = assigned.TreeGeneration - 1
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		if err := records.PutReviewAssignment(ctx, tx, stale); !errors.Is(err, ErrReviewAssignmentStale) {
			t.Fatalf("an assignment of tree run %d of %s, whose tree runs %d = %v, want ErrReviewAssignmentStale", stale.TreeGeneration, issue.Key, assigned.TreeGeneration, err)
		}
		if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
			t.Fatalf("the stale assignment of %s was recorded: %+v", issue.Key, got)
		}
		must(t, records.PutReviewAssignment(ctx, tx, assigned))
		if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, assigned) {
			t.Fatalf("control: the assignment of %s at its tree's run = %+v, want %+v", issue.Key, got, assigned)
		}
		if _, err := tx.Exec(ctx, "update issues set tree_generation = tree_generation + 1 where key = $1", issue.Tree); err != nil {
			t.Fatal(err)
		}
		if got := readReviewAssignment(t, records, tx, issue.Key); got != nil {
			t.Fatalf("the assignment of %s once its tree moved past run %d = %+v, want none", issue.Key, assigned.TreeGeneration, got)
		}
	})
}

// A repository's rename writes its new name over the repository of each assignment of the issue
// it renames (RenameIssueRepository), as over the issue's pull requests and links, and counts it
// among the rows that name the old name (RenameCandidates, RenameTableReviewAssignments). The
// control is another issue's assignment on the old name, which the rename of this one leaves.
func TestARenameWritesTheNewNameOverAReviewAssignment(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const from, to = "acme/widgets", "acme/gadgets"
	issue, other := issueFixture("LEGION-301"), issueFixture("LEGION-302")
	inTx(t, st, func(tx pgx.Tx) {
		for _, recorded := range []Issue{issue, other} {
			recorded.Repo, recorded.GitHubRepo = from, from
			must(t, writeIssue(ctx, tx, records, recorded))
		}
		must(t, records.PutReviewAssignment(ctx, tx, reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))))
		must(t, records.PutReviewAssignment(ctx, tx, reviewAssignmentFixture(other.Key, 44, strings.Repeat("c", 40))))
	})
	inTx(t, st, func(tx pgx.Tx) {
		candidates, err := RenameCandidates(ctx, tx, issue.Project, from, []string{issue.Key})
		must(t, err)
		if len(candidates) != 1 || candidates[0].Rows[RenameTableReviewAssignments] != 1 {
			t.Fatalf("the rename candidates of %s = %+v, want its assignment counted on %s", issue.Key, candidates, from)
		}
		written, err := RenameIssueRepository(ctx, tx, issue.Key, from, to)
		must(t, err)
		if written.Rows[RenameTableReviewAssignments] != 1 {
			t.Fatalf("the rename of %s wrote %v, want its assignment", issue.Key, written.Rows)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for key, want := range map[string]string{issue.Key: to, other.Key: from} {
			var repo string
			must(t, tx.QueryRow(ctx, "select repo from review_assignments where issue = $1", key).Scan(&repo))
			if repo != want {
				t.Fatalf("the assignment of %s is on %s after the rename of %s, want %s", key, repo, issue.Key, want)
			}
		}
	})
}

// An assignment of a pull request that a record names once it was written, another issue's own
// (pull_requests) or a link of another issue (pull_request_links), reads none: that pull request's
// review is its issue's. The control, a record of another number, leaves the assignment read.
func TestAReviewAssignmentOfAPullRequestARecordNamesReadsNone(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	for _, tc := range []struct {
		name   string
		number int
		link   bool
		names  bool
	}{
		{name: "control: another issue's pull request of another number", number: 99},
		{name: "another issue's own pull request", number: 42, names: true},
		{name: "a pull request another issue links", number: 42, link: true, names: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			issue, other := issueFixture("LEGION-301"), issueFixture("LEGION-302")
			assigned := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issue))
				must(t, writeIssue(ctx, tx, records, other))
				must(t, records.PutReviewAssignment(ctx, tx, assigned))
			})
			inTx(t, st, func(tx pgx.Tx) {
				if tc.link {
					must(t, records.ReplacePullRequestLinks(ctx, tx, other.Key, []PullRequestLink{{Repo: "ACME/widgets", Number: tc.number}}))
					return
				}
				must(t, records.PutPullRequest(ctx, tx, PullRequest{State: PullRequestOpen, Issue: other.Key, Repo: "ACME/widgets", Number: tc.number,
					Branch: "legion/" + other.Key, HeadSHA: strings.Repeat("c", 40), Failing: []string{}, Generation: int64(other.Generation)}))
			})
			inTx(t, st, func(tx pgx.Tx) {
				got := readReviewAssignment(t, records, tx, issue.Key)
				if tc.names && got != nil {
					t.Fatalf("the assignment of %s once %s records acme/widgets#42 = %+v, want none", issue.Key, other.Key, got)
				}
				if !tc.names && (got == nil || !reflect.DeepEqual(*got, assigned)) {
					t.Fatalf("control: the assignment of %s = %+v, want %+v", issue.Key, got, assigned)
				}
			})
		})
	}
}

// An assignment that names no issue, repository, pull request, full head, architect or moment is
// refused before anything is written, so the issue's assignment stands as it was.
func TestAnIncompleteReviewAssignmentIsRefused(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-301")
	standing := reviewAssignmentFixture(issue.Key, 42, strings.Repeat("a", 40))
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutReviewAssignment(ctx, tx, standing))
	})
	for _, tc := range []struct {
		name  string
		spoil func(*ReviewAssignment)
	}{
		{name: "no issue", spoil: func(a *ReviewAssignment) { a.Issue = "" }},
		{name: "no repository", spoil: func(a *ReviewAssignment) { a.Repo = " " }},
		{name: "no pull request", spoil: func(a *ReviewAssignment) { a.Number = 0 }},
		{name: "a short head", spoil: func(a *ReviewAssignment) { a.Head = strings.Repeat("b", 12) }},
		{name: "an upper-case head", spoil: func(a *ReviewAssignment) { a.Head = strings.Repeat("B", 40) }},
		{name: "no architect", spoil: func(a *ReviewAssignment) { a.AssignedBy = "" }},
		{name: "no moment", spoil: func(a *ReviewAssignment) { a.AssignedAt = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused := reviewAssignmentFixture(issue.Key, 43, strings.Repeat("b", 40))
			tc.spoil(&refused)
			inTx(t, st, func(tx pgx.Tx) {
				if err := records.PutReviewAssignment(ctx, tx, refused); err == nil {
					t.Fatalf("an assignment with %s = nil error, want a refusal", tc.name)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, standing) {
					t.Fatalf("the assignment of %s after one with %s = %+v, want the one standing, %+v", issue.Key, tc.name, got, standing)
				}
			})
		})
	}
}

// An assignment of a pull request in a SHA-256 repository names its head in 64 digits, and the
// store writes it and reads it back as it does a SHA-1 repository's 40. A head one digit short of
// that format or one past it is no full commit id, so the write refuses it before anything is
// written, and the assignment standing stays.
func TestAReviewAssignmentAtASHA256HeadIsStored(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-301")
	head := strings.Repeat("0123456789abcdef", 4)
	assigned := reviewAssignmentFixture(issue.Key, 42, head)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutReviewAssignment(ctx, tx, assigned))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, assigned) {
			t.Fatalf("the assignment of %s at a SHA-256 head = %+v, want %+v", issue.Key, got, assigned)
		}
	})
	for _, malformed := range []string{head[:63], head + "0"} {
		inTx(t, st, func(tx pgx.Tx) {
			if err := records.PutReviewAssignment(ctx, tx, reviewAssignmentFixture(issue.Key, 43, malformed)); err == nil {
				t.Fatalf("an assignment at a head of %d digits = nil error, want a refusal", len(malformed))
			}
		})
		inTx(t, st, func(tx pgx.Tx) {
			if got := readReviewAssignment(t, records, tx, issue.Key); got == nil || !reflect.DeepEqual(*got, assigned) {
				t.Fatalf("the assignment of %s after one at a head of %d digits = %+v, want the one standing, %+v", issue.Key, len(malformed), got, assigned)
			}
		})
	}
}
