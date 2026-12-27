package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (c *keeperRig) wantConversation(when string, want ...string) {
	c.t.Helper()
	row, _, err := ompsessions.Read(context.Background(), c.conn, c.transcript)
	if err != nil {
		c.t.Fatal(err)
	}
	got := strings.FieldsFunc(string(row), func(r rune) bool { return r == '\n' })
	if !slices.Equal(got, want) {
		c.t.Errorf("%s the table holds the conversation %q, want %q; the keeper logged %q", when, got, want, c.log.String())
	}
}

func keeperOnDisk(t *testing.T, old *keeperRig, dsnFile string, generation uint64) *claudeKeeper {
	t.Helper()
	env := []string{"CLAUDE_CONFIG_DIR=" + old.k.configDir, claudelaunch.SessionVariable + "=" + old.k.session,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
	k, err := newClaudeKeeper(env, old.transcript, "", old.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(old.k.fence.Claim, generation, claudelaunch.NewSessionID())
	t.Cleanup(k.close)
	if err := k.open(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestClaudeKeeperRejectsOldSaveAfterRestore(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_keeper_test")
	old := newKeeperRig(t, dsnFile)
	write(t, old.transcript, "{\"n\":1}\n", time.Now())
	old.save()
	old.wantConversation("after the old keeper's first save", `{"n":1}`)

	mounted := old.k.configDir
	oldDisk, nextDisk := mounted+".old", mounted+".next"
	if err := os.Mkdir(nextDisk, 0o700); err != nil {
		t.Fatal(err)
	}
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	request := old.rowRequest(t, 0, 8)
	move(mounted, oldDisk)
	move(nextDisk, mounted)
	next := &keeperRig{t: t, conn: old.conn, log: old.log, transcript: old.transcript, record: old.record}
	next.k = keeperOnDisk(t, old, dsnFile, 2)

	move(mounted, nextDisk)
	move(oldDisk, mounted)
	appendTo(t, old.transcript, "{\"old\":2}\n")
	old.save()
	var moved *ompsessions.MovedError
	if err := ompsessions.Append(context.Background(), old.conn, old.transcript, 8, []byte("{\"old-binary\":3}\n"), time.Now()); !errors.As(err, &moved) {
		t.Fatalf("old binary length-only append after takeover = %v", err)
	}
	if reply := old.k.answer(context.Background(), request); reply.Kind != keeperStaleOwner {
		t.Fatalf("old keeper's save capability = %+v", reply)
	}
	move(mounted, oldDisk)
	move(nextDisk, mounted)
	next.wantConversation("after the old keeper's save behind the restore", `{"n":1}`)
	appendTo(t, next.transcript, "{\"new\":2}\n")
	next.save()
	next.wantConversation("after the replacement's next save", `{"n":1}`, `{"new":2}`)
}

func (c *keeperRig) rowRequest(t *testing.T, start, end int64) keeperRequest {
	t.Helper()
	body, err := localRange(c.transcript, start, end)
	if err != nil {
		t.Fatal(err)
	}
	return keeperRequest{RequestID: "save-row", SessionID: c.k.session, Operation: keeperSave, Rows: []keeperRow{{
		Binding:  keeperBinding{SessionID: c.k.session, JournalID: "conversation"},
		Journal:  keeperJournal{JournalID: "conversation", Incarnation: c.k.incarnation()},
		Location: keeperBytes{Kind: "bytes", FileID: c.transcript, Start: start, End: end, Digest: digestHex(body)},
	}}}
}

func TestClaudeKeeperConfirmsExactRangeAfterLostReply(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_range")
	for _, fault := range []rowFault{answerLost, connectionLost} {
		t.Run(map[rowFault]string{answerLost: "lost committed reply", connectionLost: "write never arrived"}[fault], func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			line := "{\"text\":\"" + strings.Repeat("a", (1<<20)-10) + "—界\"}\n"
			write(t, c.transcript, line, time.Now())
			c.fault = fault
			c.save()
			request := c.rowRequest(t, 0, int64(len(line)))
			c.k.saveRequested(context.Background())
			reply := c.k.answer(context.Background(), request)
			if reply.Kind != keeperCommitted || len(reply.Rows) != 1 || len(reply.Receipts) != 1 || reply.Owner != c.k.fence.Owner {
				t.Fatalf("exact range confirmation = %+v; logs %s", reply, c.log.String())
			}
			appendTo(t, c.transcript, "{\"suffix\":2}\n")
			c.k.saveRequested(context.Background())
			if reply := c.k.answer(context.Background(), request); reply.Kind != keeperCommitted {
				t.Fatalf("unchanged range after suffix append = %+v", reply)
			}
			before, err := os.Stat(c.transcript)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(c.transcript, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt([]byte("b"), 12); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(c.transcript, before.ModTime(), before.ModTime()); err != nil {
				t.Fatal(err)
			}
			c.k.saveRequested(context.Background())
			if reply := c.k.answer(context.Background(), request); reply.Kind != keeperUnavailable {
				t.Fatalf("same-size earlier mutation was confirmed: %+v", reply)
			}
			fresh := c.rowRequest(t, 0, int64(len(line)))
			if fresh.Rows[0].Journal.Incarnation == request.Rows[0].Journal.Incarnation {
				t.Fatal("same-inode, same-length, same-mtime rewrite kept the old incarnation")
			}
			if reply := c.k.answer(context.Background(), fresh); reply.Kind != keeperCommitted {
				t.Fatalf("new reference after rewrite = %+v", reply)
			}
			changed := fresh
			changed.Rows = slices.Clone(fresh.Rows)
			changed.Rows[0].Journal.JournalID = "different"
			if reply := c.k.answer(context.Background(), changed); reply.Kind != keeperUnavailable {
				t.Fatalf("changed journal accepted: %+v", reply)
			}
			changed.Rows[0] = fresh.Rows[0]
			changed.Rows[0].Location.End--
			if reply := c.k.answer(context.Background(), changed); reply.Kind != keeperUnavailable {
				t.Fatalf("changed range accepted: %+v", reply)
			}
			if err := os.Truncate(c.transcript, int64(len(line)-1)); err != nil {
				t.Fatal(err)
			}
			if reply := c.k.answer(context.Background(), fresh); reply.Kind != keeperUnavailable {
				t.Fatalf("truncated row accepted: %+v", reply)
			}
		})
	}
}

func TestClaudeKeeperMonotonePhaseAndShortTranscriptRewrites(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_monotone")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n{\"n\":2}\n", time.Now())
	c.save()
	previous := c.k.transcript.saved
	for _, body := range []string{"{\"n\":3}\n", "{\"n\":4}\n"} {
		write(t, c.transcript, body, time.Now())
		c.save()
		if c.k.transcript.saved <= previous {
			t.Fatalf("transcript frontier %d did not exceed %d", c.k.transcript.saved, previous)
		}
		previous = c.k.transcript.saved
		c.wantConversation("after a whole-file rewrite", strings.TrimSuffix(body, "\n"))
	}
	previous = c.k.record.saved
	for _, body := range []string{`{"count":2}`, `{"count":3}`, `{"count":1}`} {
		write(t, c.record, body, time.Now())
		c.save()
		if c.k.record.saved <= previous {
			t.Fatalf("phase frontier %d did not exceed %d", c.k.record.saved, previous)
		}
		if err := ompsessions.Replace(context.Background(), c.conn, c.record, previous, []byte(`{"old":1}`), time.Now()); err == nil {
			t.Fatal("delayed old phase CAS succeeded")
		}
		previous = c.k.record.saved
	}
	unchanged := c.k.record.saved
	c.save()
	if c.k.record.saved != unchanged {
		t.Fatal("unchanged file produced another SQL save")
	}
}

func TestClaudeKeeperSaveSocketConfirmsOnlyItsFixedFiles(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_socket")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	path := filepath.Join(shortTempDir(t), claudeSaveSocketName)
	if err := c.k.startSocket(path); err != nil {
		t.Fatal(err)
	}
	go c.k.run()
	defer func() { c.k.finish(time.Now().Add(saveTimeout)) }()
	call := func(request keeperRequest) keeperReply {
		t.Helper()
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(saveTimeout)); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(conn).Encode(request); err != nil {
			t.Fatal(err)
		}
		var reply keeperReply
		if err := json.NewDecoder(conn).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	capability := call(keeperRequest{RequestID: "cap", SessionID: claudeSession, Operation: keeperCapability})
	if capability.Kind != keeperReady || capability.Owner == "" || capability.TranscriptFile != c.transcript {
		t.Fatalf("capability = %+v", capability)
	}
	request := keeperRequest{RequestID: "row", SessionID: claudeSession, Operation: keeperSave, Rows: []keeperRow{{
		Binding:  keeperBinding{SessionID: claudeSession, JournalID: "conversation"},
		Journal:  keeperJournal{JournalID: "conversation", Incarnation: capability.Incarnation},
		Location: keeperBytes{Kind: "bytes", FileID: c.transcript, End: 8, Digest: digestHex([]byte("{\"n\":1}\n"))},
	}}}
	if reply := call(request); reply.Kind != keeperCommitted {
		t.Fatalf("socket save = %+v", reply)
	}
	request.Rows[0].Location.FileID = "/arbitrary/path"
	if reply := call(request); reply.Kind != keeperUnavailable {
		t.Fatalf("arbitrary path accepted: %+v", reply)
	}
	request.SessionID = "another-session"
	if reply := call(request); reply.Kind != keeperUnavailable {
		t.Fatalf("another session accepted: %+v", reply)
	}
}

func TestClaudeKeeperResolvesRealCommitLossOnlyWithAuthoritativeReadback(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_commit_loss")
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "readback available", true: "readback refused"}[refused], func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			proxy, faults := testdb.CommitFaults(t, dsn)
			closeSessions(c.k.conn)
			c.k.sessions.clientURL, c.k.sessions.dsnFile = proxy, ""
			cut := testdb.CutAfterCommit
			if refused {
				cut = testdb.CutAfterCommitRefusing
			}
			fired := faults.Cut("INSERT INTO public.omp_session_files_parts", cut)
			appendTo(t, c.transcript, "{\"n\":2}\n")
			c.save()
			testdb.Met(t, fired)
			request := c.rowRequest(t, 8, 16)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			c.k.saveRequested(ctx)
			reply := c.k.answer(ctx, request)
			cancel()
			want := keeperCommitted
			if refused {
				want = keeperUnavailable
			}
			if reply.Kind != want {
				t.Fatalf("lost COMMIT with refused=%t: %+v; logs %s", refused, reply, c.log.String())
			}
			if refused {
				faults.Refuse(false)
				c.k.saveRequested(context.Background())
				if reply := c.k.answer(context.Background(), request); reply.Kind != keeperCommitted {
					t.Fatalf("readback after recovery = %+v", reply)
				}
			}
			c.wantConversation("after the ambiguous commit", `{"n":1}`, `{"n":2}`)
		})
	}
}

