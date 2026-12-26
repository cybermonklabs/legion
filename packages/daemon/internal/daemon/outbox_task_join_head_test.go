package daemon

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (rig *taskBranchRig) attestNeeds(t *testing.T, heads map[string]string, ids ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true)
	}); err != nil {
		t.Fatalf("start the run of %s under task attestations: %v", taskBranchIssue.Key, err)
	}
	rig.passAt(t, heads, ids...)
}

func (rig *taskBranchRig) passAt(t *testing.T, heads map[string]string, ids ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, id := range ids {
			if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
				return err
			}
			if err := rig.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, id, heads[id]); err != nil {
				return err
			}
			if err := rig.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, id, heads[id], nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record tasks %v as passed: %v", ids, err)
	}
}

func (rig *taskBranchRig) rawPayload(t *testing.T, id int64) string {
	t.Helper()
	var payload string
	if err := rig.pool.QueryRow(context.Background(), `select payload::text from outbox where id = $1`, id).Scan(&payload); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return payload
}

func (rig *taskBranchRig) loseFirstMergeInto(t *testing.T, branch string) {
	t.Helper()
	var mu sync.Mutex
	lost := false
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/repos/acme/widgets/merges" || lost || requestFields(t, r)["base"] != branch {
			return false
		}
		lost = true
		if made := githubtest.TookThenLost(w, r, rig.github.Handler); made != http.StatusCreated && made != http.StatusNoContent {
			t.Errorf("GitHub's merge into %s before the lost answer = %d, want it made", branch, made)
		}
		return true
	})
}

func TestARetryMergesTheJoinHeadItsRowKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attested bool
	}{
		{name: "mutable heads"},
		{name: "under task attestations", attested: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			d := rig.branch(t, "d")
			join := d + ".join"
			own := rig.github.Commit(t, d, map[string]string{"d.txt": "d\n"}, "d's own work")
			if tc.attested {
				rig.attestNeeds(t, map[string]string{"a": a, "c": c}, "a", "c")
			}
			var mu sync.Mutex
			var pushed string
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if r.Method != http.MethodPost || r.URL.Path != "/repos/acme/widgets/merges" || pushed != "" || requestFields(t, r)["base"] != d {
					return false
				}
				if made := githubtest.TookThenLost(w, r, rig.github.Handler); made != http.StatusCreated {
					t.Errorf("GitHub's merge into %s before the lost answer = %d, want 201", d, made)
				}
				var err error
				if pushed, err = rig.github.TryCommit(join, map[string]string{"pushed.txt": "pushed\n"}, "pushed to the join branch"); err != nil {
					t.Errorf("push to %s as the first attempt ends: %v", join, err)
				}
				return true
			})
			row, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue task d's row: %v", err)
			}
			if err := rig.execute(row); err == nil {
				t.Fatal("the run whose merge into d's branch lost its answer = nil, want its failure, retried")
			}
			mu.Lock()
			moved := pushed
			mu.Unlock()
			if moved == "" {
				t.Fatalf("the first run pushed nothing to %s, want it to end at the merge into %s", join, d)
			}
			first := rig.github.Head(t, d)
			parents := rig.parents(t, first)
			if len(parents) != 2 || parents[0] != own {
				t.Fatalf("d's branch after the first run stands at %s with parents %v, want %s and the join branch's head", first, parents, own)
			}
			joinHead := parents[1]
			payloads := queuedPayloadsOf[record.TaskBranch](t, rig, record.OutboxKindTaskBranch)

			if err := rig.execute(row); err != nil {
				t.Fatalf("the row's retry: %v", err)
			}

			if head := rig.github.Head(t, d); head != first {
				t.Errorf("d's branch after the retry stands at %s with parents %v, want %s, the merge GitHub made before the lost answer: the retry merged %s, pushed to %s since",
					head, rig.parents(t, head), first, moved, join)
			}
			if _, err := fixturegit.Isolated(t, t.TempDir()).Try(rig.github.Dir(), "git", "merge-base", "--is-ancestor", moved, rig.github.Head(t, d)); err == nil {
				t.Errorf("d's branch after the retry holds %s, pushed to %s after the first run's merge", moved, join)
			}
			want := map[string]string{join: joinHead, rig.branch(t, "a"): a, rig.branch(t, "c"): c}
			if tc.attested {
				want = map[string]string{join: joinHead, a: a, c: c}
			}
			if len(payloads) != 1 || !maps.Equal(payloads[0].Heads, want) {
				t.Errorf("task d's rows after the first run = %+v, want one that keeps the heads %v", payloads, want)
			}
		})
	}
}

func TestAJoinHeadKeptBeforeAnInputPassesAgainIsReadAgain(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	d := rig.branch(t, "d")
	rig.attestNeeds(t, map[string]string{"a": a, "c": c}, "a", "c")
	rig.loseFirstMergeInto(t, d)
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	if err := rig.execute(row); err == nil {
		t.Fatal("the run whose merge into d's branch lost its answer = nil, want its failure, retried")
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("send task a back to its implementer: %v", err)
	}
	a2 := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a2\n"}, "a2")
	rig.passAt(t, map[string]string{"a": a2}, "a")

	var runs []error
	for range 3 {
		err := rig.execute(row)
		runs = append(runs, err)
		if err == nil {
			break
		}
	}

	if last := runs[len(runs)-1]; last != nil {
		t.Fatalf("the row's runs after a passed again at %s = %v, want the join to end", a2, runs)
	}
	head := rig.github.Head(t, d)
	if _, err := fixturegit.Isolated(t, t.TempDir()).Try(rig.github.Dir(), "git", "merge-base", "--is-ancestor", a2, head); err != nil {
		t.Fatalf("d's branch %s after the join lacks %s, the commit a passed again at", head, a2)
	}
}

