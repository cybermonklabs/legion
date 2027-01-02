package sandboxmove

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/volumetar"
)

// Store keeps the move records of the daemon's project.
type Store interface {
	// ReadMoves answers every record of project, in Sandbox name order.
	ReadMoves(ctx context.Context, project string) ([]Record, error)
	// WriteMove writes rec when the stored record of rec.SandboxUID is at phase from, or absent when
	// from is empty, and refuses otherwise with an error that wraps ErrMoveChanged.
	WriteMove(ctx context.Context, rec Record, from Phase) error
}

// ErrMoveChanged is a write whose record another write changed first.
var ErrMoveChanged = errors.New("the move record changed before the write")

// Cluster is what holds the project's old Sandboxes.
type Cluster interface {
	// Sandboxes lists the project's old Sandboxes.
	Sandboxes(ctx context.Context) ([]Sandbox, error)
	// Fence stops everything of s that could write its disk, and answers once nothing does. A
	// Sandbox fenced already is no error. ErrDiskGoesWithPod refuses a fence that would lose the disk.
	Fence(ctx context.Context, s Sandbox) error
	// Copy writes paths of s's disk, relative to /legion, to out as one tar stream. It creates at
	// most one pod, named pod, which the caller records first, and removes it. ErrNoDisk is a
	// Sandbox whose disk went with its pod before the move.
	Copy(ctx context.Context, s Sandbox, pod string, paths []string, out io.Writer) error
	// RemoveCopyPod deletes the copy pod name when it is there, and says whether it is gone.
	RemoveCopyPod(ctx context.Context, name string) (bool, error)
	// Delete deletes s, with its UID as the precondition, and its disk, and answers once a read
	// shows both gone. A Sandbox gone already is no error.
	Delete(ctx context.Context, s Sandbox) error
}

var (
	// ErrNoDisk is a Sandbox that has no disk to copy: its disk went with its pod before the move.
	ErrNoDisk = errors.New("the Sandbox's disk went with its pod before the move")
	// ErrDiskGoesWithPod is a Sandbox whose running pod holds its only disk: a fence by the old
	// cluster would delete the disk with the pod, so the move of such a pod runs under the Sandbox
	// runtime, by `legion project release --move`, which copies the disk while the pod stands.
	ErrDiskGoesWithPod = errors.New("the Sandbox's running pod holds its only disk, which a fence would delete: run `legion project release --move` under the Sandbox runtime first")
	// ErrHeld is a move that keeps a Sandbox and its disk: Record.Held says why.
	ErrHeld = errors.New("the move keeps the old Sandbox and its disk")
	// ErrNoSandbox is an issue or controller that has no old Sandbox.
	ErrNoSandbox = errors.New("no old Sandbox")
)

// HeldError is a save that must not go on until a person acts: a push GitHub refused, say.
type HeldError struct{ Why string }

func (e *HeldError) Error() string { return e.Why }

// WorkSaver carries the unpushed work of an issue's disk, unpacked in root, to GitHub and reads it
// back: each working copy's work is on its branch when Save returns. at is the newest write the
// copy holds, which the rescue's commits carry as their dates, so that a save run again after a
// crash makes the same commits.
type WorkSaver interface {
	Save(ctx context.Context, root, issue string, at time.Time) (Work, error)
}

// SessionConfirmer answers the controller's recorded session and whether the session store holds it.
type SessionConfirmer func(ctx context.Context) (session string, held bool, err error)

// IssuePaths are what an issue's copy reads: the clones, the working copies and the roles' state
// homes, where the saved reports are.
var IssuePaths = []string{"repos", "workspaces", "scratch/state"}

// ControllerPaths are what the controller's move reads of its old disk: the roles' state homes,
// where the saved reports are. Nothing of it is copied into the controller actor, which starts
// fresh and continues its conversation from the session store.
var ControllerPaths = []string{"scratch/state"}