func TestClaudeKeeperReadsBackOnlyNewRecordsUntilItsConnectionChanges(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_record_prefix")
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	counted, sent := testdb.Counted(t, dsn)
	closeSessions(c.k.conn)
	c.k.sessions.clientURL, c.k.sessions.dsnFile = counted, ""
	path, saved := c.k.hostRecords.path, ""
	record := func(line string) keeperReply {
		t.Helper()
		saved += line
		write(t, path, saved, time.Now())
		c.k.saveRequested(ctx)
		return c.k.answer(ctx, keeperRequest{RequestID: "records", SessionID: claudeSession, Operation: keeperSave, RecordsThrough: &keeperPrefix{
			Binding: keeperBinding{SessionID: claudeSession, JournalID: "conversation"},
			Journal: keeperJournal{JournalID: "conversation", Incarnation: c.k.incarnation()},
			End:     int64(len(saved)), Digest: digestHex([]byte(saved)),
		}})
	}
	if reply := record(strings.Repeat("{\"r\":1}\n", 1<<17)); reply.Kind != keeperCommitted {
		t.Fatalf("a megabyte of records = %+v", reply)
	}
	before := sent.Load()
	if reply := record("{\"r\":2}\n"); reply.Kind != keeperCommitted {
		t.Fatalf("one more record = %+v", reply)
	}
	if read := sent.Load() - before; read > 1<<16 {
		t.Errorf("the table sent %d bytes to save one record after %d saved bytes, want only the new record read back", read, len(saved))
	}
	if _, err := admin.Exec(ctx, "UPDATE public.omp_session_files_parts SET content = replace(content, '1', '9') WHERE path = $1", path); err != nil {
		t.Fatal(err)
	}
	closeSessions(c.k.conn)
	if reply := record("{\"r\":3}\n"); reply.Kind != keeperUnavailable {
		t.Errorf("a keeper on a new connection confirmed records that the table no longer holds: %+v", reply)
	}
}

