package shimwire

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEveryReaderAnswersAWorkspaceReadAlike(t *testing.T) {
	const note = "A git lock file is stale: remove it."
	long := "jj failed: " + strings.Repeat("x", 3*MaxAnswerErrorBytes) + " " + note
	request := WorkspaceWork{ID: "read-1", Issue: "LEGION-208", TimeoutMs: 1000}
	failed, refused := AnswerWorkspaceWork(request, func() (string, bool, []string, error) { return "", false, nil, errors.New(long) })
	if refused != nil || failed.OK || failed.ID != "read-1" || failed.SideHeads {
		t.Fatalf("the answer to a failed read = %+v, %v; want a refusal without side-head affirmation", failed, refused)
	}
	if !strings.HasSuffix(failed.Error, note) || len(failed.Error) > MaxAnswerErrorBytes+200 {
		t.Fatalf("the refusal's reason (%d bytes) = %.120q…; want it cut near %d bytes, ending with the stale-lock note",
			len(failed.Error), failed.Error, MaxAnswerErrorBytes)
	}
	if err := failed.Validate(); err != nil {
		t.Fatalf("the refusal is no valid frame: %v", err)
	}

	if _, refused := AnswerWorkspaceWork(WorkspaceWork{Issue: "LEGION-208", TimeoutMs: 1000}, func() (string, bool, []string, error) {
		t.Fatal("the read ran for a request that names no id")
		return "", false, nil, nil
	}); refused == nil {
		t.Fatal("a request that names no id was answered, want it refused for the caller to log")
	}

	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	work := make([]string, MaxWorkspaceWorkCommits+3)
	for i := range work {
		work[i] = commit
	}
	read, _ := AnswerWorkspaceWork(request, func() (string, bool, []string, error) { return commit, true, work, nil })
	if !read.OK || !read.SideHeads || read.Count != len(work) || len(read.Commits) != MaxWorkspaceWorkCommits || !read.Changed || read.Head != commit {
		t.Fatalf("the answer to a read of %d commits = %+v, want all counted and %d listed with side-head affirmation", len(work), read, MaxWorkspaceWorkCommits)
	}
}

func TestAReadsScopeIsEveryHeadOnlyWhereItReadEveryHead(t *testing.T) {
	t.Parallel()
	for allHeads, want := range map[bool]string{true: ReadScopeAllHeads, false: ReadScopeOrdinary} {
		if got := ReadScope(allHeads); got != want {
			t.Errorf("ReadScope(%t) = %q, want %q", allHeads, got, want)
		}
	}
}

func TestACutReasonIsCutNoFurther(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"one byte past the bound", strings.Repeat("a", MaxAnswerErrorBytes+1)},
		{"a jj failure far past the bound", "Command failed (exit 1): jj log\n" + strings.Repeat("jj could not read the working copy. ", 300) + "\nRemove the lock."},
		{"three-byte characters", strings.Repeat("€", MaxAnswerErrorBytes)},
		{"four-byte characters", strings.Repeat("𝄞", MaxAnswerErrorBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			once := CutAnswerError(tc.reason)
			if len(once) > MaxAnswerErrorBytes || !utf8.ValidString(once) {
				t.Errorf("CutAnswerError of %d bytes is %d bytes (valid UTF-8 %t), want at most %d, the words naming the bytes cut among them, all valid UTF-8",
					len(tc.reason), len(once), utf8.ValidString(once), MaxAnswerErrorBytes)
			}
			if twice := CutAnswerError(once); twice != once {
				t.Errorf("CutAnswerError of its own %d bytes is %d bytes, want those same bytes", len(once), len(twice))
			}
		})
	}
}