// Mover moves the project's old Sandboxes. It is safe for concurrent use: each Sandbox moves under
// its own lock, and one copy runs at a time.
type Mover struct {
	Project string
	Store   Store
	Cluster Cluster
	Work    WorkSaver
	Log     *slog.Logger
	Now     func() time.Time
	// TempDir holds each copy while the move reads it; empty is the system's.
	TempDir string
	// Poll is the pause between reads that wait; zero is a second.
	Poll time.Duration

	// after runs after each recorded phase; a test stops the move there, as a restart would.
	after func(Record) error
	// plant reorders the move for the negative controls: plantDeleteFirst deletes before it saves,
	// plantNoFence skips the fence.
	plant string

	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	copies sync.Mutex
}

const (
	plantDeleteFirst = "delete-first"
	plantNoFence     = "no-fence"
)

func (m *Mover) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Mover) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (m *Mover) lock(uid string) func() {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*sync.Mutex{}
	}
	l, ok := m.locks[uid]
	if !ok {
		l = &sync.Mutex{}
		m.locks[uid] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// stored answers the stored record of uid.
func (m *Mover) stored(ctx context.Context, uid string) (Record, bool, error) {
	records, err := m.Store.ReadMoves(ctx, m.Project)
	if err != nil {
		return Record{}, false, fmt.Errorf("read the move records: %w", err)
	}
	for _, rec := range records {
		if rec.SandboxUID == uid {
			return rec, true, nil
		}
	}
	return Record{}, false, nil
}

// record reads the stored record of s, or records s as listed.
func (m *Mover) record(ctx context.Context, s Sandbox) (Record, error) {
	rec, found, err := m.stored(ctx, s.UID)
	if err != nil || found {
		return rec, err
	}
	rec = Record{Project: m.Project, Sandbox: s.Name, SandboxUID: s.UID, Kind: s.Kind, Issue: s.Issue, Claim: s.Claim,
		PodUID: s.PodUID, Phase: PhaseListed, UpdatedAt: m.now().UTC()}
	if err := m.Store.WriteMove(ctx, rec, ""); err != nil {
		return Record{}, fmt.Errorf("record the old Sandbox %s: %w", s.Name, err)
	}
	if m.after != nil {
		return rec, m.after(rec)
	}
	return rec, nil
}

// write writes next over rec, from rec's phase, and runs the test hook.
func (m *Mover) write(ctx context.Context, rec *Record, next Record) error {
	next.UpdatedAt = m.now().UTC()
	if err := m.Store.WriteMove(ctx, next, rec.Phase); err != nil {
		return fmt.Errorf("record the old Sandbox %s %s: %w", rec.Sandbox, next.Phase, err)
	}
	*rec = next
	m.log().Info("sandbox move: recorded", "sandbox", rec.Sandbox, "uid", rec.SandboxUID, "kind", rec.Kind, "issue", rec.Issue,
		"phase", rec.Phase, "held", rec.Held)
	if m.after != nil {
		return m.after(*rec)
	}
	return nil
}

// hold records why the move keeps the Sandbox, at its phase, and answers ErrHeld.
func (m *Mover) hold(ctx context.Context, rec *Record, next Record, why string) error {
	next.Held = why
	if err := m.write(ctx, rec, next); err != nil {
		return err
	}
	m.log().Warn("sandbox move: keeps the old Sandbox and its disk", "sandbox", rec.Sandbox, "issue", rec.Issue, "phase", rec.Phase, "held", why)
	return fmt.Errorf("%w %s: %s", ErrHeld, rec.Sandbox, why)
}

func sandboxOf(rec Record) Sandbox {
	return Sandbox{Name: rec.Sandbox, UID: rec.SandboxUID, Kind: rec.Kind, Issue: rec.Issue, PodUID: rec.PodUID, Claim: rec.Claim}
}

// find answers the Sandbox of kind and issue: its unfinished record's, or the old cluster's.
func (m *Mover) find(ctx context.Context, kind Kind, issue string) (Sandbox, error) {
	records, err := m.Store.ReadMoves(ctx, m.Project)
	if err != nil {
		return Sandbox{}, fmt.Errorf("read the move records: %w", err)
	}
	for _, rec := range records {
		if rec.Kind == kind && strings.EqualFold(rec.Issue, issue) && rec.Phase != PhaseDeleted {
			return sandboxOf(rec), nil
		}
	}
	listed, err := m.Cluster.Sandboxes(ctx)
	if err != nil {
		return Sandbox{}, fmt.Errorf("list the project's old Sandboxes: %w", err)
	}
	for _, s := range listed {
		if s.Kind == kind && strings.EqualFold(s.Issue, issue) {
			return s, nil
		}
	}
	return Sandbox{}, ErrNoSandbox
}

// Issue moves the old Sandbox of issue as far as it can: fence it, save its work, delete it. A
// record at PhaseSaved or later means the issue's work is on GitHub, so its next role may start in
// an actor. ErrNoSandbox is an issue with no old Sandbox and no unfinished record.
func (m *Mover) Issue(ctx context.Context, issue string) (Record, error) {
	s, err := m.find(ctx, KindIssue, issue)
	if err != nil {
		return Record{}, err
	}
	return m.IssueSandbox(ctx, s, true)
}

// SaveIssue fences the old Sandbox of issue and saves its work, and deletes nothing: the project
// release under the Sandbox runtime deletes the pod itself and then records the delete with
// Deleted. ErrNoSandbox is an issue with no Sandbox listed and no unfinished record.
func (m *Mover) SaveIssue(ctx context.Context, issue string) (Record, error) {
	s, err := m.find(ctx, KindIssue, issue)
	if err != nil {
		return Record{}, err
	}
	return m.IssueSandbox(ctx, s, false)
}

// IssueSandbox moves the issue Sandbox s: it fences s and saves its work while s is short of
// PhaseSaved, and then deletes it when del says so. The project release under the Sandbox runtime
// passes del false, deletes the pod as a release does, and records the delete with Deleted.
func (m *Mover) IssueSandbox(ctx context.Context, s Sandbox, del bool) (Record, error) {
	defer m.lock(s.UID)()
	rec, err := m.record(ctx, s)
	if err != nil {
		return rec, err
	}
	if m.plant == plantDeleteFirst && rec.Phase.Before(PhaseSaved) {
		if err := m.deleteSandbox(ctx, &rec); err != nil {
			return rec, err
		}
	}
	if rec.Phase.Before(PhaseSaved) {
		if err := m.fence(ctx, &rec); err != nil {
			return rec, err
		}
		if err := m.saveIssue(ctx, &rec); err != nil {
			return rec, err
		}
	}
	if rec.Phase == PhaseSaved && del {
		if err := m.finish(ctx, &rec); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// Deleted records that the Sandbox of rec, saved, is gone: the project release deleted it.
func (m *Mover) Deleted(ctx context.Context, rec Record) (Record, error) {
	defer m.lock(rec.SandboxUID)()
	current, found, err := m.stored(ctx, rec.SandboxUID)
	switch {
	case err != nil:
		return rec, err
	case !found:
		return rec, fmt.Errorf("no move record of %s", rec.Sandbox)
	case current.Phase == PhaseDeleted:
		return current, nil
	case current.Phase != PhaseSaved:
		return current, fmt.Errorf("the move of %s is at %s, not saved, and records no delete", rec.Sandbox, current.Phase)
	}
	next := current
	next.Phase, next.DeletedAt, next.Held = PhaseDeleted, m.now().UTC(), ""
	return current, m.write(ctx, &current, next)
}

// fence fences the Sandbox again, which is safe at any phase short of saved, and records the
// moment it read everything stopped. The fence is made again on each try, not only the first,
// since a daemon that started the Sandbox's roles again, as a boot does, undid the earlier one.
func (m *Mover) fence(ctx context.Context, rec *Record) error {
	if m.plant != plantNoFence {
		if err := m.Cluster.Fence(ctx, sandboxOf(*rec)); err != nil {
			if errors.Is(err, ErrDiskGoesWithPod) {
				return m.hold(ctx, rec, *rec, err.Error())
			}
			return fmt.Errorf("fence the old Sandbox %s: %w", rec.Sandbox, err)
		}
	}
	next := *rec
	next.Phase, next.FencedAt, next.Held = PhaseFenced, m.now().UTC(), ""
	return m.write(ctx, rec, next)
}

// CopyName is the copy pod's name for a Sandbox: one name for each, so that a pod a crash left is
// found again by it.
func CopyName(sandboxUID string) string {
	sum := sha256.Sum256([]byte(sandboxUID))
	return "legion-move-" + hex.EncodeToString(sum[:])[:16]
}

// copied is a copy of a Sandbox's disk in a directory of its own.
type copied struct {
	dir     string // holds root and archive.tar
	root    string // the unpacked copy
	archive string
	volumetar.Summary
}

// copyOut copies paths of the Sandbox's disk into a fresh directory. A copy pod an earlier try left
// is removed first.
func (m *Mover) copyOut(ctx context.Context, rec Record, paths []string) (copied, error) {
	m.copies.Lock()
	defer m.copies.Unlock()
	pod := CopyName(rec.SandboxUID)
	if gone, err := m.Cluster.RemoveCopyPod(ctx, pod); err != nil || !gone {
		return copied{}, fmt.Errorf("remove the copy pod %s that an earlier try left: gone %t: %w", pod, gone, err)
	}
	dir, err := os.MkdirTemp(m.TempDir, "legion-move-")
	if err != nil {
		return copied{}, err
	}
	c := copied{dir: dir, root: filepath.Join(dir, "root"), archive: filepath.Join(dir, "archive.tar")}
	if err := os.Mkdir(c.root, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return copied{}, err
	}
	archive, err := os.Create(c.archive)
	if err != nil {
		_ = os.RemoveAll(dir)
		return copied{}, err
	}
	reader, writer := io.Pipe()
	result := make(chan error, 1)
	go func() {
		err := m.Cluster.Copy(ctx, sandboxOf(rec), pod, paths, writer)
		_ = writer.CloseWithError(err)
		result <- err
	}()
	c.Summary, err = volumetar.Extract(io.TeeReader(reader, archive), c.root)
	_ = reader.CloseWithError(err)
	copyErr := <-result
	err = errors.Join(copyErr, err, archive.Sync(), archive.Close())
	if err != nil {
		_ = os.RemoveAll(dir)
		if errors.Is(copyErr, ErrNoDisk) {
			return copied{}, ErrNoDisk
		}
		return copied{}, fmt.Errorf("copy the old Sandbox %s's disk: %w", rec.Sandbox, err)
	}
	return c, nil
}

// SavedReports are the saved reports under a copy's roles' state homes that have no final answer,
// and the names of those it could not read, which may be such reports too.
func SavedReports(root string) ([]Report, error) {
	holds, unread, err := launcher.SavedHolds(filepath.Join(root, "scratch", "state"))
	if err != nil {
		return nil, fmt.Errorf("read the saved reports: %w", err)
	}
	var reports []Report
	for _, h := range holds {
		reports = append(reports, Report{Slot: h.Slot, Key: h.Key})
	}
	for _, name := range unread {
		reports = append(reports, Report{Slot: "", Key: name})
	}
	return reports, nil
}

// saveIssue copies the issue's disk out, records its saved reports and the newest write it holds,
// and pushes the work each working copy holds that GitHub lacks.
func (m *Mover) saveIssue(ctx context.Context, rec *Record) error {
	c, err := m.copyOut(ctx, *rec, IssuePaths)
	if errors.Is(err, ErrNoDisk) {
		next := *rec
		next.Phase, next.Work, next.Held = PhaseSaved, &Work{Outcome: OutcomeNoDisk}, ""
		return m.write(ctx, rec, next)
	}
	if err != nil {
		return err
	}
	defer os.RemoveAll(c.dir)
	next := *rec
	next.NewestWrite, next.NewestPath = c.Newest.UTC(), c.NewestPath
	if next.Reports, err = SavedReports(c.root); err != nil {
		return err
	}
	if next.WriteAfterMove() {
		return m.hold(ctx, rec, next, fmt.Sprintf("the old execution wrote %s after its fence", c.NewestPath))
	}
	work, err := m.Work.Save(ctx, c.root, rec.Issue, next.NewestWrite)
	if err != nil {
		var held *HeldError
		if errors.As(err, &held) {
			next.Work = &work
			return m.hold(ctx, rec, next, held.Why)
		}
		return fmt.Errorf("save the issue %s's work: %w", rec.Issue, err)
	}
	next.Phase, next.Work, next.Held = PhaseSaved, &work, ""
	return m.write(ctx, rec, next)
}

// finish deletes the Sandbox once every saved report on its disk has its answer.
func (m *Mover) finish(ctx context.Context, rec *Record) error {
	var unanswered []string
	for _, report := range rec.Reports {
		if !report.Answered {
			unanswered = append(unanswered, strings.TrimPrefix(report.Slot+"/"+report.Key, "/"))
		}
	}
	if len(unanswered) > 0 {
		return m.hold(ctx, rec, *rec, "saved reports with no answer from Dispatch: "+strings.Join(unanswered, ", ")+
			"; only the old pod's launcher, with its run's login, can send them")
	}
	return m.deleteSandbox(ctx, rec)
}

// deleteSandbox deletes the Sandbox and its disk and records it gone.
func (m *Mover) deleteSandbox(ctx context.Context, rec *Record) error {
	if err := m.Cluster.Delete(ctx, sandboxOf(*rec)); err != nil {
		return fmt.Errorf("delete the old Sandbox %s: %w", rec.Sandbox, err)
	}
	next := *rec
	next.Phase, next.DeletedAt, next.Held = PhaseDeleted, m.now().UTC(), ""
	return m.write(ctx, rec, next)
}

// Controller moves the controller off its old Sandbox: fence it, read its saved reports, confirm
// that the session store holds the controller's conversation, and delete it once each saved report
// has its answer. The controller actor starts fresh and continues that conversation; nothing of the
// old disk is copied into it. ErrNoSandbox is a project with no old controller Sandbox and no
// unfinished record.
func (m *Mover) Controller(ctx context.Context, session SessionConfirmer) (Record, error) {
	s, err := m.find(ctx, KindController, "")
	if err != nil {
		return Record{}, err
	}
	defer m.lock(s.UID)()
	rec, err := m.record(ctx, s)
	if err != nil {
		return rec, err
	}
	if m.plant == plantDeleteFirst && rec.Phase.Before(PhaseSaved) {
		if err := m.deleteSandbox(ctx, &rec); err != nil {
			return rec, err
		}
	}
	if rec.Phase.Before(PhaseSaved) {
		if err := m.fence(ctx, &rec); err != nil {
			return rec, err
		}
		if err := m.settleController(ctx, &rec, session); err != nil {
			return rec, err
		}
	}
	if rec.Phase == PhaseSaved {
		if err := m.finish(ctx, &rec); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// settleController reads the controller's saved reports and the newest write of its state homes,
// and confirms its conversation in the session store.
func (m *Mover) settleController(ctx context.Context, rec *Record, session SessionConfirmer) error {
	next := *rec
	c, err := m.copyOut(ctx, *rec, ControllerPaths)
	switch {
	case errors.Is(err, ErrNoDisk):
	case err != nil:
		return err
	default:
		defer os.RemoveAll(c.dir)
		next.NewestWrite, next.NewestPath = c.Newest.UTC(), c.NewestPath
		if next.Reports, err = SavedReports(c.root); err != nil {
			return err
		}
		if next.WriteAfterMove() {
			return m.hold(ctx, rec, next, fmt.Sprintf("the old execution wrote %s after its fence", c.NewestPath))
		}
	}
	id, held, err := session(ctx)
	if err != nil {
		return fmt.Errorf("read whether the session store holds the controller's conversation: %w", err)
	}
	next.Conversation = &Conversation{Session: id, Confirmed: held}
	if !held {
		return m.hold(ctx, rec, next, fmt.Sprintf("the session store does not hold the controller's conversation %q", id))
	}
	next.Phase, next.Held = PhaseSaved, ""
	return m.write(ctx, rec, next)
}

// Sweep moves every old Sandbox of the project but the controller's: the issue Sandboxes, and the
// repository cache and image probe Sandboxes, which hold no work. It answers the records and the
// errors of the Sandboxes it could not move.
func (m *Mover) Sweep(ctx context.Context) ([]Record, error) {
	listed, err := m.Cluster.Sandboxes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the project's old Sandboxes: %w", err)
	}
	var records []Record
	var errs []error
	for _, s := range listed {
		var rec Record
		var err error
		switch s.Kind {
		case KindController:
			continue
		case KindIssue:
			rec, err = m.IssueSandbox(ctx, s, true)
		case KindCache, KindProbe:
			rec, err = m.other(ctx, s)
		default:
			rec, err = m.unknown(ctx, s)
		}
		records = append(records, rec)
		errs = append(errs, err)
	}
	return records, errors.Join(errs...)
}

// other deletes a Sandbox that holds no one's work: a repository cache or an image probe.
func (m *Mover) other(ctx context.Context, s Sandbox) (Record, error) {
	defer m.lock(s.UID)()
	rec, err := m.record(ctx, s)
	if err != nil || rec.Phase == PhaseDeleted {
		return rec, err
	}
	return rec, m.deleteSandbox(ctx, &rec)
}

// unknown records a Sandbox of no kind the move knows, and keeps it: it may hold someone's work.
func (m *Mover) unknown(ctx context.Context, s Sandbox) (Record, error) {
	defer m.lock(s.UID)()
	rec, err := m.record(ctx, s)
	if err != nil {
		return rec, err
	}
	why := "the Sandbox is of no kind the move knows, and may hold work: delete it by hand once it is read"
	if rec.Held == why {
		return rec, fmt.Errorf("%w %s: %s", ErrHeld, rec.Sandbox, why)
	}
	return rec, m.hold(ctx, &rec, rec, why)
}

// Reading is the read of the project's move: each old Sandbox's record, and the Sandboxes the old
// cluster still lists.
type Reading struct {
	Records []Record
	Listed  []Sandbox
}

// Depends says why the project still depends on the Agent Sandbox runtime, or nothing.
func (r Reading) Depends() []string {
	var why []string
	for _, s := range r.Listed {
		why = append(why, fmt.Sprintf("the old cluster still lists the %s Sandbox %s", s.Kind, s.Name))
	}
	for _, rec := range r.Records {
		if rec.Phase != PhaseDeleted {
			why = append(why, fmt.Sprintf("the move of %s is at %s", rec.Sandbox, rec.Phase))
		}
	}
	return why
}

// Faults are the records that fail Record.Check, and the listed Sandboxes that no record names.
func (r Reading) Faults() []string {
	var faults []string
	for _, rec := range r.Records {
		if err := rec.Check(); err != nil {
			faults = append(faults, rec.Sandbox+": "+err.Error())
		}
	}
	for _, s := range r.Listed {
		if !slices.ContainsFunc(r.Records, func(rec Record) bool { return rec.SandboxUID == s.UID }) {
			faults = append(faults, s.Name+": listed by the old cluster, with no move record")
		}
	}
	return faults
}

// Read reads the records and the old cluster's list. A cluster that cannot be listed is an error:
// an empty list read from nowhere is no proof that no Sandbox remains.
func (m *Mover) Read(ctx context.Context) (Reading, error) {
	records, err := m.Store.ReadMoves(ctx, m.Project)
	if err != nil {
		return Reading{}, fmt.Errorf("read the move records: %w", err)
	}
	listed, err := m.Cluster.Sandboxes(ctx)
	if err != nil {
		return Reading{}, fmt.Errorf("list the project's old Sandboxes: %w", err)
	}
	return Reading{Records: records, Listed: listed}, nil
}
