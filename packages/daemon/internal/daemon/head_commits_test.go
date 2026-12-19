package daemon

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// commitOf is a commit of GitHub's compare with sha, message and parents.
func commitOf(sha, message string, parents ...string) compareCommit {
	c := compareCommit{SHA: sha}
	c.Commit.Message = message
	for _, p := range parents {
		c.Parents = append(c.Parents, struct {
			SHA string `json:"sha"`
		}{SHA: p})
	}
	return c
}

// The commits a moved head brought come to new work or not as the owner's rule says (INFRA-3570 spec
// v117, R13; "of course merging main doesn't reset an approval", dispatch://INFRA-3570/comment/
// 723045b6-8dd8-44b4-9e6c-76f949754d02): a merge of main is no new work, extra edits included, and
// main's own commits it brought are none; a commit the base lacks that is no merge of main is, a
// rebase's and a merge of another branch's among them. Each session a commit the base lacks names
// is kept, once, for the engine's check of the reviewing agent.
func TestTheCommitsOfAMovedHeadAreNewWorkUnlessTheyMergeMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		since, lacking []compareCommit
		want           intake.HeadCommits
		catches        string
	}{
		{name: "a merge of main with extra edits",
			since:   []compareCommit{commitOf("m1", "main's commit", "m0"), commitOf("x", "Merge main\n\nOmp-Session: s-impl", "h2", "m1")},
			lacking: []compareCommit{commitOf("h1", "work", "m0"), commitOf("h2", "work", "h1"), commitOf("x", "Merge main", "h2", "m1")},
			want:    intake.HeadCommits{From: "h2", To: "x", Sessions: []string{"s-impl"}},
			catches: "a merge commit read as new work, or main's commit it brought read as new work"},
		{name: "a new commit",
			since:   []compareCommit{commitOf("c", "fix", "h2")},
			lacking: []compareCommit{commitOf("h2", "work", "m0"), commitOf("c", "fix", "h2")},
			want:    intake.HeadCommits{From: "h2", To: "c", NewWork: true},
			catches: "a plain commit read as no new work"},
		{name: "a rebase",
			since:   []compareCommit{commitOf("r1", "work", "m1"), commitOf("r2", "work", "r1")},
			lacking: []compareCommit{commitOf("r1", "work", "m1"), commitOf("r2", "work", "r1")},
			want:    intake.HeadCommits{From: "h2", To: "r2", NewWork: true},
			catches: "a rebase's rewritten commits read as no new work"},
		{name: "a merge of another branch",
			since:   []compareCommit{commitOf("f", "feature", "m0"), commitOf("x", "Merge feature", "h2", "f")},
			lacking: []compareCommit{commitOf("h2", "work", "m0"), commitOf("f", "feature", "m0"), commitOf("x", "Merge feature", "h2", "f")},
			want:    intake.HeadCommits{From: "h2", To: "x", NewWork: true},
			catches: "any merge commit read as a merge of main, whatever its other parent"},
		{name: "a reviewer's merge of main",
			since:   []compareCommit{commitOf("x", "Merge main\n\nOmp-Session: s-rev\nOmp-Session: s-rev2", "h2", "m1")},
			lacking: []compareCommit{commitOf("h2", "work", "m0"), commitOf("x", "Merge main", "h2", "m1")},
			want:    intake.HeadCommits{From: "h2", To: "x", Sessions: []string{"s-rev2"}},
			catches: "a session lost, so the engine cannot count the reviewing agent's commit as new work"},
		{name: "a head that brought nothing",
			want:    intake.HeadCommits{From: "h2", To: "h1"},
			catches: "a force-push back read as new work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := headCommitsOf(tc.want.From, tc.want.To, tc.since, tc.lacking); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("headCommitsOf = %+v, want %+v\nthis case catches: %s", got, tc.want, tc.catches)
			}
		})
	}
}
