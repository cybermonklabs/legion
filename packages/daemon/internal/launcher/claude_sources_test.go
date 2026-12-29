package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestClaudeKeeperTakeoverSavesSourcesBeforeUnsavedTranscriptLines(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_sources")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	for _, tc := range []struct {
		name, local string
		complete    bool
	}{
		{"an extended list", first + second, true},
		{"a list shortened beside unsaved bytes", first[:len(first)-1], false},
		{"a missing list beside unsaved bytes", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.transcript, "{\"n\":2}\n")
			if tc.local == "" {
				if err := os.Remove(c.sources); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, c.sources, tc.local, time.Now())
			}
			old := c.k
			c = c.next(t, dsnFile, 2)
			c.wantConversation("immediately after acquisition, before a periodic save", `{"n":1}`, `{"n":2}`)
			list, ok, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || !ok {
				t.Fatalf("read the acquired source list: %t, %v", ok, err)
			}
			if tc.complete {
				if semanticTranscript(string(list)) != semanticTranscript(first+second) {
					t.Fatalf("the acquired transcript lacks its source evidence: %q", list)
				}
			} else if !strings.Contains(string(list), `"complete":false`) {
				t.Fatalf("the acquired transcript has a list that still claims completeness: %q", list)
			}
			old.save(context.Background())
			if reply := old.answer(context.Background(), keeperRequest{RequestID: "old", SessionID: old.session, Operation: keeperCapability}); reply.Kind != keeperStaleOwner {
				t.Fatalf("the displaced keeper can still confirm its ownership: %+v", reply)
			}
			if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
				t.Fatal(err)
			}
			c = c.next(t, dsnFile, 3)
			c.wantBoth(t, "on a new disk after the next takeover", `{"n":1}`, `{"n":2}`)
			if !tc.complete && !strings.Contains(local(t, c.sources), `"complete":false`) {
				t.Fatalf("the incomplete witness did not survive a second takeover: %q", local(t, c.sources))
			}
		})
	}
}

