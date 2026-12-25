package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var lookIDForm = regexp.MustCompile(`^[A-Z2-7]{26}$`)

func repairOpenChecks(t *testing.T, pool *pgxpool.Pool, engine *Engine) (looks, generations int) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		looks, generations, err = engine.RepairOpenChecks(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("repair the open checks at the boot: %v", err)
	}
	return looks, generations
}

func putProductionCheck(t *testing.T, pool *pgxpool.Pool, check record.ProductionCheck) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(t.Context(), tx, check) })
}

func putLookBootCheckRead(t *testing.T, pool *pgxpool.Pool, issue record.Issue, failure string, checks []dispatch.CheckBlock) {
	t.Helper()
	putLookBootCheckAnswer(t, pool, issue, failure, answerOf(issue.Key, nil, checks...))
}

func putLookBootCheckAnswer(t *testing.T, pool *pgxpool.Pool, issue record.Issue, failure string, answer record.CheckReadAnswer) {
	t.Helper()
	read := record.CheckRead{Issue: issue.Key, Generation: issue.Generation, ReadAt: lookBootWoken, Failure: failure, RecordedAt: lookBootWoken}
	if failure == "" {
		encoded, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		read.Answer = encoded
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutCheckRead(t.Context(), tx, read)
		return err
	})
}

var (
	lookBootOpened = checkOpened
	lookBootWoken  = checkOpened.Add(26 * time.Hour)
)

func lookBootRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
}

func lookBootChild() record.Issue {
	parent := "LEGION-208"
	return record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "child", Parent: &parent, Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 2}
}

func lookBootCheck() record.ProductionCheck {
	opened, woken := lookBootOpened, lookBootWoken
	return record.ProductionCheck{Issue: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(checkBound), Looks: 2, LookOpen: true, LookWakeAt: &woken,
		LastWakeKind: wakeNamed, LastWakeDetail: "production does not carry merge-43 yet", LastWakeAt: &woken, OpenedGeneration: 3}
}

const lookBootOlderTask = "Production check of LEGION-209: child.\nRepository sjawhar/legion, pull request #43, merge commit merge-43. " +
	"Look 2, woken by the wake named at the last look — production does not carry merge-43 yet.\n" +
	"Do what the deployment instructions say to reach production and read whether production carries the merge. " +
	"Then report with the legion tool's handoff_complete and a verdict, committing nothing."

const lookBootOwnID = "OWNLOOKIDOFLOOKTWOABCDEFGH"

func lookBootOwnIDOf(c record.ProductionCheck) record.ProductionCheck {
	c.LookID, c.LookIDLook, c.LookIDOpenedAt = lookBootOwnID, 2, c.OpenedAt
	return c
}

func lookBootRunsAgain(c record.Issue) record.Issue {
	c.Phase, c.Status, c.DispatchStatus, c.Generation, c.LastDispatchSeq = phase.Admitted, "todo", "todo", 4, 3
	return c
}

type lookBootTask struct {
	look     int
	replaced bool
	id       string
}

func (task lookBootTask) openedAt(check record.ProductionCheck) *time.Time {
	if task.look <= 0 {
		return nil
	}
	at := check.OpenedAt
	if task.replaced {
		at = at.Add(-24 * time.Hour)
	}
	return &at
}

func seedLookBootTask(t *testing.T, pool *pgxpool.Pool, issue record.Issue, check record.ProductionCheck, task lookBootTask) {
	t.Helper()
	seedLookBootTaskOn(t, pool, issue, check, task, seedPhaseWorker(t, pool, issue.Key, check.Role, ""))
}