func TestANeedHeadThatIsNoCommitIDKeepsNoJoinHead(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	d := rig.branch(t, "d")
	rig.attestNeeds(t, map[string]string{"a": a, "c": rig.branch(t, "c")}, "a", "c")
	rig.loseFirstMergeInto(t, d)
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	if err := rig.execute(row); err == nil {
		t.Fatal("the run whose merge into d's branch lost its answer = nil, want its failure, retried")
	}
	if payload := rig.rawPayload(t, row); strings.Contains(payload, `"heads"`) {
		t.Errorf("d's row after its failed run = %s, want it to keep no head: c's head is no full commit id", payload)
	}

	if err := rig.execute(row); err != nil {
		t.Fatalf("the row's retry: %v", err)
	}
}

func TestASupersededRowKeepsNoJoinHead(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	d := rig.branch(t, "d")
	rig.loseFirstMergeInto(t, d)
	r1, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue R1: %v", err)
	}
	if err := rig.execute(r1); err == nil {
		t.Fatal("R1, whose merge into d's branch lost its answer = nil, want its failure")
	}
	joinHead := rig.github.Head(t, d+".join")
	if kept := rig.rawPayload(t, r1); !strings.Contains(kept, `"`+d+`.join": "`+joinHead+`"`) {
		t.Fatalf("R1 after its failed run = %s, want it to keep the join branch's head %s under %s.join before R2 is queued", kept, joinHead, d)
	}

	if _, err := rig.queue("d"); err != nil {
		t.Fatalf("queue R2: %v", err)
	}

	if payload := rig.rawPayload(t, r1); strings.Contains(payload, joinHead) || strings.Contains(payload, `"heads"`) {
		t.Errorf("R1 once R2 is queued = %s, want neither the heads nor the join branch's head %s", payload, joinHead)
	}
}

func TestAJoinBranchGoneBeforeItsHeadIsReadIsMadeAgain(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	d := rig.branch(t, "d")
	join := d + ".join"
	git := fixturegit.Isolated(t, t.TempDir())
	var mu sync.Mutex
	deleted := false
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/git/ref/heads/"+join || deleted {
			return false
		}
		deleted = true
		if _, err := git.Try(rig.github.Dir(), "git", "update-ref", "-d", "refs/heads/"+join); err != nil {
			t.Errorf("delete %s at the read of its head: %v", join, err)
		}
		return false
	})
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}

	err = rig.execute(row)

	if err == nil || strings.Contains(err.Error(), taskJoinToldPrefix) {
		t.Fatalf("the run that read no join branch = %v, want a failure the row tries again, no wait for a need's branch", err)
	}
	if err := rig.execute(row); err != nil {
		t.Fatalf("the row's next run: %v", err)
	}
	head := rig.github.Head(t, d)
	for need, commit := range map[string]string{"a": a, "c": c} {
		if _, err := git.Try(rig.github.Dir(), "git", "merge-base", "--is-ancestor", commit, head); err != nil {
			t.Errorf("d's branch %s after the next run lacks task %s's head %s", head, need, commit)
		}
	}
}

func TestAJoinHeadThatIsNoCommitIDIsNeitherKeptNorSent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(head string) string
	}{
		{name: "upper case", answer: strings.ToUpper},
		{name: "short", answer: func(head string) string { return head[:7] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			d := rig.branch(t, "d")
			join := d + ".join"
			readJoin := "/repos/acme/widgets/git/ref/heads/" + join
			var mu sync.Mutex
			faulty := true
			var writesAfterRead []string
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if !faulty && r.Method != http.MethodGet {
					writesAfterRead = append(writesAfterRead, r.Method+" "+r.URL.Path)
				}
				if !faulty || r.Method != http.MethodGet || r.URL.Path != readJoin {
					return false
				}
				head, err := rig.github.TryHead(join)
				if err != nil || len(head) < 7 {
					t.Errorf("read %s: %q, %v", join, head, err)
					return false
				}
				faulty = false
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ref":"refs/heads/` + join + `","object":{"type":"commit","sha":"` + tc.answer(head) + `"}}`))
				return true
			})
			row, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue task d's row: %v", err)
			}

			err = rig.execute(row)

			if err == nil {
				t.Fatalf("the run that read the join branch's head %s = nil, want its failure", tc.name)
			}
			mu.Lock()
			sent := slices.Clone(writesAfterRead)
			mu.Unlock()
			if len(sent) != 0 {
				t.Errorf("the run sent %v to GitHub after it read the join branch's head %s, want nothing", sent, tc.name)
			}
			if head, err := rig.github.TryHead(d); err != nil || head != "" {
				t.Errorf("d's branch after the refused join head = %q (%v), want none made", head, err)
			}
			payloads := queuedPayloadsOf[record.TaskBranch](t, rig, record.OutboxKindTaskBranch)
			if len(payloads) != 1 || payloads[0].Heads[join] != "" {
				t.Errorf("task d's rows after the refused join head = %+v, want one that keeps no head of %s", payloads, join)
			}
			if err := rig.execute(row); err != nil {
				t.Fatalf("the row's next run: %v", err)
			}
			if head := rig.github.Head(t, d); !slices.Equal(rig.parents(t, head), []string{a, c}) {
				t.Errorf("d's branch after the row's next run has parents %v, want task a's head %s and task c's head %s", rig.parents(t, head), a, c)
			}
		})
	}
}