func TestClaudeKeeperHigherGenerationFencesALiveRollbackWriter(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_rollback")
	ctx := context.Background()
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	rollback, _, err := ompsessions.Read(ctx, c.conn, c.transcript)
	if err != nil {
		t.Fatal(err)
	}
	rollbackSaved := int64(len(rollback))
	if err := ompsessions.Append(ctx, c.conn, c.transcript, rollbackSaved, []byte("{\"old\":2}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	rollbackSaved += int64(len("{\"old\":2}\n"))
	if err := os.RemoveAll(filepath.Join(c.k.configDir, "projects")); err != nil {
		t.Fatal(err)
	}
	next := keeperOnDisk(t, c, dsnFile, 3)
	if next.unfenced == nil {
		t.Fatal("disposable disk re-upgrade lost authoritative old-writer detection")
	}
	id := next.unfenced.ID
	var moved *ompsessions.MovedError
	if err := ompsessions.Append(ctx, c.conn, c.transcript, rollbackSaved, []byte("{\"late\":3}\n"), time.Now()); !errors.As(err, &moved) {
		t.Fatalf("live rollback writer saved after restore: %v", err)
	}
	c.wantConversation("after re-upgrade with rollback alive", `{"n":1}`, `{"old":2}`)
	again := keeperOnDisk(t, c, dsnFile, 4)
	if again.unfenced == nil || again.unfenced.ID != id {
		t.Fatal("crash before host checkpoint consumed rollback evidence")
	}
	if err := ompsessions.Append(ctx, c.conn, c.transcript, rollbackSaved, []byte("{\"later\":4}\n"), time.Now()); !errors.As(err, &moved) {
		t.Fatalf("live rollback writer saved after next restore: %v", err)
	}
	checkpoint := "{\"kind\":\"initialization\"}\n"
	write(t, again.hostRecords.path, checkpoint, time.Now())
	again.saveRequested(ctx)
	through := &keeperPrefix{Binding: keeperBinding{SessionID: again.session, JournalID: "conversation"},
		Journal: keeperJournal{JournalID: "conversation", Incarnation: again.incarnation()}, End: int64(len(checkpoint)), Digest: digestHex([]byte(checkpoint))}
	request := keeperRequest{RequestID: "checkpoint", SessionID: again.session, Operation: keeperAcknowledge,
		Checkpoint: &keeperCheckpoint{UnfencedWrite: id, RecordsThrough: through}}
	if reply := again.answer(ctx, request); reply.Kind != keeperCommitted {
		t.Fatalf("durable checkpoint acknowledgement = %+v", reply)
	}
	if final := keeperOnDisk(t, c, dsnFile, 5); final.unfenced != nil {
		t.Fatal("checkpoint acknowledgement did not survive next acquisition")
	}
}

func TestClaudeKeeperMapsSourceOffsetsAcrossMonotonePadding(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_offset_mapping")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"long\":\"first row to replace\"}\n", time.Now())
	c.save()
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	if c.k.transcript.saved <= c.k.transcript.source {
		t.Fatal("shorter rewrite has no SQL-only padding")
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.k.saveRequested(context.Background())
	request := c.rowRequest(t, 8, 16)
	if reply := c.k.answer(context.Background(), request); reply.Kind != keeperCommitted {
		t.Fatalf("source row after padded rewrite = %+v", reply)
	}
	c.wantConversation("after a suffix beyond SQL padding", `{"n":1}`, `{"n":2}`)
}

func TestClaudeKeeperMissingResumeRemainsGoneAfterReservation(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_missing_resume")
	c := newKeeperRig(t, dsnFile)
	env := []string{"CLAUDE_CONFIG_DIR=" + c.k.configDir, claudelaunch.SessionVariable + "=" + c.k.session,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
	for _, generation := range []uint64{2, 3} {
		k, err := newClaudeKeeper(env, c.transcript, "", c.log)
		if err != nil {
			t.Fatal(err)
		}
		k.own(c.k.fence.Claim, generation, claudelaunch.NewSessionID())
		if err := k.open(context.Background(), nil); !errors.Is(err, shimwire.SessionGone) {
			t.Fatalf("missing resume at generation %d = %v", generation, err)
		}
		k.close()
	}
}

func TestClaudeKeeperPeriodicOnlyProofWaitsForDurableTick(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_periodic_proof")
	for _, tc := range []struct {
		name    string
		proof   bool
		control string
		held    bool
		changed bool
	}{
		{name: "no proof environment", control: `{"requestedSave":"periodic-only"}`},
		{name: "no control", proof: true},
		{name: "another control value", proof: true, control: `{"requestedSave":"periodic"}`},
		{name: "periodic-only", proof: true, control: `{"requestedSave":"periodic-only"}`, held: true},
		{name: "periodic-only still checks exact bytes", proof: true, control: `{"requestedSave":"periodic-only"}`, held: true, changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			directory := t.TempDir()
			if tc.control != "" {
				if err := os.WriteFile(filepath.Join(directory, "keeper-control.json"), []byte(tc.control), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"CLAUDE_CONFIG_DIR=" + c.k.configDir, claudelaunch.SessionVariable + "=" + c.k.session,
				ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
			if tc.proof {
				env = append(env, "LEGION_HOST_RECORDS_PROOF_DIR="+directory)
			}
			fence := *c.k.fence
			c.k.close()
			k, err := newClaudeKeeper(env, "", "", c.log)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k.close)
			k.own(fence.Claim, fence.Generation, fence.Owner)
			if err := k.open(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			c.k = k
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.transcript, "{\"n\":2}\n")
			request := c.rowRequest(t, 8, 16)
			if tc.changed {
				request.Rows[0].Location.Digest = strings.Repeat("0", 64)
			}
			clk := clocktest.New(time.Now())
			k.clock = clk
			go k.run()
			defer func() { k.finish(time.Now().Add(saveTimeout)) }()
			clk.AwaitArmed(t, "the keeper's existing periodic save", 1)
			call := keeperCall{request: request, answer: make(chan keeperReply, 1)}
			k.requests <- call
			capability := keeperCall{request: keeperRequest{RequestID: "capability-barrier", SessionID: fence.Session, Operation: keeperCapability}, answer: make(chan keeperReply, 1)}
			k.requests <- capability
			if reply := testwait.Receive(t, "the capability while a save request is queued", capability.answer); reply.Kind != keeperReady {
				t.Fatalf("capability = %+v, want ready", reply)
			}
			if !tc.held {
				if reply := testwait.Receive(t, "the normally accelerated save", call.answer); reply.Kind != keeperCommitted {
					t.Fatalf("normal save = %+v, want committed", reply)
				}
				c.wantConversation("without the exact proof control", `{"n":1}`, `{"n":2}`)
				return
			}
			select {
			case reply := <-call.answer:
				t.Fatalf("periodic-only request answered before the periodic SQL tick: %+v", reply)
			default:
			}
			c.wantConversation("before the periodic-only tick", `{"n":1}`)
			event, err := os.ReadFile(filepath.Join(directory, "keeper-events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var point struct {
				At        int64  `json:"at"`
				Operation string `json:"operation"`
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal(event, &point); err != nil || point.At == 0 || point.Operation != "periodic-only" || point.SessionID != fence.Session {
				t.Fatalf("periodic-only proof event = %q, %v", event, err)
			}
			clk.Advance(saveInterval)
			reply := testwait.Receive(t, "the exact save reply after the periodic SQL tick", call.answer)
			want := keeperCommitted
			if tc.changed {
				want = keeperUnavailable
			}
			if reply.Kind != want {
				t.Fatalf("periodic-only result = %+v, want %s", reply, want)
			}
			if !tc.changed && (len(reply.Receipts) != 1 || reply.Receipts[0].Frontier != request.Rows[0].Location) {
				t.Fatalf("periodic-only reply has no exact row receipt: %+v", reply)
			}
			c.wantConversation("after the periodic-only tick", `{"n":1}`, `{"n":2}`)
		})
	}
}
