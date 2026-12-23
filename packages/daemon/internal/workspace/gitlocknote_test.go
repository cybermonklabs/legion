package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a role reads when a git lock fails its command (StaleGitLockNote, jjgit.go). The note is
// one text in two implementations — this package's staleGitLockNoteText, which is the data file
// stale-git-lock-note.txt, and the Legion tools' own, which
// packages/pi-shared/src/git-lock.test.ts holds to that same file by reading it — and the
// rows here are what that text must say. The numbers in it belong to internal/launcher, whose
// TestStaleGitLockNoteCarriesTheLaunchersSweepNumbers renders this note for a planted lock and
// asserts gitLockGuard and gitLockInterval in it: this package cannot read them, since the
// launcher imports it.
//
// The launcher sweeps unused stale locks, so the note tells the role to wait and run its command
// again. Replacing the pod loses its disk; the note instead tells the role to ask the architect
// when a lock outlives the sweep.

// noteAge is how long ago each planted lock here was last written, and ageWords is how the note
// prints it: a Go duration rounded to the second.
const (
	noteAge  = 31*time.Minute + 4*time.Second
	ageWords = "31m4s"
)

// plantedLock is an empty git lock file at name under dir, last written noteAge before now, which
// is what makes it a lock StaleGitLockNote reports: a lock the note names must still be on disk.
func plantedLock(t *testing.T, dir, name string, now time.Time) string {
	t.Helper()
	lock := filepath.Join(dir, name)
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	written := now.Add(-noteAge)
	if err := os.Chtimes(lock, written, written); err != nil {
		t.Fatal(err)
	}
	return lock
}

// gitLockFailure is how git's own lockfile API names a lock it could not take, and jjLockFailure
// how jj's git backend does: the two the note is read out of (gitLockReports).
func gitLockFailure(lock string) string {
	return fmt.Sprintf("error: cannot lock ref 'refs/heads/main': Unable to create '%s': File exists.", lock)
}

func jjLockFailure(lock string) string {
	return fmt.Sprintf("2: The lock for resource '%s' could not be obtained after 1.00s after 16 attempt(s). The lockfile at '%s' might need manual deletion.",
		strings.TrimSuffix(lock, ".lock"), lock)
}

// noteForOneLock is the note for a single planted lock, with that lock's path: what most rows
// here read.
func noteForOneLock(t *testing.T, now time.Time) (string, string) {
	t.Helper()
	lock := plantedLock(t, t.TempDir(), "index.lock", now)
	return StaleGitLockNote(gitLockFailure(lock), now), lock
}

// wantNoteNaming fails t unless note is the note for each of locks, in order,
// with each lock's path and age (noteAge).
func wantNoteNaming(t *testing.T, note string, locks ...string) {
	t.Helper()
	notes := make([]string, len(locks))
	for i, lock := range locks {
		notes[i] = fmt.Sprintf(staleGitLockNoteText, lock, ageWords)
	}
	if want := strings.Join(notes, "\n"); note != want {
		t.Errorf("the note is %q, want %q", note, want)
	}
}

