package codegraphbases

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

const s7ProofWait = 10 * time.Second

var s7ProofSources = []string{"a.go", "b.go", "c.go", "indexed.go"}

type s7ProofLog struct {
	t     *testing.T
	calls string
	reads string
}

func s7ProofCLI(t *testing.T) (string, *s7ProofLog) {
	t.Helper()
	dir := t.TempDir()
	log := &s7ProofLog{t: t, calls: filepath.Join(dir, "calls"), reads: filepath.Join(dir, "reads")}
	t.Setenv("S7_CALLS", log.calls)
	t.Setenv("S7_READS", log.reads)
	t.Setenv("S7_PROOFS", filepath.Join(dir, "proofs"))
	cli := lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		case "$request" in
			*'"budgetMS":2000,'*) kind=proof ;;
			*) kind=check ;;
		esac
		printf '%s\n' "$kind" >> "$S7_CALLS"
		for file in "$LIFECYCLE_CHECKOUT"/*.go; do
			IFS= read -r content < "$file"
			proof="${file##*/} $content"
			proven=
			if [ -f "$S7_PROOFS" ]; then
				while IFS= read -r line; do
					if [ "$line" = "$proof" ]; then
						proven=1
					fi
				done < "$S7_PROOFS"
			fi
			if [ -z "$proven" ]; then
				printf '%s %s\n' "$kind" "${file##*/}" >> "$S7_READS"
				printf '%s\n' "$proof" >> "$S7_PROOFS"
			fi
		done
		printf '%s-done\n' "$kind" >> "$S7_CALLS"
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf 'status\n' >> "$S7_CALLS"
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
	return cli, log
}

func (l *s7ProofLog) lines(path string) []string {
	l.t.Helper()
	body, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		l.t.Fatal(err)
	}
	return strings.FieldsFunc(string(body), func(r rune) bool { return r == '\n' })
}

func (l *s7ProofLog) count(kind string) int {
	l.t.Helper()
	return len(slices.DeleteFunc(l.lines(l.calls), func(line string) bool { return line != kind }))
}

func (l *s7ProofLog) read(kind string) []string {
	l.t.Helper()
	var files []string
	for _, line := range l.lines(l.reads) {
		if file, ok := strings.CutPrefix(line, kind+" "); ok {
			files = append(files, file)
		}
	}
	slices.Sort(files)
	return files
}

type s7ProofWaits struct {
	t      *testing.T
	missed bool
}

func (w *s7ProofWaits) until(what string, holds func() (string, bool)) {
	w.t.Helper()
	end := time.Now().Add(s7ProofWait)
	for {
		got, ok := holds()
		if ok {
			return
		}
		if w.missed || time.Now().After(end) {
			w.missed = true
			w.t.Errorf("no %s within %s: %s", what, s7ProofWait, got)
			return
		}
		testwait.Pause(10 * time.Millisecond)
	}
}

func writeS7ProofSource(t *testing.T, checkout, name string, version int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(checkout, name), fmt.Appendf(nil, "%s version %d\n", name, version), 0644); err != nil {
		t.Fatal(err)
	}
}

func syncS7ProofOverlay(t *testing.T, index string, revision int) {
	t.Helper()
	overlay := filepath.Join(index, "overlay-"+strings.Repeat("e", 64)+".db")
	if err := os.WriteFile(overlay+".tmp", fmt.Appendf(nil, "revision %d\n", revision), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(overlay+".tmp", overlay); err != nil {
		t.Fatal(err)
	}
}

func s7ProofFixture(t *testing.T) (Consumer, string, string, string, *s7ProofLog, *clocktest.Fake, *os.File) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	for _, name := range s7ProofSources[:3] {
		writeS7ProofSource(t, checkout, name, 1)
	}
	cli, log := s7ProofCLI(t)
	c.CodeGraph = cli
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	return c, checkout, index, retirePendingFile(c, checkout), log, fake, reader
}

func TestRetirementOwnerKeepsProofsOfAnIndexHeldAtEnqueue(t *testing.T) {
	c, checkout, index, pending, log, fake, reader := s7ProofFixture(t)
	waits := &s7ProofWaits{t: t}
	var logs retirementSyncLog
	stop := startRetirementOwner(t, c, &logs)
	awaitRetirementLog(t, "the owner finds the reader", &logs, errLegacyBusy.Error())
	awaitRetirementAttemptEnd(t, pending)
	waits.until("warm-up proof pass of the index held at enqueue while the reader holds it", func() (string, bool) {
		got := log.read("proof")
		return fmt.Sprint(got), log.count("proof-done") == 1 && slices.Equal(got, s7ProofSources)
	})
	writeS7ProofSource(t, checkout, "a.go", 2)
	syncS7ProofOverlay(t, index, 1)
	waits.until("proof pass that reads the file the overlay sync changed", func() (string, bool) {
		got := log.read("proof")
		return fmt.Sprint(got), log.count("proof-done") == 2 && slices.Equal(got, []string{"a.go", "a.go", "b.go", "c.go", "indexed.go"})
	})
	writeS7ProofSource(t, checkout, "b.go", 2)
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	stepRetirementOwner(t, fake, retirementPoll, pending)
	awaitRetirementState(t, "the check at close", func() (string, bool) {
		return logs.String(), log.count("check-done") != 0
	})
	stop()
	if got := log.read("check"); !slices.Equal(got, []string{"b.go"}) {
		t.Errorf("the check at close read %v, want only [b.go], the one file that changed after the last proof pass", got)
	}
	assertLegacyIndex(t, index, true)
}