func TestClaudeKeeperOwnedSourceListSurvivesTwoTakeovers(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_source_takeovers")
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named source %t", named), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			first := "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			if named {
				first = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"source\"]}\n"
			}
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			for generation := uint64(2); generation <= 3; generation++ {
				if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
					t.Fatal(err)
				}
				c = c.next(t, dsnFile, generation)
				next := fmt.Sprintf("{\"session\":\"resume-%d\",\"complete\":true,\"sources\":[]}\n", generation)
				appendTo(t, c.sources, next)
				first += next
				c.save()
				saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
				if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first) {
					t.Fatalf("generation %d changed the list through fencing and append: %q, %v; want %q", generation, saved, err, first)
				}
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveWaitsForSourceEvidence(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_sources_before_rows")
	for _, fault := range []rowFault{connectionLost, answerLost} {
		t.Run(fmt.Sprint(fault), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.sources, second)
			appendTo(t, c.transcript, "{\"n\":2}\n")
			c.fault = fault
			c.save()
			c.wantConversation("while the source save has no confirmed answer", `{"n":1}`)
			if reply := c.k.answer(context.Background(), c.rowRequest(t, 8, 16)); reply.Kind != keeperUnavailable {
				t.Fatalf("the unsaved transcript suffix got a receipt: %+v", reply)
			}
			c.save()
			c.wantConversation("after the source save is confirmed", `{"n":1}`, `{"n":2}`)
			saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first+second) {
				t.Fatalf("the saved transcript suffix lacks its sources: %q, %v", saved, err)
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveMarksLostSourcesBeforeAdvancing(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_owned_source_loss")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	for _, bad := range []struct{ name, list string }{
		{"empty", ""},
		{"shortened and continued on another line", first + "{\"session\":\"other\",\"complete\":true,\"sources\":[]}\n"},
		{"cut inside a line", first + second[:len(second)-2]},
		{"a different list", second},
		{"a malformed entry", first + second + "bad\n"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.sources, first+second, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			write(t, c.sources, bad.list, time.Now())
			appendTo(t, c.transcript, "{\"n\":2}\n")
			c.fault = answerLost
			c.save()
			c.wantConversation("before an incomplete witness is confirmed", `{"n":1}`)
			c.save()
			c.wantConversation("after the incomplete witness is confirmed", `{"n":1}`, `{"n":2}`)
			saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || !strings.Contains(string(saved), `"complete":false`) {
				t.Fatalf("the advanced transcript has no durable incomplete witness: %q, %v", saved, err)
			}
			write(t, c.sources, first+second, time.Now())
			c.save()
			c = c.next(t, dsnFile, 2)
			if !strings.Contains(local(t, c.sources), `"complete":false`) {
				t.Fatalf("a complete local list erased the loss through takeover: %q", local(t, c.sources))
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveKeepsAWholeLinePrefixUntilItDiverges(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_owned_source_prefix")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first+second, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	write(t, c.sources, first, time.Now())
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first+second) {
		t.Fatalf("a whole-line prefix discarded known source evidence: %q, %v", saved, err)
	}
	appendTo(t, c.sources, "{\"session\":\"other\",\"complete\":true,\"sources\":[]}\n")
	c.save()
	saved, _, err = ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !strings.Contains(string(saved), `"complete":false`) {
		t.Fatalf("continuing the shortened list erased a known source without marking loss: %q, %v", saved, err)
	}
}

func TestClaudeKeeperAcquisitionWaitsForSourcesWithoutSavingTranscriptBytes(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_acquire_source_order")
	ctx := context.Background()
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	appendTo(t, c.sources, second)
	appendTo(t, c.transcript, "{\"n\":2}\n")
	locker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(ctx) })
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT FROM public.omp_session_files WHERE path = $1 FOR UPDATE", c.sources); err != nil {
		t.Fatal(err)
	}
	k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
	t.Cleanup(k.close)
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan error, 1)
	go func() { opened <- k.open(starting, nil) }()
	testwait.Eventually(t, "the acquisition to wait for its source row", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_locks WHERE NOT granted AND "+
			"pg_catalog.pg_backend_pid() = ANY (pg_catalog.pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	c.wantConversation("while the acquisition cannot save its source evidence", `{"n":1}`)
	cancel()
	if err := testwait.Receive(t, "the cancelled acquisition", opened); err == nil {
		t.Fatal("the acquisition succeeded without saving its source evidence")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	c.wantConversation("after the acquisition was cancelled", `{"n":1}`)
	c = c.next(t, dsnFile, 2)
	c.wantConversation("after the acquisition can save both files", `{"n":1}`, `{"n":2}`)
}

func TestClaudeKeeperPendingSourcesAcceptTheFirstWholeList(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_pending_sources")
	c := newKeeperRig(t, dsnFile)
	const list = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	write(t, c.sources, list[:len(list)-2], time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !blank(saved) {
		t.Fatalf("the pending list became evidence before its first whole line: %q, %v", saved, err)
	}
	write(t, c.sources, list, time.Now())
	c.save()
	saved, _, err = ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || semanticTranscript(string(saved)) != semanticTranscript(list) {
		t.Fatalf("the completed first list did not replace its reservation: %q, %v", saved, err)
	}
}

func TestAClaudeSessionKeepsItsListOfSources(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	first, second := `{"session":"a","complete":true,"sources":[]}`+"\n", `{"session":"b","complete":false,"sources":[]}`+"\n"
	generation := uint64(0)
	resumed := func(want string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(c.configDir, "projects")); err != nil {
			t.Fatal(err)
		}
		generation++
		told := filepath.Join(t.TempDir(), "seen")
		c.launch(generation, seeing(c.sources, told), true)
		if got := seen(t, told); semanticTranscript(got) != semanticTranscript(want) {
			t.Errorf("generation %d finds the list %q at its start, want %q", generation, got, want)
		}
	}
	c.seed(c.transcript, "{\"n\":1}\n", time.Now())
	mark := string(ompsessions.KeeperIncompleteSources(claudeSession))
	resumed(mark)
	write(t, c.sources, first, time.Now())
	c.stopSaving(generation)
	resumed(mark + first)
	appendTo(t, c.sources, second)
	c.stopSaving(generation)
	resumed(mark + first + second)
	c.stopSaving(generation)
}

func TestClaudeKeeperSettlesALostWholeListBeforeSavingBesideACut(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_lost_source_answer")
	for _, initial := range []bool{true, false} {
		t.Run(fmt.Sprintf("first list %t", initial), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			first := "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			second := "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			if !initial {
				c.save()
				appendTo(t, c.sources, second)
				appendTo(t, c.transcript, "{\"n\":2}\n")
			}
			c.fault = answerLost
			c.save()
			write(t, c.sources, "", time.Now())
			c.save()
			saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || !bytes.Contains(saved, []byte(first)) || !bytes.Contains(saved, []byte(`"complete":false`)) {
				t.Fatalf("the cut after an unanswered list save lost evidence: %q, %v", saved, err)
			}
			if initial {
				c.wantConversation("after settling the unanswered first list", `{"n":1}`)
			} else {
				c.wantConversation("after settling the unanswered appended list", `{"n":1}`, `{"n":2}`)
			}
		})
	}
}

func TestClaudeKeeperDefersATranscriptReplacedWhileItsListIsSaved(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_transcript_identity")
	for _, appendOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("append only %t", appendOnly), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[]}\n"
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.sources, second)
			appendTo(t, c.transcript, "{\"n\":2}\n")
			old := c.k.appendRow
			changed := false
			c.k.appendRow = func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, at time.Time) error {
				if path == c.sources && !changed {
					changed = true
					appendTo(t, c.sources, "{\"session\":\"late\",\"complete\":true,\"sources\":[]}\n")
					if appendOnly {
						appendTo(t, c.transcript, "{\"n\":3}\n")
					} else {
						write(t, c.transcript, "{\"n\":3}\n{\"n\":4}\n", time.Now())
					}
				}
				return old(ctx, conn, path, saved, content, at)
			}
			c.save()
			if appendOnly {
				c.wantConversation("within the captured append bound", `{"n":1}`, `{"n":2}`)
			} else {
				c.wantConversation("before the replacement has matching source evidence", `{"n":1}`)
			}
			c.k.appendRow = old
			c.save()
			if appendOnly {
				c.wantConversation("after the next source snapshot", `{"n":1}`, `{"n":2}`, `{"n":3}`)
			} else {
				c.wantConversation("after the replacement has matching source evidence", `{"n":3}`, `{"n":4}`)
			}
		})
	}
}