func TestStaleGitLockNoteNamesTheLockAndTellsTheRoleToRunTheCommandAgain(t *testing.T) {
	t.Parallel()
	now := time.Now()
	note, lock := noteForOneLock(t, now)
	opening := "git lock " + lock + " was last written " + ageWords + " ago and blocks this command."
	if !strings.HasPrefix(note, opening) {
		t.Errorf("the note is %q, want it to open %q", note, opening)
	}
	if want := "Run the command again in about 16 minutes."; !strings.Contains(note, want) {
		t.Errorf("the note is %q, want it to say %q", note, want)
	}

	t.Run("one line for each lock the output names, each named once", func(t *testing.T) {
		dir := t.TempDir()
		index := plantedLock(t, dir, "index.lock", now)
		ref := plantedLock(t, dir, "main.lock", now)
		// jj's backend and the git it ran both report the index lock: one line all the same.
		output := strings.Join([]string{jjLockFailure(index), gitLockFailure(index), gitLockFailure(ref)}, "\n")
		wantNoteNaming(t, StaleGitLockNote(output, now), index, ref)
	})

	t.Run("names the path from a double-quoted jj report", func(t *testing.T) {
		lock := plantedLock(t, t.TempDir(), "index \"quoted\"\\path\nnext.lock", now)
		output := fmt.Sprintf(`The lockfile at "%s" might need manual deletion.`, lock)
		wantNoteNaming(t, StaleGitLockNote(output, now), lock)
	})

	t.Run("nothing for output that names no lock, or names one already gone", func(t *testing.T) {
		gone := filepath.Join(t.TempDir(), "index.lock")
		if note := StaleGitLockNote(`Error: There is no jj repo in "."`, now); note != "" {
			t.Errorf("the note for output naming no lock is %q, want none", note)
		}
		if note := StaleGitLockNote(gitLockFailure(gone), now); note != "" {
			t.Errorf("the note for a lock already gone is %q, want none", note)
		}
	})
}

// git and jj print paths without escaping quotes or line breaks. Each report ends at its first
// fixed closing text, so two locks on one line remain separate. The suffix after the next opening
// handles a cut-off opening. Trying the whole capture first preserves a path that holds the opening.
func TestStaleGitLockNoteNamesALockWhosePathHoldsASingleQuote(t *testing.T) {
	t.Parallel()
	now := time.Now()
	dir := filepath.Join(t.TempDir(), "tmp-sq'x", "it's here")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	index := plantedLock(t, dir, "index.lock", now)
	ref := plantedLock(t, dir, "main.lock", now)
	for _, tc := range []struct {
		name   string
		output string
		locks  []string
	}{
		{"git's report", gitLockFailure(index), []string{index}},
		{"jj's report", jjLockFailure(index), []string{index}},
		{"both reports of one lock, two lines", jjLockFailure(index) + "\n" + gitLockFailure(index), []string{index}},
		{"two locks git names on one line", gitLockFailure(index) + " " + gitLockFailure(ref), []string{index, ref}},
		{"two locks jj names on one line", jjLockFailure(index) + " " + jjLockFailure(ref), []string{index, ref}},
		{"a cut-off git opening before git's report", "fatal: Unable to create '/cut off\n" + gitLockFailure(index), []string{index}},
		{"a cut-off jj opening before jj's report", "Error: The lockfile at '/cut off\n" + jjLockFailure(index), []string{index}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantNoteNaming(t, StaleGitLockNote(tc.output, now), tc.locks...)
		})
	}
}

func TestStaleGitLockNoteNamesALockWhosePathHoldsALineBreak(t *testing.T) {
	t.Parallel()
	now := time.Now()
	dir := filepath.Join(t.TempDir(), "tmp-line\nbreak")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := plantedLock(t, dir, "index.lock", now)
	for _, tc := range []struct {
		name   string
		report func(string) string
	}{
		{"git's report", gitLockFailure},
		{"jj's report", jjLockFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The newline belongs to the path, so compare the note without splitting it into lines.
			wantNoteNaming(t, StaleGitLockNote(tc.report(lock), now), lock)
		})
	}
}

func TestStaleGitLockNoteNamesTheLockAfterAReportOfAnotherErrno(t *testing.T) {
	t.Parallel()
	now := time.Now()
	dir := t.TempDir()
	denied := filepath.Join(dir, "denied.lock")
	lock := plantedLock(t, dir, "index.lock", now)
	output := fmt.Sprintf("fatal: Unable to create '%s': Permission denied\n%s", denied, gitLockFailure(lock))
	wantNoteNaming(t, StaleGitLockNote(output, now), lock)
}

