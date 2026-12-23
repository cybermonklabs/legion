package main

import (
	"strconv"
	"strings"
	"testing"
)

const rolePushHistory = 3001

func (f *rolePushFixture) fastImport(ref string, n int, author rolePushIdentity, message string) string {
	f.t.Helper()
	title, rest, _ := strings.Cut(message, "\n")
	var stream strings.Builder
	for i := 1; i <= n; i++ {
		text := title + " " + strconv.Itoa(i) + "\n" + rest
		stamp := strconv.Itoa(1_700_000_000+i) + " +0000\n"
		stream.WriteString("commit " + ref + "\nmark :" + strconv.Itoa(i) + "\n")
		if author != rolePushNobody {
			stream.WriteString("author " + author.name + " <" + author.email + "> " + stamp)
		}
		stream.WriteString("committer Legion test <legion-test@example.invalid> " + stamp)
		stream.WriteString("data " + strconv.Itoa(len(text)) + "\n" + text)
		if i == 1 {
			stream.WriteString("from " + f.seed + "\n")
		}
		stream.WriteString("\n")
	}
	if code, _, stderr := trailerRun(f.t, f.repo, f.env(f.setupPath, rolePushImplementer), stream.String(), f.git, "fast-import", "--quiet"); code != 0 {
		f.t.Fatalf("git fast-import exited %d:\n%s", code, stderr)
	}
	return strings.TrimSpace(f.runner(f.setupPath, rolePushImplementer).Out(f.repo, f.git, "rev-parse", ref))
}

func (f *rolePushFixture) history(n int) {
	f.t.Helper()
	last := f.fastImport("refs/heads/main", n, rolePushNobody, "history\n")
	f.runner(f.setupPath, rolePushImplementer).Run(f.repo, f.git, "push", "--quiet", "origin", "main")
	f.jj(rolePushImplementer, "git", "fetch")
	if main := f.read("main").commit; main != last {
		f.t.Fatalf("main is %s after the import of the history, want %s, its last commit", main, last)
	}
	f.seed = last
}

func (f *rolePushFixture) mutableHistory(n int) {
	f.t.Helper()
	last := f.fastImport("refs/heads/legion/K-1", n, rolePushReviewer, rolePushMessage("work", "implementer"))
	f.jj(rolePushImplementer, "git", "import")
	if tip := f.read("legion/K-1").commit; tip != last {
		f.t.Fatalf("legion/K-1 is %s after the import of the history, want %s, its last commit", tip, last)
	}
}

func (f *rolePushFixture) checkHistory(commits int, author rolePushIdentity, stderr string) {
	f.t.Helper()
	got, ok := f.remoteCommits(f.bare, "refs/heads/legion/K-1")
	if !ok || len(got) != commits {
		f.t.Errorf("origin holds %d commits of legion/K-1 above the seed (%v), want %d; the push printed:\n%s", len(got), ok, commits, stderr)
		return
	}
	for i, c := range got {
		if c.name != author.name || c.email != author.email {
			f.t.Errorf("origin's legion/K-1 commit %d, %s, has author %s <%s>, want %s <%s>", i, c.id, c.name, c.email, author.name, author.email)
		}
	}
}

func rolePushCountRewrites(stderr string) (rewrites int, printed string) {
	var rest []string
	for line := range strings.SplitSeq(stderr, "\n") {
		if rolePushRewriteLine.MatchString(line) {
			rewrites++
		} else {
			rest = append(rest, line)
		}
	}
	return rewrites, strings.Join(rest, "\n")
}

// A push of a history longer than one revset can name rewrites every commit
// with the implementer's author, prints one rewrite per commit, and leaves no
// divergent change. Lower the word bound so a short history still takes more
// than one read. Jujutsu alone sends a twin history with the reviewer's author.
func TestAPushOfALongHistorySetsEveryAuthor(t *testing.T) {
	t.Parallel()
	const commits, wordBound = 9, 200
	twin := newRolePushFixture(t, rolePushPod, "")
	twin.mutableHistory(commits)
	if code, _, stderr := twin.alone(rolePushImplementer, rolePushBookmark...); code != 0 {
		t.Fatalf("jj alone exited %d:\n%s", code, stderr)
	}
	twin.checkHistory(commits, rolePushReviewer, "")
	rolePushStepLogic(t, func(t *testing.T, form rolePushForm) {
		f := newRolePushFixture(t, form, rolePushRecords)
		f.bound = wordBound
		f.mutableHistory(commits)
		divergent := f.divergence()
		code, _, stderr := f.push(rolePushImplementer, rolePushBookmark...)
		rewrites, printed := rolePushCountRewrites(stderr)
		f.check(rolePushWant{others: true}, rolePushBookmark, code, printed, divergent, 0)
		f.checkHistory(commits, rolePushImplementer, printed)
		if rewrites != commits {
			t.Errorf("the push printed %d rewrites, want %d; it printed beside them:\n%s", rewrites, commits, printed)
		}
		batches := 0
		for _, call := range f.calls() {
			if !call.has("log") {
				continue
			}
			for _, word := range call.args {
				if !strings.Contains(word, " | ") || !(strings.Contains(word, "commit_id(") || strings.Contains(word, "change_id(")) {
					continue
				}
				batches++
				if len(word) >= wordBound {
					t.Errorf("a Jujutsu read used a %d-byte revision word, want under %d: %q", len(word), wordBound, word)
				}
			}
		}
		if batches < 2 {
			t.Errorf("the recording Jujutsu saw %d batched revision reads, want at least two", batches)
		}
	})
}