func TestRetirementOwnerKeepsProofsOnlyWhenTheOverlayChanges(t *testing.T) {
	const polls = 240
	c, checkout, index, pending, log, fake, reader := s7ProofFixture(t)
	defer reader.Close()
	waits := &s7ProofWaits{t: t}
	var logs retirementSyncLog
	stop := startRetirementOwner(t, c, &logs)
	awaitRetirementLog(t, "the owner finds the reader", &logs, errLegacyBusy.Error())
	awaitRetirementAttemptEnd(t, pending)
	waits.until("warm-up proof pass while the reader holds the index", func() (string, bool) {
		return fmt.Sprint(log.read("proof")), log.count("proof-done") == 1
	})
	revision, status := retirementRevision(t, pending), log.count("status")
	for range polls {
		stepRetirementOwner(t, fake, retirementPoll, pending)
	}
	if got := log.count("proof"); got != 1 {
		t.Errorf("the owner made %d proof passes by the end of %d polls with no file change while the reader held the index, want 1, the warm-up", got, polls)
	}
	if got := log.read("proof"); !slices.Equal(got, s7ProofSources) {
		t.Errorf("proof keeping read %v by the end of %d polls with no file change, want each file once, %v", got, polls, s7ProofSources)
	}
	writeS7ProofSource(t, checkout, "c.go", 2)
	syncS7ProofOverlay(t, index, 1)
	waits.until("proof pass for the overlay sync", func() (string, bool) {
		return fmt.Sprint(log.read("proof")), log.count("proof-done") == 2
	})
	for range polls / 6 {
		stepRetirementOwner(t, fake, retirementPoll, pending)
	}
	stop()
	if got := log.count("proof"); got != 2 {
		t.Errorf("the owner made %d proof passes for the warm-up and one overlay sync, want 2", got)
	}
	if got, want := log.read("proof"), []string{"a.go", "b.go", "c.go", "c.go", "indexed.go"}; !slices.Equal(got, want) {
		t.Errorf("proof keeping read %v for the warm-up and one changed file, want %v", got, want)
	}
	if got := log.count("check"); got != 0 {
		t.Errorf("the owner ran %d content checks while the reader held the index, want 0", got)
	}
	if got := log.count("status") - status; got != 0 {
		t.Errorf("the owner ran status %d times while the reader held the index, want 0", got)
	}
	if got := retirementRevision(t, pending); got != revision {
		t.Errorf("proof keeping moved the queue revision from %d to %d while the reader held the index", revision, got)
	}
	assertLegacyIndex(t, index, true)
}

func TestRetirementOwnersOfOneStoreMakeOneProofPassPerChange(t *testing.T) {
	const views, changes = 2, 3
	c, checkout, index, pending, log, fake, reader := s7ProofFixture(t)
	defer reader.Close()
	waits := &s7ProofWaits{t: t}
	var logs retirementSyncLog
	stops := make([]func(), views)
	for i := range views {
		stops[i] = startRetirementViewOwner(t, c, &logs, fmt.Sprintf("view-%d", i))
	}
	awaitRetirementLog(t, "an owner finds the reader", &logs, errLegacyBusy.Error())
	awaitRetirementAttemptEnd(t, pending)
	waits.until("warm-up proof pass", func() (string, bool) {
		return fmt.Sprint(log.read("proof")), log.count("proof-done") >= 1
	})
	for change := 1; change <= changes; change++ {
		writeS7ProofSource(t, checkout, "a.go", change+1)
		syncS7ProofOverlay(t, index, change)
		waits.until(fmt.Sprintf("proof pass for overlay sync %d", change), func() (string, bool) {
			return fmt.Sprint(log.read("proof")), log.count("proof-done") >= 1+change
		})
		for range 4 {
			stepRetirementOwners(t, fake, views, pending)
		}
	}
	for _, stop := range stops {
		stop()
	}
	if got := log.count("proof"); got != 1+changes {
		t.Errorf("%d owners of one store made %d proof passes for the warm-up and %d overlay syncs, want %d, one for each", views, got, changes, 1+changes)
	}
	reads := log.read("proof")
	if got := len(slices.DeleteFunc(slices.Clone(reads), func(file string) bool { return file != "a.go" })); got != 1+changes {
		t.Errorf("%d owners of one store read a.go %d times for its first proof and %d changes, want %d: %v", views, got, changes, 1+changes, reads)
	}
	assertLegacyIndex(t, index, true)
}