func TestClaudeKeeperSourceReadsStopAtTheBoundAndKeepKnownEntries(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_source_bound")
	c := newKeeperRig(t, dsnFile)
	const known = "{\"session\":\"known\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, known, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	write(t, c.sources, known+strings.Repeat("x", 2*ompsessions.KeeperSourcesMaxBytes), time.Now())
	body, _, err := readList(c.sources)
	if err != nil || len(body) != ompsessions.KeeperSourcesMaxBytes+1 {
		t.Fatalf("the bounded read returned %d bytes, %v", len(body), err)
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !bytes.HasPrefix(saved, []byte(known)) || !bytes.Contains(saved, []byte(`"complete":false`)) {
		t.Fatalf("the oversized list lost its known prefix or loss marker: %q, %v", saved, err)
	}
	c = c.next(t, dsnFile, 2)
	if got := local(t, c.sources); !strings.HasPrefix(got, known) || !strings.Contains(got, `"complete":false`) {
		t.Fatalf("the oversized list was restored as whole: %q", got)
	}
}

func TestClaudeKeeperUnfencedRestoreRemovesOnlyTheLocalList(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_unfenced_sources")
	c := keeperRigWithOwnership(t, dsnFile, false)
	c.seed(c.transcript, "{\"n\":1}\n")
	write(t, c.sources, "{\"session\":\"stale\",\"complete\":true,\"sources\":[]}\n", time.Now())
	c.open(c.resumed())
	if _, err := os.Stat(c.sources); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unfenced transcript restore kept a stale local source list: %v", err)
	}
	write(t, c.sources, "{\"session\":\"new\",\"complete\":true,\"sources\":[]}\n", time.Now())
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.save()
	c.wantNoRow(c.sources, "after an unfenced save")
}

