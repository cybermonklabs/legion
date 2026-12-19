package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// guestPowerLossVariable names the case and phase of
// TestTheDeliveryJournalSurvivesLossOfUnsyncedWritesAndLauncherRestore, "<case> write" or
// "<case> check", which only scripts/e2e/guest-power-loss.sh sets, inside the guest kernel it
// boots. guestEvidenceVariable names a directory of the guest's memory, which the simulated power
// loss leaves as it is: what a phase saw, as Dispatch and the plugin would have. guestDiskVariable
// names a directory on the device the loss cuts, where a case that runs no bridge keeps its
// journal; a case that runs one keeps it under TMPDIR, which the script points at the device.
const (
	guestPowerLossVariable = "LEGION_GUEST_POWER_LOSS"
	guestEvidenceVariable  = "LEGION_GUEST_EVIDENCE"
	guestDiskVariable      = "LEGION_GUEST_DISK"
)

// guestReadyLine is what a write phase prints once it has reached the point its case is cut at,
// and the script kills the test binary when it reads it.
const guestReadyLine = "GUEST-POWER-LOSS READY"

// guestEvidence is what a write phase saw before the cut, which its check phase holds the
// journal to after the loss.
type guestEvidence struct {
	// Journal is the journal's absolute path.
	Journal string `json:"journal"`
	// Line is the exact line the bridge handed to Claude Code.
	Line []byte `json:"line,omitempty"`
	// Answered is whether the inbox client read the bridge's answer to the frame.
	Answered bool `json:"answered"`
	// Output is whether the bridge forwarded the turn's tool start.
	Output bool `json:"output"`
	// Transcript is the absolute path of Claude Code's transcript, where the case holds the
	// bridge to the row of the Send it answered taken.
	Transcript string `json:"transcript,omitempty"`
	// Durable are the ids of the frames Append answered durable.
	Durable []string `json:"durable,omitempty"`
	// Taken are the ids of the frames whose take Append answered durable.
	Taken []string `json:"taken,omitempty"`
	// Older is a copy, in the guest's memory, of the journal's file as it was when half of its
	// frames were durable: the older local file the launcher-restore check puts back.
	Older string `json:"older,omitempty"`
	// Database and DSNFile are the store's database, which the check phase drops, and the file
	// naming its URL.
	Database string `json:"database,omitempty"`
	DSNFile  string `json:"dsn_file,omitempty"`
}

// TestTheDeliveryJournalSurvivesLossOfUnsyncedWritesAndLauncherRestore is the named test `the
// delivery journal survives loss of unsynced writes and launcher restore`. It runs only inside the
// guest kernel scripts/e2e/guest-power-loss.sh boots, where the journal sits on a device-mapper
// device (dm-flakey) that discards every write no fsync made durable when the script simulates a
// power loss; elsewhere it skips. Each case runs twice: its write phase drives the journal to the
// point the case is cut at, records what it saw, and blocks until the script kills the test binary;
// the script then cuts the power, and the check phase, a new process, reads what is left.
//
//   - take-boundary: the real bridge over the rig's fake Claude Code, cut where a take's record must
//     be synced before its answer, with the take's record written and its sync held. The
//     handover's exact frame and the capture's start, both synced before Claude Code read the
//     frame, survive, and where the inbox client read a take answer before the cut, so does the
//     take.
//   - answer-observed: the same bridge, with every fsync of Claude Code's transcript held until the
//     inbox client has read the take answer, which may only say take_unrecorded then, and no
//     settled line has come; cut once the syncs are freed, the settled line has come and the
//     bridge forwarded the turn's tool start. The handover's exact frame, the take and the output
//     record survive, in that order, and the Send's row survives in the transcript, which sits
//     beside the journal on the same device: a Send whose settled line went out is one whose row
//     survives the crash.
//   - create-or-replace: a journal created in a new directory, then replaced by a second open's
//     rewrite, cut right after the appends behind that rewrite. Every frame answered durable
//     survives. The device holds ext4 with no journal of its own, so a rename is durable only
//     through the directory's fsync.
//   - launcher-restore: a journal whose store is a PostgreSQL database, cut after twenty frames
//     and a take of the last, with a copy of its file kept from when ten frames were durable. It
//     is restored into a fresh workspace from the store alone, as the launcher restores the
//     journal's row (claudeKeeper in internal/launcher), and opened on its store; then the older
//     copy is put back as the local file and the journal is opened on its store again, as a
//     bridge restarts on a disk that came back older than its row. Each time every frame and take
//     answered durable survives: the rebuild from the store keeps the take, and an older local
//     file is joined with the row by seq, never taken in its place.
func TestTheDeliveryJournalSurvivesLossOfUnsyncedWritesAndLauncherRestore(t *testing.T) {
	value := os.Getenv(guestPowerLossVariable)
	if value == "" {
		t.Skip(guestPowerLossVariable + " is unset: this test runs only in the guest kernel of scripts/e2e/guest-power-loss.sh")
	}
	name, _, _ := strings.Cut(value, " ")
	evidence := filepath.Join(os.Getenv(guestEvidenceVariable), name+".json")
	switch value {
	case "take-boundary write":
		guestTakeBoundary(t, evidence)
	case "answer-observed write":
		guestAnswerObserved(t, evidence)
	case "create-or-replace write":
		guestCreateOrReplace(t, evidence)
	case "launcher-restore write":
		guestLauncherRestore(t, evidence)
	case "take-boundary check", "answer-observed check":
		guestCheckFrame(t, name, readGuestEvidence(t, evidence))
	case "create-or-replace check":
		guestCheckDurable(t, readGuestEvidence(t, evidence), JournalOptions{}, "after the loss")
	case "launcher-restore check":
		guestCheckRestore(t, readGuestEvidence(t, evidence))
	default:
		t.Fatalf("%s=%q names no case and phase", guestPowerLossVariable, value)
	}
}

