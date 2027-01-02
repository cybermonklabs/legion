package sandboxmove

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

// memStore is a Store in memory that compares and sets as the store's table does.
type memStore struct {
	mu      sync.Mutex
	records map[string]Record
	// failTo fails the next write of a record to that phase once, after the act before it ran, as
	// a daemon that stops between an act and its record does.
	failTo Phase
}

func (s *memStore) ReadMoves(_ context.Context, project string) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, r := range s.records {
		if r.Project == project {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Record) int { return strings.Compare(a.Sandbox, b.Sandbox) })
	return out, nil
}

func (s *memStore) WriteMove(_ context.Context, rec Record, from Phase) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = map[string]Record{}
	}
	current, found := s.records[rec.SandboxUID]
	switch {
	case from == "" && found, from != "" && (!found || current.Phase != from):
		return fmt.Errorf("%w: %s", ErrMoveChanged, rec.Sandbox)
	case s.failTo != "" && rec.Phase == s.failTo && from != rec.Phase:
		s.failTo = ""
		return errors.New("the daemon stopped before it recorded the act")
	}
	s.records[rec.SandboxUID] = rec
	return nil
}

func (s *memStore) phase(uid string) Phase {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[uid].Phase
}

// fakeSandbox is an old Sandbox whose disk is a directory.
type fakeSandbox struct {
	Sandbox
	disk    string
	fenced  bool
	deleted bool
	// writes says the pod writes a file while it is not fenced, as a role that still runs does.
	writes bool
}

// fakeCluster is an old cluster of Sandboxes whose disks are directories.
type fakeCluster struct {
	t       *testing.T
	store   *memStore
	mu      sync.Mutex
	boxes   []*fakeSandbox
	events  []string
	deletes int
	// early is set when a Sandbox was deleted before its record was saved.
	early []string
	// paths are the paths each copy read, in order.
	paths [][]string
}

func (c *fakeCluster) box(uid string) *fakeSandbox {
	for _, b := range c.boxes {
		if b.UID == uid {
			return b
		}
	}
	return nil
}

func (c *fakeCluster) event(e string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *fakeCluster) Sandboxes(context.Context) ([]Sandbox, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Sandbox
	for _, b := range c.boxes {
		if !b.deleted {
			out = append(out, b.Sandbox)
		}
	}
	return out, nil
}