func TestClaudeKeeperSourceRestoreRefusesANonregularFile(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_source_fifo")
	c := newKeeperRig(t, dsnFile)
	write(t, c.sources, "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n", time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	if err := os.Remove(c.sources); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(c.sources, 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
	t.Cleanup(k.close)
	if err := k.open(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "is a fifo") {
		t.Fatalf("the start over a source fifo = %v, want refusal", err)
	}
}

func TestClaudeKeeperRestoreRetainsSourceGrowthAfterItsLocalSnapshot(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_restore_source_growth")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	for _, sourcesFirst := range []bool{true, false} {
		for _, divergent := range []bool{true, false} {
			t.Run(fmt.Sprintf("sources first %t divergent %t", sourcesFirst, divergent), func(t *testing.T) {
				c := newKeeperRig(t, dsnFile)
				write(t, c.sources, first, time.Now())
				write(t, c.transcript, "{\"n\":1}\n", time.Now())
				c.save()
				k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
				if err != nil {
					t.Fatal(err)
				}
				k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
				k.readLocals()
				if err := k.acquire(context.Background(), c.conn); err != nil {
					t.Fatal(err)
				}
				k.conn = c.conn
				if divergent {
					write(t, c.sources, second, time.Now())
				} else {
					appendTo(t, c.sources, second)
				}
				appendTo(t, c.transcript, "{\"n\":2}\n")
				order := []*keptFile{k.sources, k.transcript}
				if !sourcesFirst {
					order[0], order[1] = order[1], order[0]
				}
				for _, file := range order {
					if err := k.restore(context.Background(), file); err != nil {
						t.Fatal(err)
					}
				}
				if !strings.Contains(local(t, c.sources), strings.TrimSpace(second)) {
					t.Fatal("the restore discarded a source declared after its initial local snapshot")
				}
				k.save(context.Background())
				saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
				if err != nil || !bytes.Contains(saved, []byte(second)) || divergent && !bytes.Contains(saved, []byte(`"complete":false`)) {
					t.Fatalf("the restored suffix advanced without its source evidence: %q, %v", saved, err)
				}
			})
		}
	}
}

func TestClaudeKeeperMissingListResumeRemainsIncomplete(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_missing_source_resume")
	c := newKeeperRig(t, dsnFile)
	c.seed(c.transcript, "{\"n\":1}\n")
	c = c.next(t, dsnFile, 2)
	if got, ok, err := ompsessions.Read(context.Background(), c.conn, c.sources); err != nil || !ok || len(got) == 0 || !strings.Contains(string(got), `"complete":false`) {
		t.Fatalf("a resumed transcript without saved source evidence got %q, %t, %v", got, ok, err)
	}
}

func TestClaudeKeeperMovedSourcesMatchTheSharedIncompleteFixture(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_source_fixture")
	fixture, err := os.ReadFile("../../../contracts/fixtures/claude-pane/moved-sources.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(fixture), "\n")
	c := newKeeperRig(t, dsnFile)
	write(t, c.sources, lines[0]+lines[1], time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	write(t, c.sources, "", time.Now())
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || semanticTranscript(string(saved)) != semanticTranscript(string(fixture)) {
		t.Fatalf("the source loss differs from the shared reader fixture: %q, %v", saved, err)
	}
	if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
		t.Fatal(err)
	}
	c = c.next(t, dsnFile, 2)
	if got := semanticTranscript(local(t, c.sources)); got != semanticTranscript(string(fixture)) {
		t.Fatalf("a new disk got %q, want the shared incomplete fixture", got)
	}
}

func TestClaudeKeeperSourceReceiptWaitsForARestoredDatabaseToSettleItsList(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_restored_source_row")
	c := newKeeperRig(t, dsnFile)
	ctx := context.Background()
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	before := c.k.sources.saved
	appendTo(t, c.sources, second)
	c.save()
	if err := ompsessions.Replace(ctx, c.conn, c.sources, c.k.sources.saved, []byte(first), time.Now()); err != nil {
		t.Fatal(err)
	}
	closeSessions(c.k.conn)
	if reply := c.k.answer(ctx, c.rowRequest(t, 0, 8)); reply.Kind != keeperUnavailable {
		t.Fatalf("a restored source row got a transcript receipt before settlement: %+v", reply)
	}
	if c.k.sources.saved <= before {
		t.Fatal("the fixture did not retain a later confirmed source length")
	}
	c.k.saveRequested(ctx)
	if reply := c.k.answer(ctx, c.rowRequest(t, 0, 8)); reply.Kind != keeperCommitted {
		t.Fatalf("the reconciled restored source row refused the saved transcript: %+v", reply)
	}
}