func seedLookBootTaskOn(t *testing.T, pool *pgxpool.Pool, issue record.Issue, check record.ProductionCheck, task lookBootTask, token claim.Token) {
	t.Helper()
	working, text := "", "Production check of LEGION-209: the text of a look."
	if task.look <= 0 {
		working, text = string(phase.Testing), "Test the branch."
	}
	if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		check_look, check_opened_at, look_id, queued_at) values ($1, 'outbox:57', $2, $3, $4, $5, $6, nullif($7, ''), now())`,
		string(token), text, working, int64(issue.Generation), task.look, task.openedAt(check), task.id); err != nil {
		t.Fatalf("seed the %s's pending task on %s: %v", check.Role, token, err)
	}
}

func queueLookBootStart(t *testing.T, rig checkRig, issue record.Issue, check record.ProductionCheck, task lookBootTask) {
	t.Helper()
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Generation: issue.Generation - 1,
		CheckLook: task.look, LookID: task.id, Task: "Production check of LEGION-209: the text of a look."}
	if opened := task.openedAt(check); opened != nil {
		start.CheckOpenedAt = *opened
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return rig.engine.enqueueAt(t.Context(), tx, issue.Key, start, lookBootWoken) })
}

func TestTheBootGivesEachOpenLookWithoutItsOwnIDAnIDAndATask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		child        func(record.Issue) record.Issue
		check        func(record.ProductionCheck) record.ProductionCheck
		older        string
		pending      *lookBootTask
		wrongPending bool
		queued       *lookBootTask
		reissues     bool
		says         []string
		read, listed []dispatch.CheckBlock
		failure      string
	}{
		{name: "no id", reissues: true, says: []string{"Look 2, woken by the wake named at the last look — production does not carry merge-43 yet."}},
		{name: "no id, with a stored read of the issue's checks", reissues: true,
			read: []dispatch.CheckBlock{
				{BlockID: "c-after", ArtifactID: "verification", When: dispatch.CheckAfterMerge},
				{BlockID: "c-before", ArtifactID: "verification", When: dispatch.CheckBeforeMerge},
				{BlockID: "c-after-ci", ArtifactID: "verification", When: dispatch.CheckAfterMerge, CICheck: "deploy"},
			},
			listed: []dispatch.CheckBlock{{BlockID: "c-after", ArtifactID: "verification", When: dispatch.CheckAfterMerge}},
			says:   []string{"\nCheck c-after, when after_merge: record its result at "}},
		{name: "no id, with a stored read of the issue's checks that failed", reissues: true, failure: "502 BAD_GATEWAY"},
		{name: "no id, with a stored read whose checks are each before_merge or CI's", reissues: true,
			read: []dispatch.CheckBlock{
				{BlockID: "c-before", ArtifactID: "verification", When: dispatch.CheckBeforeMerge},
				{BlockID: "c-after-ci", ArtifactID: "verification", When: dispatch.CheckAfterMerge, CICheck: "deploy"},
			}},
		{name: "an id made for the previous look", reissues: true, check: func(c record.ProductionCheck) record.ProductionCheck {
			c.LookID, c.LookIDLook, c.LookIDOpenedAt = "PREVIOUSLOOKIDABCDEFGHIJKL", 1, c.OpenedAt
			return c
		}},
		{name: "an id made for a check that a later merge replaced", reissues: true, check: func(c record.ProductionCheck) record.ProductionCheck {
			c.LookID, c.LookIDLook, c.LookIDOpenedAt = "REPLACEDCHECKSLOOKIDABCDEF", 2, c.OpenedAt.Add(-24*time.Hour)
			return c
		}},
		{name: "a task an older daemon wrote with no check_opened_at", reissues: true, older: lookBootOlderTask},
		{name: "a last look", reissues: true, check: func(c record.ProductionCheck) record.ProductionCheck {
			c.Last, c.LastWakeKind, c.LastWakeDetail = true, wakeBound, "2 days since the issue closed"
			return c
		}, says: []string{"Look 2, woken by the bound: 2 days since the issue closed.", "This is the last look: no look follows."}},
		{name: "an issue that runs again", reissues: true, child: lookBootRunsAgain},
		{name: "a task of the look whose delivery holds no look id, the look holding its own id", reissues: true, check: lookBootOwnIDOf,
			pending: &lookBootTask{look: 2}},
		{name: "a task of the look whose delivery holds the previous look's id, the look holding its own id", reissues: true, check: lookBootOwnIDOf,
			pending: &lookBootTask{look: 2, id: "PREVIOUSLOOKIDABCDEFGHIJKL"}},
		{name: "control: a look with its own id and no task pending", check: lookBootOwnIDOf},
		{name: "control: a task of the look whose delivery holds the look's own id", check: lookBootOwnIDOf,
			pending: &lookBootTask{look: 2, id: lookBootOwnID}},
		{name: "the only task of the current look is on another role's claim", check: lookBootOwnIDOf,
			wrongPending: true, reissues: true},
		{name: "control: an eligible claim already has the look alongside the wrong claim", check: lookBootOwnIDOf,
			wrongPending: true, pending: &lookBootTask{look: 2, id: lookBootOwnID}},
		{name: "control: a task of the look whose delivery holds no look id, of an issue that runs again", child: lookBootRunsAgain,
			check: lookBootOwnIDOf, pending: &lookBootTask{look: 2}},
		{name: "control: a task of the previous look whose delivery holds no look id", check: lookBootOwnIDOf,
			pending: &lookBootTask{look: 1}},
		{name: "control: a task of the check a later merge replaced whose delivery holds no look id", check: lookBootOwnIDOf,
			pending: &lookBootTask{look: 2, replaced: true}},
		{name: "a start of the look queued with no look id, the look holding its own id", reissues: true, check: lookBootOwnIDOf,
			queued: &lookBootTask{look: 2}},
		{name: "a start of the look queued with no look id, beside a phase task whose delivery kept the look's own id from the task it replaced",
			reissues: true, check: lookBootOwnIDOf, pending: &lookBootTask{id: lookBootOwnID}, queued: &lookBootTask{look: 2}},
		{name: "control: a start of the look queued with the look's own id", check: lookBootOwnIDOf,
			queued: &lookBootTask{look: 2, id: lookBootOwnID}},
		{name: "control: a start of the look queued with the look's own id, beside a task of the look whose delivery holds no look id",
			check: lookBootOwnIDOf, pending: &lookBootTask{look: 2}, queued: &lookBootTask{look: 2, id: lookBootOwnID}},
		{name: "control: a task of the look whose delivery holds the look's own id, beside a start of the look queued with no look id",
			check: lookBootOwnIDOf, pending: &lookBootTask{look: 2, id: lookBootOwnID}, queued: &lookBootTask{look: 2}},
		{name: "control: a start of the look queued with no look id, of an issue that runs again", child: lookBootRunsAgain,
			check: lookBootOwnIDOf, queued: &lookBootTask{look: 2}},
		{name: "control: a start of the previous look queued with no look id", check: lookBootOwnIDOf,
			queued: &lookBootTask{look: 1}},
		{name: "control: a start of the check a later merge replaced queued with no look id", check: lookBootOwnIDOf,
			queued: &lookBootTask{look: 2, replaced: true}},
		{name: "control: a check with no open look", check: func(c record.ProductionCheck) record.ProductionCheck {
			wake := lookBootWoken.Add(2 * time.Hour)
			c.LookOpen, c.WakeAt = false, &wake
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckRig(t)
			rig.clock.now = lookBootWoken.Add(30 * time.Minute)
			child, seeded := lookBootChild(), lookBootCheck()
			if tc.child != nil {
				child = tc.child(child)
			}
			if tc.check != nil {
				seeded = tc.check(seeded)
			}
			seedAt(t, rig.pool, lookBootRoot(), phase.Implementing)
			seedAt(t, rig.pool, child, child.Phase)
			putProductionCheck(t, rig.pool, seeded)
			if tc.older != "" {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return rig.engine.enqueueAt(t.Context(), tx, child.Key, record.SuperviseRequest{Op: "start", Tree: child.Tree, Role: seeded.Role,
						Generation: child.Generation, CheckLook: seeded.Looks, Task: tc.older}, lookBootWoken)
				})
			}
			if tc.pending != nil {
				seedLookBootTask(t, rig.pool, child, seeded, *tc.pending)
			}
			if tc.wrongPending {
				reviewer := seedPhaseWorker(t, rig.pool, child.Key, claim.RoleReviewer, "")
				seedLookBootTaskOn(t, rig.pool, child, seeded, lookBootTask{look: seeded.Looks, id: seeded.CurrentLookID()}, reviewer)
			}
			if tc.queued != nil {
				queueLookBootStart(t, rig, child, seeded, *tc.queued)
			}
			if tc.read != nil || tc.failure != "" {
				putLookBootCheckRead(t, rig.pool, child, tc.failure, tc.read)
			}
			unread := ""
			switch {
			case tc.failure != "":
				unread = "the read failed: " + tc.failure
			case tc.read == nil:
				unread = "no read of the checks"
			}
			before := productionCheck(t, rig.pool, child.Key)
			olderStarts := lookStarts(t, rig.pool, child.Key)
			held := len(outboxKinds(t, rig.pool))
			mark := rig.logged.Len()

			looks, generations := repairOpenChecks(t, rig.pool, rig.engine)
			check := productionCheck(t, rig.pool, child.Key)
			queued := outboxKinds(t, rig.pool)[held:]
			if !tc.reissues {
				if looks != 0 || generations != 0 || !reflect.DeepEqual(check, before) || len(queued) != 0 {
					t.Fatalf("the boot gave %d looks an id and %d checks a generation, left the check %+v and queued %q; want nothing changed: %+v",
						looks, generations, check, queued, before)
				}
				return
			}
			if looks != 1 || generations != 0 {
				t.Fatalf("the boot gave %d looks an id and %d checks a generation, want the open look an id and no check a generation", looks, generations)
			}
			id := check.CurrentLookID()
			if !lookIDForm.MatchString(id) || id == before.LookID || check.LookIDLook != before.Looks || !check.LookIDOpenedAt.Equal(before.OpenedAt) {
				t.Fatalf("the look's id after the boot = %q made for look %d of the check opened %s (stored %q), want an id of its own, 26 base32 characters, made for look %d of the check opened %s",
					id, check.LookIDLook, check.LookIDOpenedAt, check.LookID, before.Looks, before.OpenedAt)
			}
			kept := *before
			kept.LookID, kept.LookIDLook, kept.LookIDOpenedAt = check.LookID, check.LookIDLook, check.LookIDOpenedAt
			if !reflect.DeepEqual(*check, kept) || !check.Open() || !check.LookOpen || check.Looks != before.Looks {
				t.Fatalf("the check after the boot = %+v, want it open at look %d with its look open, as it was but for the look id: %+v", check, before.Looks, kept)
			}
			want := []string{string(record.OutboxKindSupervise)}
			if unread != "" {
				want = append([]string{string(record.OutboxKindCloseRead)}, want...)
			}
			if !slices.Equal(queued, want) {
				t.Fatalf("rows the boot queued = %q, want %q: one start row of the look, after one read of the checks where the newest read is not usable (%q)", queued, want, unread)
			}
			reads := issueOutboxOf(t, rig.pool, child.Key, string(record.OutboxKindCloseRead))
			if unread != "" {
				var asked record.CloseRead
				if len(reads) != 1 || json.Unmarshal(reads[0].payload, &asked) != nil || asked.Generation != child.Generation || reads[0].nextAt.After(rig.clock.now) {
					t.Fatalf("%s's reads of its checks after the boot = %+v, want one at its generation %d, due now (%s)", child.Key, reads, child.Generation, rig.clock.now)
				}
			} else if len(reads) != 0 {
				t.Fatalf("%s's reads of its checks after the boot = %+v, want none: its newest read decodes", child.Key, reads)
			}
			starts := lookStarts(t, rig.pool, child.Key)
			if len(starts) != len(olderStarts)+1 || !slices.EqualFunc(starts[:len(olderStarts)], olderStarts, func(a, b record.SuperviseRequest) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("the look's start rows after the boot = %+v, want those before (%+v) and one more", starts, olderStarts)
			}
			start := starts[len(starts)-1]
			if start.Op != "start" || start.Role != before.Role || start.Tree != child.Tree || start.Generation != child.Generation || start.Phase != "" ||
				start.CheckLook != before.Looks || !start.CheckOpenedAt.Equal(before.OpenedAt) || start.LookID != id || !start.LookReissue {
				t.Fatalf("the boot's start row = %+v, want the %s's start of look %d of the check opened %s at generation %d, giving the look's id, marked a reissue",
					start, before.Role, before.Looks, before.OpenedAt, child.Generation)
			}
			openedAt := before.OpenedAt.UTC().Format(time.RFC3339Nano)
			if want := checkTask(child, *check, id, before.LastWakeKind, before.LastWakeDetail, before.Last, tc.listed, unread, ""); start.Task != want {
				t.Fatalf("the boot's task =\n%s\nwant checkTask's text of now:\n%s", start.Task, want)
			}
			switch {
			case unread != "":
				for _, line := range []string{unread, "`dispatch results --issue " + child.Key + "`"} {
					if !strings.Contains(start.Task, line) {
						t.Fatalf("the boot's task over a read that is not usable =\n%s\nwant it to say %q", start.Task, line)
					}
				}
				if strings.Contains(start.Task, checkTaskNamesNoCheck) {
					t.Fatalf("the boot's task over a read that is not usable =\n%s\nwant no word that the document names no check", start.Task)
				}
			case len(tc.listed) == 0 && !strings.Contains(start.Task, checkTaskNamesNoCheck):
				t.Fatalf("the boot's task over a decoded read that names no check a look runs =\n%s\nwant it to say %q", start.Task, checkTaskNamesNoCheck)
			}
			for _, line := range append([]string{"your report names it with check_opened_at `" + openedAt + "`.", intake.LookIDLine(id)}, tc.says...) {
				if !strings.Contains(start.Task, line) {
					t.Fatalf("the boot's task =\n%s\nwant it to say %q", start.Task, line)
				}
			}
			if tc.older != "" && (len(olderStarts) != 1 || olderStarts[0].Task != tc.older || olderStarts[0].LookID != "") {
				t.Fatalf("the older start row = %+v, want it kept with the older task and no look id beside the boot's own task", olderStarts)
			}
			journal := rig.logged.String()[mark:]
			for _, secret := range []string{id, before.LookID, checkTaskLead} {
				if secret != "" && strings.Contains(journal, secret) {
					t.Fatalf("the engine's journal of the boot carries %q, a look id or a task:\n%s", secret, journal)
				}
			}
		})
	}
}

func TestTheBootGivesEveryOpenCheckItsGeneration(t *testing.T) {
	t.Parallel()
	root := func(generation uint64, out bool) record.Issue {
		issue := lookBootRoot()
		issue.Generation, issue.Phase, issue.Status, issue.DispatchStatus = generation, phase.Admitted, "todo", "todo"
		if out {
			until := lookBootWoken.Add(time.Hour)
			issue.Phase, issue.Status, issue.DispatchStatus, issue.LingerUntil = phase.Done, "backlog", "backlog", &until
		}
		return issue
	}
	closed := lookBootWoken.Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		issue    record.Issue
		check    func(record.ProductionCheck) record.ProductionCheck
		want     uint64
		given    bool
		ranAgain bool
	}{
		{name: "a check of a done child gets the child's generation", issue: lookBootChild(), want: 3, given: true},
		{name: "a check of a root in the workflow after one re-admission gets its generation less one", issue: root(8, false), want: 7, given: true, ranAgain: true},
		{name: "a check of a root in the workflow after two re-admissions gets its generation less one", issue: root(9, false), want: 8, given: true, ranAgain: true},
		{name: "a check of a root an older binary re-admitted that then left with no merge gets the root's generation", issue: root(8, true), want: 8, given: true},
		{name: "a check of an earlier run keeps its recorded generation", issue: root(8, false), want: 6, given: true, ranAgain: true, check: func(c record.ProductionCheck) record.ProductionCheck {
			c.Generation = 6
			return c
		}},
		{name: "control: a check that has a generation is left", issue: lookBootChild(), want: 2, ranAgain: true, check: func(c record.ProductionCheck) record.ProductionCheck {
			c.OpenedGeneration = 2
			return c
		}},
		{name: "control: a closed check is left", issue: lookBootChild(), check: func(c record.ProductionCheck) record.ProductionCheck {
			c.ClosedAt, c.Outcome, c.LookOpen = &closed, record.CheckRecorded, false
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckRig(t)
			rig.clock.now = lookBootWoken.Add(30 * time.Minute)
			seeded := lookBootCheck()
			seeded.Issue, seeded.Tree, seeded.OpenedGeneration = tc.issue.Key, tc.issue.Tree, 0
			seeded.LookID, seeded.LookIDLook, seeded.LookIDOpenedAt = "OWNLOOKIDOFLOOKTWOABCDEFGH", seeded.Looks, seeded.OpenedAt
			if tc.check != nil {
				seeded = tc.check(seeded)
			}
			if tc.issue.Key != "LEGION-208" {
				seedAt(t, rig.pool, lookBootRoot(), phase.Implementing)
			}
			seedAt(t, rig.pool, tc.issue, tc.issue.Phase)
			putProductionCheck(t, rig.pool, seeded)
			before := productionCheck(t, rig.pool, tc.issue.Key)
			held := len(outboxKinds(t, rig.pool))
			mark := rig.logged.Len()

			looks, generations := repairOpenChecks(t, rig.pool, rig.engine)
			check := productionCheck(t, rig.pool, tc.issue.Key)
			want := *before
			want.OpenedGeneration = tc.want
			if given := generations == 1; looks != 0 || given != tc.given || !reflect.DeepEqual(*check, want) {
				t.Fatalf("the boot gave %d looks an id and %d checks a generation, and left the check %+v; want no look and the check given a generation %t: %+v",
					looks, generations, check, tc.given, want)
			}
			if got := ranAgain(tc.issue, *check); got != tc.ranAgain {
				t.Fatalf("%s at generation %d ran again since its check opened at generation %d: %t, want %t", tc.issue.Key, tc.issue.Generation, check.OpenedGeneration, got, tc.ranAgain)
			}
			if queued := outboxKinds(t, rig.pool)[held:]; len(queued) != 0 {
				t.Fatalf("rows the boot queued = %q, want none", queued)
			}
			given := strings.Contains(rig.logged.String()[mark:], `msg="workflow: the boot gave an open production check the generation it opened at" issue=`+tc.issue.Key)
			if given != tc.given {
				t.Fatalf("the engine's journal of the boot names the check given a generation: %t, want %t:\n%s", given, tc.given, rig.logged.String()[mark:])
			}
		})
	}
}