// guestTakeBoundary sends one frame through the real bridge, frees the syncs up to the take's, and
// holds that one: the take's record is written and not durable, and the bridge holds its answer
// back until that sync.
func guestTakeBoundary(t *testing.T, evidence string) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	heldSync(t, files, "the handover's sync").free()
	heldSync(t, files, "the take's sync")
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	_, answered := inbox.answerWithin(2 * time.Second)
	writeGuestEvidence(t, evidence, guestEvidence{Journal: r.journalPath(), Line: line, Answered: answered})
	guestReady(t, "take-boundary")
}

// guestAnswerObserved sends one frame through the real bridge and waits for what an observer
// sees of it: the take answer, the settled line, then the turn's tool start. The fake Claude Code
// writes the frame's row with no fsync of its own, and every fsync the bridge makes of the
// transcript is held while the inbox client waits 10 s for the answer. A bridge may answer then
// only take_unrecorded, which claims no saved row, and must send no settled line while the syncs
// are held; the settled line comes once they are freed and a sync covers the row. A bridge that
// answers a take or settles it before a sync covers its row fails here, before the cut. One that
// holds its answer until a sync answers taken once the syncs are freed.
func guestAnswerObserved(t *testing.T, evidence string) {
	const script = "script queued,started,init,echo,tool:toolu_1,result:self:1,completed"
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.syncTranscript = func(file *os.File) error {
			<-release
			return file.Sync()
		}
	}, "-p", "--resume", sessionID)
	// A write phase that fails frees the syncs, so that its bridge ends before the rig's cleanup
	// waits for it.
	t.Cleanup(free)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, script))
	r.expect("agent_start", nil)
	got, early := inbox.answerWithin(10 * time.Second)
	switch {
	case !early:
		free()
		got, _ = inbox.answerWithin(deadlineWait(t))
		if got.ID != "send" || !got.OK || got.Code != "" {
			t.Fatalf("answer = %+v once the transcript's syncs were freed, want taken", got)
		}
	case got.ID != "send" || got.Code != codeTakeUnrecorded:
		t.Fatalf("answer = %+v with the transcript's syncs held, want %s: no sync covers the Send's row yet", got, codeTakeUnrecorded)
	default:
		receipts := r.receiptClient("receipts of send")
		if err := receipts.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if line, err := receipts.answers.ReadBytes('\n'); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the receipts connection sent %q (%v) with the transcript's syncs held, want no line before a sync covers the Send's row", line, err)
		}
		free()
		receipts.receiptsOf(JournalAckSettled, "send")
	}
	if name := r.tool(); name != "toolu_1" {
		t.Fatalf("the bridge forwarded tool %q, want toolu_1", name)
	}
	line, err := userLine(script, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	writeGuestEvidence(t, evidence, guestEvidence{Journal: r.journalPath(), Line: line, Answered: true, Output: true, Transcript: r.transcriptPath()})
	guestReady(t, "answer-observed")
}