func (c *fakeCluster) Fence(_ context.Context, s Sandbox) error {
	c.event("fence " + s.Name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.box(s.UID); b != nil {
		b.fenced = true
	}
	return nil
}

func (c *fakeCluster) Copy(_ context.Context, s Sandbox, pod string, paths []string, out io.Writer) error {
	c.event("copy " + s.Name)
	c.mu.Lock()
	b := c.box(s.UID)
	c.paths = append(c.paths, slices.Clone(paths))
	c.mu.Unlock()
	if b == nil || b.deleted {
		return ErrNoDisk
	}
	if b.writes && !b.fenced {
		// A role that still runs writes while the copy reads, after the moment the move recorded.
		late := filepath.Join(b.disk, "workspaces", "late.txt")
		if err := os.MkdirAll(filepath.Dir(late), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(late, []byte("late"), 0o644); err != nil {
			return err
		}
		future := time.Now().Add(time.Minute)
		if err := os.Chtimes(late, future, future); err != nil {
			return err
		}
	}
	return tarDisk(b.disk, paths, out)
}

func (c *fakeCluster) RemoveCopyPod(context.Context, string) (bool, error) { return true, nil }

func (c *fakeCluster) Delete(_ context.Context, s Sandbox) error {
	c.event("delete " + s.Name)
	if p := c.store.phase(s.UID); p != PhaseSaved && p != PhaseDeleted {
		c.early = append(c.early, s.Name+" at "+string(p))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deletes++
	if b := c.box(s.UID); b != nil && !b.deleted {
		b.deleted = true
		return os.RemoveAll(b.disk)
	}
	return nil
}

// tarDisk writes paths of disk as tar does from /legion: each entry named from the disk's root.
func tarDisk(disk string, paths []string, out io.Writer) error {
	w := tar.NewWriter(out)
	for _, p := range paths {
		start := filepath.Join(disk, p)
		if _, err := os.Lstat(start); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(disk, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			link := ""
			if info.Mode()&fs.ModeSymlink != 0 {
				if link, err = os.Readlink(path); err != nil {
					return err
				}
			}
			header, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(rel)
			if info.IsDir() {
				header.Name += "/"
			}
			if err := w.WriteHeader(header); err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				f, err := os.Open(path)
				if err != nil {
					return err
				}
				defer f.Close()
				_, err = io.Copy(w, f)
				return err
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return w.Close()
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME="+dir,
		"GIT_AUTHOR_NAME=role", "GIT_AUTHOR_EMAIL=role@invalid", "GIT_COMMITTER_NAME=role", "GIT_COMMITTER_EMAIL=role@invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// issueWorld is a GitHub repository and an issue disk whose working copy holds a commit GitHub
// lacks and an edit no commit holds.
type issueWorld struct {
	github   string // the bare repository that stands in for GitHub
	disk     string
	unpushed string // the commit only the disk holds
	base     string // legion/INFRA-12 on GitHub before the move
}

func newIssueWorld(t *testing.T) issueWorld {
	t.Helper()
	top := t.TempDir()
	w := issueWorld{github: filepath.Join(top, "github", "acme", "widgets.git"), disk: filepath.Join(top, "disk")}
	if err := os.MkdirAll(w.github, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, w.github, "init", "-q", "--bare", "-b", "main")
	git(t, w.github, "config", "core.logAllRefUpdates", "always")
	seed := filepath.Join(top, "seed")
	git(t, top, "init", "-q", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("widgets\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "README")
	git(t, seed, "commit", "-q", "-m", "first")
	git(t, seed, "push", "-q", w.github, "main", "main:legion/INFRA-12")
	w.base = git(t, seed, "rev-parse", "HEAD")

	clone := filepath.Join(w.disk, "repos", "github.com", "acme", "widgets")
	git(t, top, "clone", "-q", w.github, clone)
	copyDir := filepath.Join(w.disk, "workspaces", "acme", "widgets", "infra-12")
	git(t, clone, "worktree", "add", "-q", "--detach", copyDir, w.base)
	if err := os.WriteFile(filepath.Join(copyDir, "feature.go"), []byte("package widgets\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, copyDir, "add", "feature.go")
	git(t, copyDir, "commit", "-q", "-m", "the role's unpushed commit")
	w.unpushed = git(t, copyDir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(copyDir, "README"), []byte("widgets, edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A role's own configuration on the disk must not run: a hook that would leave a mark.
	hooks := filepath.Join(clone, ".git", "hooks")
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\ntouch "+filepath.Join(top, "hook-ran")+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Everything on the disk was written before the move.
	old := time.Now().Add(-time.Hour)
	_ = filepath.WalkDir(w.disk, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chtimes(path, old, old)
		}
		return nil
	})
	return w
}

func (w issueWorld) saver() GitSaver {
	return GitSaver{Remote: func(repository string) string {
		return filepath.Join(filepath.Dir(filepath.Dir(w.github)), repository+".git")
	}}
}

// contains says whether GitHub's legion/INFRA-12 holds commit.
func (w issueWorld) contains(t *testing.T, commit string) bool {
	t.Helper()
	cmd := exec.Command("git", "merge-base", "--is-ancestor", commit, "refs/heads/legion/INFRA-12")
	cmd.Dir = w.github
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	return cmd.Run() == nil
}

// pushes counts the updates of legion/INFRA-12 on GitHub since it was made.
func (w issueWorld) pushes(t *testing.T) int {
	t.Helper()
	out := git(t, w.github, "reflog", "show", "--format=%H", "refs/heads/legion/INFRA-12")
	return len(strings.Fields(out)) - 1
}

func newMover(store *memStore, cluster *fakeCluster, saver WorkSaver) *Mover {
	return &Mover{Project: "INFRA", Store: store, Cluster: cluster, Work: saver, Poll: time.Millisecond}
}

func issueCluster(t *testing.T, store *memStore, disk string) *fakeCluster {
	return &fakeCluster{t: t, store: store, boxes: []*fakeSandbox{{
		Sandbox: Sandbox{Name: "legion-infra-infra-12", UID: "uid-12", Kind: KindIssue, Issue: "INFRA-12", Claim: "issue-legion-infra-infra-12", PodUID: "pod-12"},
		disk:    disk,
	}}}
}

func read(t *testing.T, m *Mover) Reading {
	t.Helper()
	r, err := m.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTheMoveRescuesAnIssuesUnpushedWorkBeforeItDeletesTheSandbox(t *testing.T) {
	w := newIssueWorld(t)
	store := &memStore{}
	cluster := issueCluster(t, store, w.disk)
	m := newMover(store, cluster, w.saver())
	rec, err := m.Issue(context.Background(), "INFRA-12")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Phase != PhaseDeleted || rec.Work == nil || rec.Work.Outcome != OutcomeRescued {
		t.Fatalf("record %+v, want deleted and rescued", rec)
	}
	if !w.contains(t, w.unpushed) {
		t.Fatal("GitHub's legion/INFRA-12 lacks the role's unpushed commit")
	}
	readme := git(t, w.github, "show", "refs/heads/legion/INFRA-12:README")
	if readme != "widgets, edited" {
		t.Fatalf("GitHub's README is %q, want the edit no commit held", readme)
	}
	if head := git(t, w.github, "rev-parse", "refs/heads/legion/INFRA-12"); rec.Work.Copies[0].Head != head || rec.Work.Copies[0].Pushed != head {
		t.Fatalf("the record names %+v, and GitHub's head is %s", rec.Work.Copies[0], head)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.disk), "hook-ran")); err == nil {
		t.Fatal("a hook the role left on the disk ran")
	}
	if want := []string{"fence legion-infra-infra-12", "copy legion-infra-infra-12", "delete legion-infra-infra-12"}; !slices.Equal(cluster.events, want) {
		t.Fatalf("events %v, want %v", cluster.events, want)
	}
	reading := read(t, m)
	if faults, depends := reading.Faults(), reading.Depends(); len(faults) != 0 || len(depends) != 0 {
		t.Fatalf("faults %v, depends %v, want none", faults, depends)
	}
}

// Negative control 1 of v-cutover: a move that deletes the Sandbox before its work is confirmed on
// GitHub loses the commit, and the read of the move reports the delete.
func TestNegativeControlADeleteBeforeTheSaveLosesTheCommitAndTheReadFails(t *testing.T) {
	w := newIssueWorld(t)
	store := &memStore{}
	cluster := issueCluster(t, store, w.disk)
	m := newMover(store, cluster, w.saver())
	m.plant = plantDeleteFirst
	_, _ = m.Issue(context.Background(), "INFRA-12")
	if w.contains(t, w.unpushed) {
		t.Fatal("the plant did not lose the commit: GitHub holds it")
	}
	faults := read(t, m).Faults()
	if !slices.ContainsFunc(faults, func(f string) bool { return strings.Contains(f, "deleted with no push or rescue record") }) {
		t.Fatalf("faults %v, want the delete with no push or rescue record", faults)
	}
	if len(cluster.early) == 0 {
		t.Fatal("the fake cluster saw no delete before the save")
	}
}

// Negative control 2 of v-cutover: a move with no fence copies while the old pod still writes, and
// the read sees a write after the fence's recorded time.
func TestNegativeControlNoFenceLetsTheOldPodWriteAfterTheMoveAndTheReadFails(t *testing.T) {
	for _, plant := range []bool{false, true} {
		t.Run(fmt.Sprintf("plant=%t", plant), func(t *testing.T) {
			w := newIssueWorld(t)
			store := &memStore{}
			cluster := issueCluster(t, store, w.disk)
			cluster.boxes[0].writes = true
			m := newMover(store, cluster, w.saver())
			if plant {
				m.plant = plantNoFence
			}
			rec, err := m.Issue(context.Background(), "INFRA-12")
			faults := read(t, m).Faults()
			wrote := slices.ContainsFunc(faults, func(f string) bool { return strings.Contains(f, "wrote workspaces/late.txt") })
			switch {
			case !plant && (err != nil || rec.Phase != PhaseDeleted || len(faults) != 0):
				t.Fatalf("with the fence: %v, record %+v, faults %v", err, rec, faults)
			case plant && (!errors.Is(err, ErrHeld) || rec.Phase != PhaseFenced || !wrote):
				t.Fatalf("with no fence: %v, record %+v, faults %v; want a hold and the late write", err, rec, faults)
			}
		})
	}
}

// controllerWorld is a project whose controller's old disk holds notes outside the roles' state
// homes and, with saved set, one saved report with no answer under them.
func controllerWorld(t *testing.T, saved bool) (*memStore, *fakeCluster, string) {
	t.Helper()
	disk := t.TempDir()
	files := map[string][]byte{filepath.Join("scratch", "data", "notes.md"): []byte("the controller's notes\n")}
	if saved {
		data, err := json.Marshal(launcherwire.SavedReport{Key: "k1", Method: "PUT", Path: "/api/v2/issues/INFRA-12/runs/a1/reports", Body: "{}",
			Issue: "INFRA-12", Attempt: "a1", Launch: 1, BindingID: "b1", Session: "s-controller", SavedAt: time.Now().Add(-2 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Join("scratch", "state", "controller", "agent", "saved", "k1.json")] = data
	}
	old := time.Now().Add(-time.Hour)
	for rel, data := range files {
		path := filepath.Join(disk, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		for p := path; p != filepath.Dir(disk); p = filepath.Dir(p) {
			_ = os.Chtimes(p, old, old)
		}
	}
	store := &memStore{}
	cluster := &fakeCluster{t: t, store: store, boxes: []*fakeSandbox{{
		Sandbox: Sandbox{Name: "legion-infra-controller", UID: "uid-c", Kind: KindController, Claim: "issue-legion-infra-controller", PodUID: "pod-c"},
		disk:    disk,
	}}}
	return store, cluster, disk
}

func heldSession(context.Context) (string, bool, error) { return "s-controller", true, nil }

// The controller actor starts fresh and continues its conversation from the session store, so the
// move reads only the roles' state homes, for saved reports, and copies nothing into the actor.
func TestTheControllersMoveConfirmsItsConversationReadsOnlyItsStateHomesAndDeletesTheSandbox(t *testing.T) {
	store, cluster, _ := controllerWorld(t, false)
	m := newMover(store, cluster, nil)
	rec, err := m.Controller(context.Background(), heldSession)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Phase != PhaseDeleted || rec.Conversation == nil || rec.Conversation.Session != "s-controller" || !rec.Conversation.Confirmed {
		t.Fatalf("record %+v, conversation %+v", rec, rec.Conversation)
	}
	if !slices.EqualFunc(cluster.paths, [][]string{{"scratch/state"}}, slices.Equal) {
		t.Fatalf("the move read %q of the old disk, want only scratch/state", cluster.paths)
	}
	if faults := read(t, m).Faults(); len(faults) != 0 {
		t.Fatalf("faults %v", faults)
	}
}

func TestTheControllersMoveHoldsWhileTheSessionStoreLacksItsConversation(t *testing.T) {
	store, cluster, _ := controllerWorld(t, false)
	m := newMover(store, cluster, nil)
	rec, err := m.Controller(context.Background(), func(context.Context) (string, bool, error) { return "s-controller", false, nil })
	if !errors.Is(err, ErrHeld) || cluster.deletes != 0 || rec.Phase != PhaseFenced || !strings.Contains(rec.Held, "s-controller") {
		t.Fatalf("err %v, record %+v and %d deletes, want a hold at fenced naming the session and none", err, rec, cluster.deletes)
	}
}

// Negative control 3 of v-cutover: only the old pod's launcher can send a saved report, so a move
// that deletes the controller's Sandbox before it reads the disk and confirms the conversation
// loses the report, and the read reports the delete. With no plant the move holds and keeps it.
func TestNegativeControlTheControllerDeletedBeforeItsMoveLosesItsSavedReportAndTheReadFails(t *testing.T) {
	report := filepath.Join("scratch", "state", "controller", "agent", "saved", "k1.json")
	for _, plant := range []bool{false, true} {
		t.Run(fmt.Sprintf("plant=%t", plant), func(t *testing.T) {
			store, cluster, disk := controllerWorld(t, true)
			m := newMover(store, cluster, nil)
			if plant {
				m.plant = plantDeleteFirst
			}
			rec, err := m.Controller(context.Background(), heldSession)
			_, statErr := os.Stat(filepath.Join(disk, report))
			faults := read(t, m).Faults()
			lost := slices.ContainsFunc(faults, func(f string) bool {
				return strings.Contains(f, "deleted with no confirmed conversation in the session store")
			})
			switch {
			case !plant && (!errors.Is(err, ErrHeld) || rec.Phase != PhaseSaved || cluster.deletes != 0 || statErr != nil || !strings.Contains(rec.Held, "controller/k1")):
				t.Fatalf("with no plant: %v, record %+v, %d deletes, the report %v; want a hold at saved naming controller/k1", err, rec, cluster.deletes, statErr)
			case plant && (!errors.Is(statErr, fs.ErrNotExist) || !lost):
				t.Fatalf("with the plant: the report %v, faults %v; want the report gone and the delete reported", statErr, faults)
			}
		})
	}
}

var errRestart = errors.New("the daemon restarted")

// A daemon that restarts after any recorded phase takes the Sandbox up again at that phase: the
// work reaches GitHub in one push, and no delete comes before the save is recorded.
func TestTheMoveResumesAfterARestartAtEachPhaseWithOnePushAndNoEarlyDelete(t *testing.T) {
	for _, at := range []Phase{PhaseListed, PhaseFenced, PhaseSaved, PhaseDeleted} {
		t.Run(string(at), func(t *testing.T) {
			w := newIssueWorld(t)
			store := &memStore{}
			cluster := issueCluster(t, store, w.disk)
			first := newMover(store, cluster, w.saver())
			stopped := false
			first.after = func(r Record) error {
				if r.Phase == at && !stopped {
					stopped = true
					return errRestart
				}
				return nil
			}
			if _, err := first.Issue(context.Background(), "INFRA-12"); !errors.Is(err, errRestart) {
				if at != PhaseListed || err != nil {
					t.Fatalf("the first boot: %v", err)
				}
			}
			second := newMover(store, cluster, w.saver())
			rec, err := second.Issue(context.Background(), "INFRA-12")
			if at == PhaseDeleted && errors.Is(err, ErrNoSandbox) {
				rec, err = store.records["uid-12"], nil
			}
			if err != nil {
				t.Fatalf("the second boot: %v", err)
			}
			if rec.Phase != PhaseDeleted || !w.contains(t, w.unpushed) || w.pushes(t) != 1 || len(cluster.early) != 0 {
				t.Fatalf("record at %s, GitHub holds the commit %t, %d pushes, early deletes %v",
					rec.Phase, w.contains(t, w.unpushed), w.pushes(t), cluster.early)
			}
		})
	}
}

// A daemon that stops in the middle of an act, after the act and before its record, does the act
// again safely: a push made again pushes nothing new, and a delete made again finds nothing.
func TestTheMoveResumesAfterAStopBetweenAnActAndItsRecord(t *testing.T) {
	for _, at := range []Phase{PhaseFenced, PhaseSaved, PhaseDeleted} {
		t.Run(string(at), func(t *testing.T) {
			w := newIssueWorld(t)
			store := &memStore{failTo: at}
			cluster := issueCluster(t, store, w.disk)
			if _, err := newMover(store, cluster, w.saver()).Issue(context.Background(), "INFRA-12"); err == nil {
				t.Fatal("the planted stop did not stop the first boot")
			}
			rec, err := newMover(store, cluster, w.saver()).IssueSandbox(context.Background(), cluster.boxes[0].Sandbox, true)
			if err != nil {
				t.Fatalf("the second boot: %v", err)
			}
			if rec.Phase != PhaseDeleted || !w.contains(t, w.unpushed) || w.pushes(t) != 1 || len(cluster.early) != 0 {
				t.Fatalf("record at %s, %d pushes, early deletes %v", rec.Phase, w.pushes(t), cluster.early)
			}
		})
	}
}

func TestASavedReportWithNoAnswerHoldsTheDelete(t *testing.T) {
	w := newIssueWorld(t)
	saved := filepath.Join(w.disk, "scratch", "state", "implementer", "agent", "saved")
	if err := os.MkdirAll(saved, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(launcherwire.SavedReport{Key: "k1", Method: "PUT", Path: "/api/v2/issues/INFRA-12/runs/a1/reports", Body: "{}",
		Issue: "INFRA-12", Attempt: "a1", Launch: 1, BindingID: "b1", Session: "s1", SavedAt: time.Now().Add(-2 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saved, "k1.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for p := saved; p != w.disk; p = filepath.Dir(p) {
		_ = os.Chtimes(p, old, old)
	}
	_ = os.Chtimes(filepath.Join(saved, "k1.json"), old, old)
	store := &memStore{}
	cluster := issueCluster(t, store, w.disk)
	m := newMover(store, cluster, w.saver())
	rec, err := m.Issue(context.Background(), "INFRA-12")
	if !errors.Is(err, ErrHeld) || rec.Phase != PhaseSaved || cluster.deletes != 0 || !strings.Contains(rec.Held, "implementer/k1") {
		t.Fatalf("err %v, record %+v, %d deletes; want a hold at saved naming the report", err, rec, cluster.deletes)
	}
	if !w.contains(t, w.unpushed) {
		t.Fatal("the held Sandbox's work did not reach GitHub")
	}
}

// The project release under the Sandbox runtime saves an issue's work and deletes nothing itself:
// the release deletes the pod, and the move records that delete after it. A record of a delete
// that no save preceded is refused.
func TestTheReleaseSavesAnIssuesWorkDeletesNothingAndRecordsItsOwnDeleteAfter(t *testing.T) {
	w := newIssueWorld(t)
	store := &memStore{}
	cluster := issueCluster(t, store, w.disk)
	m := newMover(store, cluster, w.saver())
	if _, err := m.Deleted(context.Background(), Record{SandboxUID: cluster.boxes[0].UID, Sandbox: cluster.boxes[0].Name}); err == nil {
		t.Fatal("Deleted recorded a delete of a Sandbox with no move record")
	}
	rec, err := m.SaveIssue(context.Background(), "INFRA-12")
	if err != nil || rec.Phase != PhaseSaved || cluster.deletes != 0 || rec.Work == nil || rec.Work.Outcome == OutcomeNothing {
		t.Fatalf("SaveIssue = %+v, %v, with %d deletes; want the work saved and no delete", rec, err, cluster.deletes)
	}
	if !w.contains(t, w.unpushed) {
		t.Fatal("the saved issue's work did not reach GitHub")
	}
	if err := cluster.Delete(context.Background(), cluster.boxes[0].Sandbox); err != nil {
		t.Fatal(err)
	}
	if rec, err = m.Deleted(context.Background(), rec); err != nil || rec.Phase != PhaseDeleted || rec.DeletedAt.IsZero() {
		t.Fatalf("Deleted = %+v, %v; want the record it wrote, at deleted with its time", rec, err)
	}
	if again, err := m.Deleted(context.Background(), rec); err != nil || again.Phase != PhaseDeleted || !again.DeletedAt.Equal(rec.DeletedAt) {
		t.Fatalf("a second Deleted = %+v, %v; want the record as the first wrote it", again, err)
	}
	reading := read(t, m)
	if faults := reading.Faults(); len(faults) != 0 || len(cluster.early) != 0 {
		t.Fatalf("faults %v and early deletes %v after the release's delete", faults, cluster.early)
	}
	if _, err := m.SaveIssue(context.Background(), "INFRA-12"); !errors.Is(err, ErrNoSandbox) {
		t.Fatalf("SaveIssue after the delete = %v, want ErrNoSandbox", err)
	}
}

func TestAnEphemeralDiskWithARunningPodHoldsAndOneWithNoPodHasNothingToSave(t *testing.T) {
	store := &memStore{}
	cluster := &fakeCluster{t: t, store: store}
	m := newMover(store, cluster, GitSaver{})
	gone := Sandbox{Name: "legion-infra-infra-13", UID: "uid-13", Kind: KindIssue, Issue: "INFRA-13"}
	cluster.boxes = []*fakeSandbox{{Sandbox: gone, deleted: false, disk: filepath.Join(t.TempDir(), "none")}}
	cluster.boxes[0].deleted = false
	// The fake copies a disk that does not exist as an empty stream; an empty disk has no working copy.
	rec, err := m.Issue(context.Background(), "INFRA-13")
	if err != nil || rec.Phase != PhaseDeleted || rec.Work.Outcome != OutcomeNothing {
		t.Fatalf("err %v, record %+v", err, rec)
	}
}

func TestAnUnknownSandboxIsKept(t *testing.T) {
	store := &memStore{}
	cluster := &fakeCluster{t: t, store: store, boxes: []*fakeSandbox{{Sandbox: Sandbox{Name: "legion-infra-odd", UID: "uid-odd", Kind: KindUnknown}, disk: t.TempDir()}}}
	m := newMover(store, cluster, nil)
	if _, err := m.Sweep(context.Background()); !errors.Is(err, ErrHeld) || cluster.deletes != 0 {
		t.Fatalf("err %v and %d deletes, want the Sandbox kept", err, cluster.deletes)
	}
}