func TestStaleGitLockNoteNamesALockWhosePathHoldsTheReportsOpening(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, tc := range []struct {
		name         string
		opening      string
		report       func(string) string
		suffixLocked bool
	}{
		{"git's report", "Unable to create '", gitLockFailure, false},
		{"jj's report", "The lockfile at '", jjLockFailure, false},
		{"git's report, with a lock at the suffix too", "Unable to create '", gitLockFailure, true},
		{"jj's report, with a lock at the suffix too", "The lockfile at '", jjLockFailure, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			suffix := filepath.Join(dir, "index.lock")
			lockDir := filepath.Join(dir, "checkout "+tc.opening+dir)
			if err := os.MkdirAll(lockDir, 0o755); err != nil {
				t.Fatal(err)
			}
			lock := plantedLock(t, lockDir, "index.lock", now)
			if tc.suffixLocked {
				plantedLock(t, dir, "index.lock", now)
			} else if _, err := os.Lstat(suffix); !os.IsNotExist(err) {
				t.Fatalf("the nested-opening suffix %q must not exist, got %v", suffix, err)
			}
			wantNoteNaming(t, StaleGitLockNote(tc.report(lock), now), lock)
		})
	}
}

func TestStaleGitLockNoteNamesHowLongTheSweepTakes(t *testing.T) {
	t.Parallel()
	note, _ := noteForOneLock(t, time.Now())
	for _, want := range []string{
		"The launcher of the issue's pod removes a git lock that no process of the pod holds open and that is more than 15 minutes old, and it looks again every minute.",
		"Run the command again in about 16 minutes.",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the note is %q, want it to say %q", note, want)
		}
	}
}

func TestStaleGitLockNoteEndsWithTellingTheArchitect(t *testing.T) {
	t.Parallel()
	now := time.Now()
	// The last sentence is what keeps the note true in a pod whose image predates the launcher's
	// sweep, where nothing removes the lock and the wait the note names passes with it still
	// there: the role has one thing left to do, and it is not to remove the file.
	last := "If the lock is still there after that time, tell the issue's architect."
	note, _ := noteForOneLock(t, now)
	if !strings.HasSuffix(note, last) {
		t.Errorf("the note is %q, want it to end %q", note, last)
	}

	t.Run("every line of a note naming more than one lock", func(t *testing.T) {
		dir := t.TempDir()
		output := gitLockFailure(plantedLock(t, dir, "index.lock", now)) + "\n" +
			gitLockFailure(plantedLock(t, dir, "main.lock", now))
		for i, line := range strings.Split(StaleGitLockNote(output, now), "\n") {
			if !strings.HasSuffix(line, last) {
				t.Errorf("line %d is %q, want it to end %q", i, line, last)
			}
		}
	})
}

func TestStaleGitLockNoteOffersNoPodReplacement(t *testing.T) {
	t.Parallel()
	note, _ := noteForOneLock(t, time.Now())
	// Replacing the issue's pod takes the pod's disk with it, and every role in it. The note must
	// direct the role to run its command again after the sweep, not replace the pod or keep the lock.
	for _, forbidden := range []string{
		"replacing the issue's pod",
		"replace the pod",
		"replace the issue's pod",
		"until the pod is replaced",
		"a new pod",
		"do not remove it",
		"leave it where it is",
	} {
		if strings.Contains(strings.ToLower(note), forbidden) {
			t.Errorf("the note is %q, want nothing of %q in it", note, forbidden)
		}
	}
}

func TestStaleGitLockNoteKeepsItsTmuxSentence(t *testing.T) {
	t.Parallel()
	note, _ := noteForOneLock(t, time.Now())
	// Under tmux there is no pod or launcher, so the note must explain when manual removal is safe.
	tmux := "Under the tmux runtime nothing removes it: remove it by hand only once no git or jj process on the host is using the repository."
	if !strings.Contains(note, tmux) {
		t.Errorf("the note is %q, want it to keep %q", note, tmux)
	}
}