// guestCreateOrReplace creates a journal in a new directory, appends to it, closes it, opens it
// again, which replaces the file with a rewrite, and appends again, the second journal left open
// as a bridge that dies leaves it.
func guestCreateOrReplace(t *testing.T, evidence string) {
	path := guestJournalPath(t)
	var durable []string
	for round := range 2 {
		j, err := OpenJournal(context.Background(), JournalOptions{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 10 {
			id := fmt.Sprintf("open%d-%02d", round, i)
			if err := j.Append(journalFrame(id)); err != nil {
				t.Fatal(err)
			}
			durable = append(durable, id)
		}
		if round == 0 {
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeGuestEvidence(t, evidence, guestEvidence{Journal: path, Durable: durable})
	guestReady(t, "create-or-replace")
}

// guestLauncherRestore keeps a journal whose store is a database of its own on the server
// LEGION_TEST_PG_DSN names, and appends twenty frames and a take of the last to it, keeping a copy
// of the journal's file, in the guest's memory, from when ten frames were durable. The database
// outlives this process, which the script kills, and the check phase drops it.
func guestLauncherRestore(t *testing.T, evidence string) {
	ctx := context.Background()
	database, url := guestDatabase(t)
	dsnFile := filepath.Join(filepath.Dir(evidence), "launcher-restore.dsn")
	if err := os.WriteFile(dsnFile, []byte(url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(filepath.Dir(evidence), "launcher-restore.older")
	path := guestJournalPath(t)
	store := guestStore(t, dsnFile, path)
	j, err := OpenJournal(ctx, JournalOptions{Path: path, Sink: store})
	if err != nil {
		t.Fatal(err)
	}
	var durable []string
	for i := range 20 {
		id := fmt.Sprintf("stored-%02d", i)
		if err := j.Append(journalFrame(id)); err != nil {
			t.Fatal(err)
		}
		durable = append(durable, id)
		if i == 9 {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(older, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	taken := durable[len(durable)-1]
	take := journalRow(JournalTake, taken)
	take.Evidence = JournalEvidenceEcho
	if err := j.Append(take); err != nil {
		t.Fatal(err)
	}
	writeGuestEvidence(t, evidence, guestEvidence{Journal: path, Durable: durable, Taken: []string{taken}, Older: older,
		Database: database, DSNFile: dsnFile})
	guestReady(t, "launcher-restore")
}

// guestCheckFrame holds the journal left after the loss, and the transcript where the case names
// it, to what the bridge's observer saw.
func guestCheckFrame(t *testing.T, name string, seen guestEvidence) {
	records := guestRecords(t, seen.Journal, JournalOptions{})
	position := func(kind JournalKind, match func(JournalRecord) bool) int {
		return slices.IndexFunc(records, func(r JournalRecord) bool { return r.Kind == kind && match(r) })
	}
	ofFrame := func(r JournalRecord) bool { return r.UUID == dispatchUUID }
	if position(JournalCaptureStart, func(JournalRecord) bool { return true }) < 0 {
		t.Errorf("the journal holds no capture start, which was durable before Claude Code started: %v", journalKinds(records))
	}
	handover := position(JournalHandover, ofFrame)
	if handover < 0 {
		t.Fatalf("the journal holds no handover of the frame, which was durable before Claude Code read it: %v", journalKinds(records))
	}
	if got := records[handover].Line; string(got) != string(seen.Line) {
		t.Errorf("the handover holds the line %q, want the exact frame %q", got, seen.Line)
	}
	take := position(JournalTake, ofFrame)
	if seen.Answered && take < 0 {
		t.Errorf("the inbox client read the take answered before the loss, and the journal after it holds no take: %v", journalKinds(records))
	}
	if take >= 0 && take < handover {
		t.Errorf("the take comes before the handover: %v", journalKinds(records))
	}
	if seen.Output {
		output := position(JournalOutput, func(r JournalRecord) bool {
			return slices.Equal(r.Handovers, []JournalAttempt{{ID: "send", UUID: dispatchUUID}}) &&
				r.MessageID == "msg_toolu_1" && slices.Equal(r.ToolUseIDs, []string{"toolu_1"})
		})
		switch {
		case output < 0:
			t.Errorf("the bridge forwarded the tool start before the loss, and the journal after it holds no output record of it: %v", journalKinds(records))
		case output < take:
			t.Errorf("the output record comes before the take: %v", journalKinds(records))
		}
	}
	t.Logf("%s: the journal after the loss holds %v", name, journalKinds(records))
	if seen.Transcript != "" {
		rows := guestTranscriptRows(t, seen.Transcript)
		if !slices.Contains(rows, dispatchUUID) {
			t.Errorf("the inbox client read the Send answered taken before the loss, and the transcript after it holds no row of it: %s holds rows %q", seen.Transcript, rows)
		}
		t.Logf("%s: the transcript %s after the loss holds rows %q", name, seen.Transcript, rows)
	}
}

// guestTranscriptRows answers the uuid of each line of the transcript at path, "" for a line that
// names none, and none where the loss left no file there.
func guestTranscriptRows(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for line := range strings.Lines(string(data)) {
		var row struct {
			UUID string `json:"uuid"`
		}
		_ = json.Unmarshal([]byte(line), &row)
		rows = append(rows, row.UUID)
	}
	return rows
}

// guestCheckDurable holds the journal at seen.Journal, opened with opts, to every frame and take
// its write phase saw answered durable; where says when the journal was opened.
func guestCheckDurable(t *testing.T, seen guestEvidence, opts JournalOptions, where string) {
	records := guestRecords(t, seen.Journal, opts)
	held, taken := map[string]bool{}, map[string]bool{}
	for _, r := range records {
		switch r.Kind {
		case JournalHandover:
			held[r.ID] = true
		case JournalTake:
			taken[r.ID] = true
		}
	}
	var lost []string
	for _, id := range seen.Durable {
		if !held[id] {
			lost = append(lost, id)
		}
	}
	if len(lost) > 0 {
		t.Errorf("%d of the %d frames answered durable are not in the journal %s: %v", len(lost), len(seen.Durable), where, lost)
	}
	var untaken []string
	for _, id := range seen.Taken {
		if !taken[id] {
			untaken = append(untaken, id)
		}
	}
	if len(untaken) > 0 {
		t.Errorf("the takes of %v were answered durable, and the journal %s holds none of them", untaken, where)
	}
	t.Logf("the journal %s holds %d records; %d frames and %d takes were answered durable", where, len(records), len(seen.Durable), len(seen.Taken))
}

// guestCheckRestore restores the journal from its store into a fresh workspace, as the launcher
// restores the journal's row before the bridge starts (claudeKeeper.open in internal/launcher),
// and holds the journal its store then opens to every frame and take answered durable. It then
// puts back the older copy of the journal's file the write phase kept, as a bridge finds a disk
// that came back older than its row, and holds the journal opened on its store again to the same.
func guestCheckRestore(t *testing.T, seen guestEvidence) {
	ctx := context.Background()
	defer guestDropDatabase(t, seen.Database)
	if _, err := os.Stat(seen.Journal); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the fresh workspace already holds %s (%v): the check must start without the pod's disk", seen.Journal, err)
	}
	conn, err := ompsessions.Connect(ctx, seen.DSNFile)
	if err != nil {
		t.Fatal(err)
	}
	row, ok, err := ompsessions.Read(ctx, conn, seen.Journal)
	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_ = conn.Close(closeCtx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("the store holds no row of the journal %s", seen.Journal)
	}
	if err := os.MkdirAll(filepath.Dir(seen.Journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seen.Journal, row, 0o600); err != nil {
		t.Fatal(err)
	}
	guestCheckDurable(t, seen, JournalOptions{Sink: guestStore(t, seen.DSNFile, seen.Journal)}, "restored from its store into a fresh workspace")
	older, err := os.ReadFile(seen.Older)
	if err != nil {
		t.Fatalf("the write phase kept no older copy of the journal's file: %v", err)
	}
	if err := os.WriteFile(seen.Journal, older, 0o600); err != nil {
		t.Fatal(err)
	}
	guestCheckDurable(t, seen, JournalOptions{Sink: guestStore(t, seen.DSNFile, seen.Journal)}, "opened on its store beside an older local file")
}

// guestRecords opens the journal at path with opts, as a restarted bridge does, and answers what
// it holds.
func guestRecords(t *testing.T, path string, opts JournalOptions) []JournalRecord {
	t.Helper()
	opts.Path = path
	j, err := OpenJournal(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	}()
	return j.Records()
}

// guestJournalPath is a journal's path in a new directory on the device the loss cuts. The
// directory is made durable first, as a session's configuration directory is long before its
// bridge starts, so the case holds the journal's own syncs alone: this is the test's own fsync of
// each directory, never the journal's (syncJournalDir), so a journal that skips that sync fails.
func guestJournalPath(t *testing.T) string {
	t.Helper()
	disk := os.Getenv(guestDiskVariable)
	if disk == "" {
		t.Fatalf("%s names no directory on the device the loss cuts", guestDiskVariable)
	}
	path := claudelaunch.JournalPath(filepath.Join(disk, "config"), sessionID)
	for _, dir := range []string{filepath.Join(disk, "config"), filepath.Dir(path)} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, synced := range []string{dir, filepath.Dir(dir)} {
			d, err := os.Open(synced)
			if err != nil {
				t.Fatal(err)
			}
			err = d.Sync()
			if closeErr := d.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return path
}

// guestStore is the journal's store, opened as the bridge opens it from its environment.
func guestStore(t *testing.T, dsnFile, path string) *ompsessions.JournalStore {
	t.Helper()
	store, err := ompsessions.OpenJournalStore([]string{
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
		ompsessions.DSNFileVariable + "=" + dsnFile,
	}, path)
	if err != nil || store == nil {
		t.Fatalf("OpenJournalStore = %v, %v", store, err)
	}
	return store
}

// guestDatabase makes an empty database on the server LEGION_TEST_PG_DSN names, with JIT off,
// and answers its name and URL. Nothing drops it here: the write phase ends killed, and the
// check phase drops it (guestDropDatabase).
func guestDatabase(t *testing.T) (string, string) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatal("LEGION_TEST_PG_DSN names no server for the journal's store")
	}
	name, err := testdb.RandomName("legion_guest_journal")
	if err != nil {
		t.Fatal(err)
	}
	admin := guestAdmin(t)
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatal(err)
	}
	url, err := testdb.DatabaseURL(dsn, name)
	if err != nil {
		t.Fatal(err)
	}
	return name, url
}

// guestDropDatabase drops the store's database the write phase made.
func guestDropDatabase(t *testing.T, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin := guestAdmin(t)
	defer admin.Close(ctx)
	if err := testdb.Drop(ctx, admin, name); err != nil {
		t.Error(err)
	}
}

// guestAdmin is a connection to the postgres database of the server LEGION_TEST_PG_DSN names.
func guestAdmin(t *testing.T) *pgx.Conn {
	t.Helper()
	url, err := testdb.DatabaseURL(os.Getenv("LEGION_TEST_PG_DSN"), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// journalPath is the absolute path of the journal of the rig's bridge.
func (r *rig) journalPath() string {
	return claudelaunch.JournalPath(filepath.Dir(r.record), sessionID)
}

// transcriptPath is the absolute path of the transcript the rig's fake Claude Code writes
// (fakeTranscript).
func (r *rig) transcriptPath() string {
	return filepath.Join(filepath.Dir(r.record), "projects", "project", sessionID+".jsonl")
}

// writeGuestEvidence writes seen where the check phase reads it, whole or not at all.
func writeGuestEvidence(t *testing.T, path string, seen guestEvidence) {
	t.Helper()
	data, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".partial", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".partial", path); err != nil {
		t.Fatal(err)
	}
}

func readGuestEvidence(t *testing.T, path string) guestEvidence {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the write phase left no evidence: %v", err)
	}
	var seen guestEvidence
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	return seen
}

// guestReady prints the line the script kills the test binary at, and waits for that kill.
func guestReady(t *testing.T, name string) {
	t.Helper()
	fmt.Printf("%s %s\n", guestReadyLine, name)
	time.Sleep(24 * time.Hour)
	t.Fatal("the script never killed the write phase")
}
