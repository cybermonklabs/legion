package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

type upgradeFacts struct {
	Project, Issue, Title, Role, Token, Session string
	Artifact                                    string
	Number                                      int
	Tokens                                      []string
	Live                                        []liveWorker
	State, Attempt                              string
	Generation                                  uint64
	Process                                     bool
	Old                                         upgradeMessage
	Paused, Drained, Unstarted                  bool
	PauseID                                     int64
	PauseState                                  string
	PauseStops, Startable                       []string
	EndedBoot                                   string
}

type upgradeMessage struct {
	ID, Text, Where                                  string
	Delivered, Confirmed, Prompted, ReachedOldWorker bool
	AfterPause                                       string
}

type liveWorker struct {
	Token, Role, Tree, Session, Secret, BootToken, Model, SetModel string
	Open                                                           []string
	Counts                                                         map[string]uint64
	Read, OutsideForm                                              uint64
	Overflowed                                                     bool
}

const (
	otherProberModel    = "prober-model-two"
	secondWording       = "Probe the second wording of this plan, and nothing else."
	takeLiveTurnLasts   = 6 * time.Second
	takeTaskTurnLasts   = 2 * time.Second
	takeOnceOnlyWatch   = 40 * time.Second
	takeReportArrives   = 45 * time.Second
	takeNativeWatch     = 40 * time.Second
	takeTextAfterTurn   = 30 * time.Second
	takeOldTextArrives  = 45 * time.Second
	takeOwnTurnCounted  = 15 * time.Second
	takeArchitectServed = 30 * time.Second
	takePausedWatch     = 20 * time.Second
)

type takeRow struct {
	name, store   string
	strip, queued bool
	late, crash   bool
	fileModel     string
	silent        bool
	watch         time.Duration
	run           func(*takeRun)
}

type takeLaunch struct {
	method, session, secret, wait, outcome string
	spec                                   runtime.SpawnSpec
	seen                                   time.Duration
	c                                      *stepClaimant
}

type takePrompt struct {
	at                                    time.Duration
	token, session, boot, class, delivery string
	attempt, binding                      string
	launch                                uint64
	live, unconfirmed                     bool
}

type takeTurn struct {
	c      *stepClaimant
	due    time.Time
	prompt int
	live   bool
}

type takeLive struct {
	token, session, boot, cut string
	began, ended              time.Duration
	served                    bool
}

type takeAnswer struct {
	at                 time.Duration
	route, class, text string
	accepted           bool
}

type takeEntry struct {
	at                     time.Duration
	level, msg, err, claim string
}

type takeRun struct {
	t         *testing.T
	id        string
	row       takeRow
	facts     upgradeFacts
	r         *ownerStepsRig
	client    *dispatch.HTTPClient
	booted    time.Time
	contract  int
	callsRead int
	launches  []*takeLaunch
	processes map[claim.Token]string
	gone      map[string]bool
	turns     map[claim.Token]*takeTurn
	live      *takeLive
	prompts   []takePrompt
	answers   []takeAnswer
	others    map[claim.Role]int
	lastEnd   time.Duration
	oldEnd    time.Duration
	holding   bool
	lines     int
	original  string
	failed    []string
	unproven  []string
	known     []string
	rig       bool
	own       bool
	finished  bool
	settled   bool
	frozen    bool
	every     func(*stepClaimant, takePrompt)
	resumed   time.Duration
	crashed   bool
	maxLive   int
	maxShown  int
	liveOf    map[string]bool
}

func TestUpgradeTake(t *testing.T) {
	for _, row := range []takeRow{
		{name: "1 built-in role, old launch resumed, reports", store: "builtin", watch: 45 * time.Second, run: takeOld},
		{name: "2 built-in role, no model recorded, reports", store: "builtin", strip: true, watch: 45 * time.Second, run: takeOld},
		{name: "3 plan role, old launch resumed, reports", store: "role", watch: 45 * time.Second, run: takeOld},
		{name: "4 plan role, ends with no report, then the plan is given again", store: "role", silent: true, run: func(k *takeRun) {
			k.originalStage()
			k.trial()
		}},
		{name: "5 plan role with its file in the repository, ends with no report", store: "role", fileModel: planProberModel, silent: true, run: (*takeRun).originalStage},
		{name: "6 built-in role resumed before its task came, reports", store: "early", watch: 75 * time.Second, run: takeEither},
		{name: "7 worker in a turn, unsent old message, same role and model, reports", store: "busy", watch: 60 * time.Second, run: takeKept},
		{name: "8 worker in a turn, unsent old message, no model recorded, reports", store: "busy", strip: true, watch: 60 * time.Second, run: takeKept},
		{name: "9 worker in a turn, unsent old message, its role now names another model, reports", store: "busyrole", fileModel: otherProberModel, watch: 75 * time.Second, run: takeFresh(otherProberModel)},
		{name: "10 worker in a turn, unsent old message, plan role with its file, reports", store: "busyrole", fileModel: planProberModel, watch: 60 * time.Second, run: takeKept},
		{name: "11 no process, no model recorded, old message delivered and never confirmed, role file, reports", store: "role", strip: true, queued: true, fileModel: planProberModel, watch: 75 * time.Second, run: takeFresh(planProberModel)},
		{name: "12 worker in a turn, unsent old message, plan role with no file, reports", store: "busyrole", watch: 60 * time.Second, run: takeKept},
		{name: "13 built-in role, as row 1, then its pull request merges and the issue asks for its close", store: "builtin", watch: 45 * time.Second, run: closeMoved},
		{name: "14 launch in flight at the pause, old message delivered and never confirmed, reports", store: "builtinp", watch: 75 * time.Second, run: takeOld},
		{name: "15 launch in flight at the pause, its task still in the outbox, reports", store: "earlyp", watch: 90 * time.Second, run: takeOnce},
		{name: "16 worker in a turn at the pause, unsent old message, reports", store: "busyp", watch: 75 * time.Second, run: takeKept},
		{name: "17 live worker holds a delivered task it never started, reports", store: "kept", watch: 60 * time.Second, run: takeHeld},
		{name: "18 live worker holds a delivered task it never started, at the pause, reports", store: "keptp", watch: 75 * time.Second, run: takeHeld},
		{name: "19 as row 6, held to one start in the original conversation", store: "early", watch: 75 * time.Second, run: takeOnce},
		{name: "20 plan role, launch in flight at the pause, old message delivered and never confirmed, reports", store: "rolep", watch: 75 * time.Second, run: takeOld},
		{name: "21 INFRA-9239 A: launch in flight at the pause, its message handed over to a process that then ended, reports", store: "handedp", watch: 90 * time.Second, run: takeOnce},
		{name: "22 INFRA-9239 A with a plan role and its file", store: "handedpr", fileModel: planProberModel, watch: 90 * time.Second, run: takeOnce},
		{name: "23 INFRA-9239 J: message confirmed, process ended, its relaunch in flight at the pause, reports", store: "takenp", watch: 90 * time.Second, run: takeOnce},
		{name: "24 INFRA-9239 K: as J with a plan role and its file", store: "takenpr", fileModel: planProberModel, watch: 90 * time.Second, run: takeOnce},
		{name: "25 INFRA-9239 B: the start of the task still waits at the pause, built-in role, reports", store: "startp", watch: 90 * time.Second, run: takeOnce},
		{name: "26 INFRA-9239 G: as 25 with a plan role and its file", store: "startpr", fileModel: planProberModel, watch: 90 * time.Second, run: takeOnce},
		{name: "27 as 21, the ended process of the old daemon says hello again in the pause and begins the old message, a delayed delivery", store: "handedp", late: true, watch: 90 * time.Second, run: takeOnce},
		{name: "28 as 21, the new process crashes after its start, before it confirms its task", store: "handedp", crash: true, watch: 120 * time.Second, run: takeCrash},
	} {
		id, _, _ := strings.Cut(row.name, " ")
		t.Run(id, func(t *testing.T) {
			k := &takeRun{t: t, id: id, row: row, processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*takeTurn{}, others: map[claim.Role]int{}, liveOf: map[string]bool{}}
			defer k.verdict()
			k.note("SCENARIO %s", row.name)
			k.boot()
			k.connectLive()
			if row.late {
				k.lateSender()
			}
			k.resumeThePause()
			row.run(k)
			k.finish()
		})
	}
}

func takeOld(k *takeRun) {
	k.observe()
	starts, texts := k.starts(), k.texts()
	k.check("one-resume-of-the-old-launch", len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session &&
		starts[0].spec.Claim == claim.Token(k.facts.Token) && starts[0].outcome == "served", "%s", k.startsText())
	k.check("saved-old-text-once", len(texts) == 1 && k.kept(texts[0]) && k.target(texts[0]),
		"%s, want the saved message %s once in %s, as its old text or as the brief of attempt %s", k.textsText(), k.facts.Old.ID, k.facts.Session, k.facts.Attempt)
	k.checkReport()
}

func takeOnce(k *takeRun) {
	k.observe()
	starts, texts := k.starts(), k.texts()
	k.check("one-resume-of-the-original-conversation", len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session &&
		starts[0].spec.Claim == claim.Token(k.facts.Token) && starts[0].outcome == "served" && starts[0].seen >= k.resumed, "%s, want one Resume of %s in %s, not before +%s", k.startsText(), k.facts.Token, k.facts.Session, tenths(k.resumed))
	k.check("one-text-in-the-original-conversation", len(texts) == 1 && k.kept(texts[0]) && k.target(texts[0]),
		"%s, want the message %s or the brief of attempt %s once in %s", k.textsText(), k.facts.Old.ID, k.facts.Attempt, k.facts.Session)
	k.checkReport()
}

func takeHeld(k *takeRun) {
	k.observe()
	starts, texts := k.starts(), k.texts()
	k.check("no-needless-start", len(starts) == 0 || len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session && k.contract != api.DaemonAPIVersion(),
		"%s; the old process speaks plugin contract %d and the daemon %d; want no start, or one Resume of the kept session for that difference", k.startsText(), k.contract, api.DaemonAPIVersion())
	k.check("one-text-in-the-kept-session", len(texts) == 1 && k.kept(texts[0]) && k.target(texts[0]),
		"%s, want the message %s or the brief of attempt %s once in %s", k.textsText(), k.facts.Old.ID, k.facts.Attempt, k.facts.Session)
	k.checkReport()
}

func (k *takeRun) resumeThePause() {
	if !k.facts.Paused {
		return
	}
	k.note("PAUSE %d of the old daemon stands at the boot: drained %t; stops %q; could still start %q; message after the pause: %s", k.facts.PauseID, k.facts.Drained, k.facts.PauseStops, k.facts.Startable, k.facts.Old.AfterPause)
	k.until(takePausedWatch, func() bool { return false })
	k.check("nothing-while-paused", len(k.starts()) == 0 && len(k.texts()) == 0, "%s; %s, while the pause stood", k.startsText(), k.textsText())
	status, body := k.r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	k.resumed = k.since()
	k.note("RESUME the operator's resume at +%s = %d %.600s", tenths(k.resumed), status, body)
	if status != http.StatusOK {
		k.t.Fatalf("the operator's resume = %d %s", status, body)
	}
}

func closeMoved(k *takeRun) {
	takeOld(k)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, k.r.dispatch.database)
	if err != nil {
		k.t.Fatal(err)
	}
	defer conn.Close(ctx)
	identities := func(when string) (repository string, number, missing int) {
		rows, err := conn.Query(ctx, `select coalesce(l.placement->>'repository', ''), coalesce((l.placement->>'pull_request')::int, 0), l.placement->>'repository_id' is null or l.placement->>'pull_id' is null,
			concat_ws(' ', 'run', l.run_id, 'launch', l.launch, 'session', to_jsonb(l)->>'session', 'repository id', coalesce(l.placement->>'repository_id', 'NONE'), 'pull id', coalesce(l.placement->>'pull_id', 'NONE'),
			'| report repository id', coalesce(r.pull_repository_id::text, 'NONE'), 'pull id', coalesce(r.pull_request_id::text, 'NONE'), 'checked', r.pull_identity_checked)
			from workflow_run_launches l join workflow_run_reports r using (issue_key, run_id, launch) where l.issue_key = $1 and l.kind = 'task' and l.placement->>'pull_request' is not null order by l.run_id, l.launch`, k.r.key)
		if err != nil {
			k.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var repo, line string
			var pull int
			var none bool
			if err := rows.Scan(&repo, &pull, &none, &line); err != nil {
				k.t.Fatal(err)
			}
			if repository, number = repo, pull; none {
				missing++
			}
			k.note("PULL IDS %s: %s#%d %s", when, repo, pull, line)
		}
		if rows.Err() != nil {
			k.t.Fatal(rows.Err())
		}
		return repository, number, missing
	}
	ask := func(when string) string {
		answer := "no answer at a current revision"
		for range 8 {
			view, err := k.client.WorkflowSnapshot(ctx, k.r.key)
			if err != nil {
				k.t.Fatal(err)
			}
			record, err := k.client.RequestClose(ctx, k.r.key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: view.Revision})
			var refusal *dispatch.Error
			switch {
			case err == nil:
				answer = "200 " + record.Outcome + " " + record.Code
			case !errors.As(err, &refusal):
				k.t.Fatal(err)
			case refusal.Code == dispatch.CloseRevisionStale:
				k.until(time.Second, func() bool { return false })
				continue
			default:
				answer = fmt.Sprintf("%d %s: %s", refusal.Status, refusal.Code, refusal.Message)
			}
			break
		}
		k.note("CLOSE %s: %.900s", when, answer)
		return answer
	}
	repository, number, missing := identities("as the import left them")
	if repository == "" || number == 0 {
		k.cannotSay("an-imported-implementer-with-a-pull", "no reported launch of %s names a pull request", k.r.key)
		return
	}
	const merge = "00000000000000000000000000000000000003e8"
	for _, statement := range []string{
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now()) on conflict do nothing`,
		`delete from pull_request_heads where repo = $1 and $2 <> ''`,
	} {
		if _, err := conn.Exec(ctx, statement, repository, merge); err != nil {
			k.t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := conn.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
		attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
		pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, $4, 'main', 'merged', $5, now(), now(), $6, now(), true, $1, $3, now(), 1, 1000, 1, 1000)`,
		repository, number, stepRecordsHead, claim.IssueBranch(k.r.key), k.r.key, merge); err != nil {
		k.t.Fatalf("record the merge: %v", err)
	}
	k.until(3*time.Second, func() bool { return false })
	k.snapshot("after the merge")
	moved := ask("of the moved issue after its merge")
	k.check("close-not-refused-for-its-delivery", !strings.Contains(moved, "CLOSE_DELIVERY_MISSING"), "%d reported launches have no GitHub ids; Dispatch's close answers %.500s", missing, moved)
	k.check("close-of-the-moved-issue", strings.HasPrefix(moved, "200 closed"), "%.500s", moved)
	if strings.HasPrefix(moved, "200") {
		return
	}
	tag, err := conn.Exec(ctx, `update workflow_run_launches l set placement = placement || '{"repository_id": 1, "pull_id": 1000}'::jsonb where issue_key = $1 and kind = 'task' and placement->>'pull_request' is not null`, k.r.key)
	k.note("CONTROL BY HAND: the merged pull request's ids written on %d launches, %v", tag.RowsAffected(), err)
	identities("after the ids are written by hand")
	k.note("CONTROL the close with the ids: %.700s", ask("with the ids written by hand"))
	identities("at the end of the control")
}

func takeEither(k *takeRun) {
	k.observe()
	texts := k.texts()
	k.check("one-text-of-the-target", len(texts) == 1 && k.target(texts[0]) && texts[0].at <= k.row.watch,
		"%s, want the message %s or the brief of attempt %s, once, within %s of the boot", k.textsText(), k.facts.Old.ID, k.facts.Attempt, k.row.watch)
	k.checkReport()
	if starts := k.starts(); len(starts) > 1 {
		k.note("FINDING to read: %d processes of the checking role for one task: %s", len(starts), k.startsText())
	}
	k.note("NOTE %s", k.startsText())
	for _, p := range texts {
		k.note("NOTE the %s text came to the old claim's kept session %t: %s in %s", p.class, k.kept(p), p.token, p.session)
	}
}

func takeKept(k *takeRun) {
	k.observe()
	live := k.checkLiveTurn()
	starts, texts := k.starts(), k.texts()
	k.check("one-text-in-the-kept-session", len(texts) == 1 && k.kept(texts[0]), "%s, want one in %s", k.textsText(), k.facts.Session)
	if len(texts) > 0 {
		late := texts[0].at - live.ended
		k.check("text-of-the-target", k.target(texts[0]), "%s, want the message %s or the brief of attempt %s", k.textsText(), k.facts.Old.ID, k.facts.Attempt)
		k.check("text-soon-after-the-turn", live.ended > 0 && late >= 0 && late <= takeTextAfterTurn,
			"it came %s after the turn ended, want 0s to %s", tenths(late), takeTextAfterTurn)
	}
	k.check("no-needless-start", len(starts) == 0 || len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session &&
		live.ended > 0 && starts[0].seen >= live.ended && k.contract != api.DaemonAPIVersion(),
		"%s; the turn ended at +%s; the old process speaks plugin contract %d and the daemon %d; want no start, or one Resume of the kept session after the turn for that difference",
		k.startsText(), tenths(live.ended), k.contract, api.DaemonAPIVersion())
	k.checkReport()
	if len(texts) == 0 {
		k.identities("when no text came")
	}
	if k.row.store != "busyrole" {
		return
	}
	switch refused := k.refusals(0); {
	case len(refused) > 0 && k.row.fileModel == "":
		k.known = append(k.known, "native-start")
		k.note("KNOWN native-start: RED, the import fault this row expects, apart from the old message above: %s", entriesText(refused))
	case len(refused) > 0:
		k.check("native-start-not-refused", false, "the role's file is served, and the daemon could still not build a start: %s", entriesText(refused))
	default:
		k.note("NOTE native-start: no refusal was logged here. That does not show that the daemon can build a start of the task.")
	}
}

func takeFresh(model string) func(*takeRun) {
	return func(k *takeRun) {
		k.observe()
		after := time.Duration(0)
		if k.facts.Process {
			after = k.checkLiveTurn().ended
		}
		starts, texts := k.starts(), k.texts()
		if len(starts) == 2 && starts[0].method == "Resume" && starts[0].session == k.facts.Session && starts[0].seen >= after && k.contract != api.DaemonAPIVersion() &&
			!slices.ContainsFunc(texts, func(p takePrompt) bool { return p.boot == starts[0].spec.BootToken }) {
			k.note("FINDING to read: the daemon first resumed the kept session, for plugin contract %d and not %d, and gave it no text: %s", k.contract, api.DaemonAPIVersion(), starts[0])
			starts = starts[1:]
		}
		k.check("one-start-in-a-new-session", len(starts) == 1 && starts[0].method == "Spawn" && starts[0].spec.ResumeSessionFile == "" && starts[0].seen >= after,
			"%s, want one Spawn, not before +%s", k.startsText(), tenths(after))
		k.check("one-text-of-the-target", len(texts) == 1 && k.target(texts[0]),
			"%s, want the message %s or the brief of attempt %s, once", k.textsText(), k.facts.Old.ID, k.facts.Attempt)
		if len(texts) > 0 {
			p, serving := texts[0], "no start of this boot"
			ok := false
			for _, l := range starts {
				if l.spec.BootToken == p.boot {
					serving = l.String()
					ok = l.method == "Spawn" && l.session == p.session && p.session != k.facts.Session && string(l.spec.Claim) == p.token && l.spec.Model == model
				}
			}
			k.check("text-to-that-session-on-the-model", ok, "the text came to %s in %s, served by %s, want a new session on %q", p.token, p.session, serving, model)
		} else {
			k.identities("when no text came")
		}
		k.checkReport()
	}
}

func (k *takeRun) originalStage() {
	k.until(takeOldTextArrives, func() bool { return len(k.texts()) > 0 })
	k.until(takeOldTextArrives, func() bool { return len(k.texts()) == 0 || k.oldEnd > 0 && !k.checking() })
	old := slices.IndexFunc(k.prompts, func(p takePrompt) bool { return p.class == "old" })
	k.check("saved-old-text", old >= 0 && k.kept(k.prompts[old]) && k.target(k.prompts[old]) && k.oldEnd > 0,
		"%s; the unreported turn ended at +%s; want the saved message %s in %s", k.textsText(), tenths(k.oldEnd), k.facts.Old.ID, k.facts.Session)
	found := k.until(takeNativeWatch, func() bool {
		_, _, own := k.ownLaunch(0)
		return own
	})
	k.until(10*time.Second, func() bool { return !k.checking() })
	p, row, _ := k.ownLaunch(0)
	refused := k.refusals(0)
	switch {
	case found:
		k.original = "GREEN"
		k.check("own-launch", true, "the converted task's own launch gave %s the %s text at +%s, as delivery %s: %s", p.session, p.class, tenths(p.at), p.delivery, row)
		if p.at < k.oldEnd {
			k.note("NOTE the task's own launch began at +%s, beside the old turn that ended at +%s", tenths(p.at), tenths(k.oldEnd))
		}
		k.check("own-launch-reports", slices.ContainsFunc(k.answers, func(a takeAnswer) bool { return a.route == "dispatch" && a.accepted }), "%s", k.answersText())
		k.checkReported(p.attempt)
		k.check("no-undefined-role", len(refused) == 0, "the daemon also said that the role is undefined: %s", entriesText(refused))
	case len(refused) > 0:
		k.original = "RED"
		k.check("own-launch", false, "the daemon could not build the converted task's own launch: %s", entriesText(refused))
	default:
		k.original = "NOT PROVEN"
		k.cannotSay("own-launch", "no launch of the converted task and no refusal of one came in %s after the unreported turn ended at +%s; %s; the daemon can hold the task for a reason it does not log, or start it later than this row watches",
			takeNativeWatch, tenths(k.oldEnd), k.startsText())
	}
	k.identities("at the end of the original stage")
	k.settle()
	k.frozen, k.finished = true, true
	k.note("ORIGINAL STAGE %s, failed %q, not proven %q. Nothing after this line changes it.", k.original, k.failed, k.unproven)
}

func (k *takeRun) trial() {
	imported, err := store.ReadTaskWorkflowImport(context.Background(), k.r.st.Pool(), k.r.key)
	switch {
	case k.original == "GREEN":
		k.note("TRIAL NOT RUN: the original stage already started the converted task, so a register would show nothing about it")
		return
	case k.oldEnd == 0 || k.checking():
		k.note("TRIAL NOT RUN: the unreported turn of the old message did not settle")
		return
	case err != nil || !imported.Imported:
		k.note("TRIAL NOT RUN: the original import is sealed %t, %v", imported.Imported, err)
		return
	}
	if k.giveAgain("v1", 1) {
		k.note("TRIAL v2 NOT RUN: a start of the converted task came in v1")
		return
	}
	k.giveAgain("v2", 2)
}

func (k *takeRun) giveAgain(stage string, version int) bool {
	known := k.snapshot("before register " + stage)
	from, asked := len(k.prompts), k.since()
	if version == 2 {
		k.r.editPlan(k.facts.Artifact, map[string]any{"op": "replace", "find": deploymentTaskText, "with": secondWording}, 2)
		k.note("TRIAL %s: the plan's task text was replaced", stage)
	}
	status, body := k.registerAgain(version)
	answered := k.since()
	k.note("TRIAL %s: register_plan version %d, asked at +%s, was answered at +%s: %d %.700s", stage, version, tenths(asked), tenths(answered), status, body)
	k.snapshot("just after register " + stage)
	started := k.until(takeNativeWatch, func() bool {
		_, _, own := k.ownLaunch(from)
		return own
	})
	k.until(10*time.Second, func() bool { return !k.checking() })
	k.snapshot("at the end of " + stage)
	for _, p := range k.prompts[from:] {
		cause := "UNCERTAIN: this attempt stood before the register, so a retry of the daemon's own can have started it"
		switch {
		case p.class == "other":
			continue
		case strings.HasPrefix(p.class, "old"):
			cause = "the old message again, no start of the converted task's own"
		case p.at < answered:
			cause = "UNCERTAIN: it came before the register was answered"
		case p.class == "new-v2" && version == 2:
			cause = "after this register: only version 2 holds this text"
		case known == nil:
			cause = "UNCERTAIN: the attempts before the register could not be read"
		case !known[p.attempt]:
			cause = "after this register: this attempt did not stand before it"
		}
		k.note("TRIAL %s: %s text %s for attempt %q came to %s in %s at +%s. %s", stage, p.class, p.delivery, p.attempt, p.token, p.session, tenths(p.at), cause)
	}
	refused := k.refusals(asked)
	k.note("TRIAL %s RESULT: answered %d; a start of the converted task's own came %t; refused starts since the register: %s", stage, status, started, entriesText(refused))
	return started
}

func (k *takeRun) registerAgain(version int) (int, string) {
	stale := ""
	for {
		var c *stepClaimant
		if !k.until(takeArchitectServed, func() bool {
			c = nil
			for _, held := range k.r.claims {
				if held.role == claim.RoleArchitect {
					c = held
				}
			}
			return c != nil && c.bootToken != stale && !slices.ContainsFunc(k.launches, func(l *takeLaunch) bool { return l.spec.Claim == c.token && l.outcome == "" })
		}) {
			return 0, fmt.Sprintf("no architect's process stood served within %s, after a refusal of the old one %t", takeArchitectServed, stale != "")
		}
		status, body := k.registerInATurn(c, version)
		if stale != "" || status != http.StatusConflict || !strings.Contains(body, "STALE_PLUGIN_CONTRACT") {
			return status, body
		}
		stale = c.bootToken
		k.note("TRIAL the architect's old process was refused for its plugin contract, so the call waits for the daemon's own launch of it: %.300s", body)
	}
}

func (k *takeRun) registerInATurn(c *stepClaimant, version int) (int, string) {
	k.holding = true
	defer func() { k.holding = false }()
	c.send(shimwire.AgentStart{})
	counted := k.until(takeOwnTurnCounted, func() bool {
		return k.working(c.token)
	})
	status, body := 0, "the daemon did not count the architect's own turn within "+takeOwnTurnCounted.String()
	if counted {
		var granted string
		if granted, status, body = k.grant(c); granted != "" {
			var answer []byte
			status, answer = k.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
				GrantID: granted, Issue: k.r.key, ArtifactID: k.facts.Artifact, Version: version}, false)
			body = string(answer)
		}
	}
	if k.r.claims[c.token] != c {
		return status, body + " (the daemon ended the architect's process in this turn)"
	}
	c.answer()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(k.r.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
	return status, body
}

func (k *takeRun) grant(c *stepClaimant) (string, int, string) {
	status, body := k.r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.tree, Issue: c.issue}, false)
	var granted api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		return "", status, fmt.Sprintf("the grant was refused: %.400s", body)
	}
	return granted.GrantID, status, ""
}

func (k *takeRun) boot() {
	t, row, ctx := k.t, k.row, context.Background()
	text, err := os.ReadFile(filepath.Join(os.Getenv("UPGRADE_OUT"), row.store+".json"))
	if err != nil {
		t.Fatalf("the old half left no state %s: %v", row.store, err)
	}
	if err := json.Unmarshal(text, &k.facts); err != nil {
		t.Fatal(err)
	}
	facts := k.facts
	if k.every == nil && (facts.Token == "" || facts.Session == "" || facts.Attempt == "" || facts.Old.ID == "" || facts.Old.Text == "") {
		t.Fatalf("the state %s names the claim %q, the session %q, the attempt %q and the message %q, want each", row.store, facts.Token, facts.Session, facts.Attempt, facts.Old.ID)
	}
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = copyDatabase(t, "upg_"+row.store+"_daemon")
	proof := newLiveProofWithConfig(t, cfg, true, false)
	proof.cfg.Project, proof.cfg.AdmissionCap, proof.cfg.Models = facts.Project, 8, []string{planProberModel, otherProberModel}
	proof.cfg.Projects = map[string]config.Project{facts.Project: {}}
	if proof.project, err = claim.ProjectToken(facts.Project); err != nil {
		t.Fatal(err)
	}
	pool := proof.st.Pool()
	if k.every == nil {
		k.sameAsLeft(pool)
	}
	byHand := func(what, statement string) {
		tag, err := pool.Exec(ctx, statement, facts.Token)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v, want one", what, tag.RowsAffected(), err)
		}
		k.note("BY HAND %s on %s", what, facts.Token)
	}
	if row.strip {
		byHand("the recorded model removed", `update claims set session_run = session_run - 'workerModel' where token = $1 and session_run ? 'workerModel'`)
	}
	if row.queued {
		byHand("the claim set to queued", `update claims set state = 'queued' where token = $1 and state = 'launching' and locator is null`)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binary, _ := scratchDispatchClone(t, root)
	board := startScratchDispatchOn(t, scratchDispatchOptions{binary: binary, database: copyDatabase(t, "upg_"+row.store+"_dispatch")})
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16), tune: upgradeRuntimeTune}, specs: map[string]string{}}
	if os.Getenv("UPGRADE_PROVES_ABSENCE") != "" {
		k.note("RUNTIME a search that finds no process proves that none runs, as the tmux runtime says")
	}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.issues = []walkIssue{{key: facts.Issue, title: facts.Title, number: facts.Number}}
	r.on(facts.Issue)
	r.github.open("legion/"+r.key, r.number)
	if row.fileModel != "" {
		file := "---\ntype: testing\nmodel: " + row.fileModel + "\n---\n" + planProberPrompt + "\n"
		servingRoleFile(planProber, func() string { return file })(r)
	}
	for _, held := range facts.Tokens {
		writePrompt(t, r.cfg, claim.Token(held))
	}
	r.boot()
	k.r, k.booted = r, time.Now()
	signed := r.cfg
	signed.DispatchTokenFile = ""
	k.client = typedPlanDispatchClient(t, signed)
	k.contract = r.d.claim(claim.Token(facts.Token)).PluginContract
}

func (k *takeRun) sameAsLeft(pool *store.Pool) {
	facts := k.facts
	same := func(what string, got []string, want ...string) {
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			k.t.Fatalf("%s of the copied database reads %q, and the old half left %q", what, got, want)
		}
	}
	same("the claim", textRows(k.t, pool, `select token || ' ' || state || ' ' || session || ' ' || generation || ' process ' || (locator is not null) from claims where token = $1`, facts.Token),
		fmt.Sprintf("%s %s %s %d process %t", facts.Token, facts.State, facts.Session, facts.Generation, facts.Process))
	var live []string
	for _, worker := range facts.Live {
		live = append(live, worker.Token)
	}
	same("the processes", textRows(k.t, pool, `select token from claims where locator is not null`), live...)
	same("the open run", textRows(k.t, pool, `select coalesce(record->>'id', '') from step_starts where issue = $1 and role = $2 and run = 'open'`, facts.Issue, facts.Role), facts.Attempt)
	message := `select delivery_id from pending_task_deliveries where claim_token = $1 and task = $2 and confirmed_at is null`
	whose := facts.Token
	if facts.Old.Where == "outbox" {
		message = `select 'outbox:' || id from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1 and payload->>'task' = $2`
		whose = facts.Role
	}
	if facts.Paused && strings.HasPrefix(facts.Old.AfterPause, "gone") {
		k.note("LEFT the old message %s is gone after the pause: %s", facts.Old.ID, facts.Old.AfterPause)
	} else {
		same("the old message", textRows(k.t, pool, message, whose, facts.Old.Text), facts.Old.ID)
	}
	k.note("LEFT %s %s in %s at generation %d, process %t; message %s in %s for attempt %s: delivered %t, confirmed %t, received by the old worker %t", facts.Token, facts.State, facts.Session,
		facts.Generation, facts.Process, facts.Old.ID, facts.Old.Where, facts.Attempt, facts.Old.Delivered, facts.Old.Confirmed, facts.Old.ReachedOldWorker)
}

func (k *takeRun) connectLive() {
	r := k.r
	for _, held := range k.facts.Live {
		token := claim.Token(held.Token)
		open := held.Open
		if held.Token == k.facts.Token && k.facts.Unstarted {
			open = nil
		}
		c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: r.key, tree: held.Tree, role: claim.Role(held.Role), session: held.Session,
			secret: held.Secret, model: held.Model, setModel: held.SetModel, bootToken: held.BootToken, prompts: make(chan shimwire.Prompt, 8),
			open: open, inTurn: len(open) > 0, counts: held.Counts, read: held.Read, outsideForm: held.OutsideForm, overflowed: held.Overflowed}
		stored, found, err := r.st.ReadClaim(context.Background(), token)
		if err != nil || !found {
			k.t.Fatalf("read the claim of the live worker %s: found %t, %v", token, found, err)
		}
		if err := k.connect(c); err != nil {
			k.readCalls()
			if held.Token != k.facts.Token && slices.ContainsFunc(k.launches, func(l *takeLaunch) bool { return l.spec.Claim == token }) {
				k.note("LIVE %s was launched again before its old process connected: %v", token, err)
				continue
			}
			k.t.Fatal(c.refusedHello(err))
		}
		if stored.Locator != nil {
			k.processes[token] = stored.Locator.Incarnation
		}
		k.say("LIVE %s connected again in %s, in a turn %t, after %d reads of its model totals", token, c.session, c.inTurn, held.Read)
		if !c.inTurn {
			continue
		}
		if held.Token != k.facts.Token {
			k.t.Fatalf("the live worker %s is in a turn, and only %s can be", token, k.facts.Token)
		}
		due := k.booted.Add(takeLiveTurnLasts)
		if soonest := time.Now().Add(takeLiveTurnLasts / 2); due.Before(soonest) {
			due = soonest
		}
		k.turns[token] = &takeTurn{c: c, due: due, prompt: -1, live: true}
		k.live = &takeLive{token: held.Token, session: held.Session, boot: held.BootToken, began: k.since()}
	}
}

func (k *takeRun) connect(c *stepClaimant) error {
	r := k.r
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	sh, err := ackedHello(k.t, address, countingHello(c.bootToken))
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sh = sh
	c.mu.Unlock()
	r.claims[c.token] = c
	d := r.d
	sh.serve(func() { c.serve(sh, d) })
	return nil
}

func (k *takeRun) until(limit time.Duration, done func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		k.readCalls()
		k.sampleWriters()
		k.serveLaunches()
		for _, token := range slices.Sorted(maps.Keys(k.r.claims)) {
			k.readPrompts(k.r.claims[token])
		}
		k.endTurns()
		if done() {
			return true
		}
	}
	return false
}

func (k *takeRun) observe() {
	if k.until(k.row.watch-k.since(), func() bool { return len(k.texts()) > 0 }) {
		k.until(2*takeOnceOnlyWatch, func() bool { return !k.checking() && k.lastEnd > 0 && k.since()-k.lastEnd > takeOnceOnlyWatch })
	}
}

func (k *takeRun) readCalls() {
	calls := k.r.rt.Calls()
	for _, call := range calls[k.callsRead:] {
		switch call.Method {
		case "Spawn", "Resume":
			l := &takeLaunch{method: call.Method, spec: call.Spec, seen: k.since(), session: strings.TrimSuffix(filepath.Base(call.Spec.ResumeSessionFile), ".jsonl")}
			if call.Spec.ResumeSessionFile == "" {
				l.session = k.r.newSession("fresh")
			}
			k.launches = append(k.launches, l)
			k.say("START %s", l)
		case "Stop":
			k.ended(call.Method, call.Locator.Claim, call.Locator.Incarnation)
		case "Release":
			process := ""
			if call.Released.Locator != nil {
				process = call.Released.Locator.Incarnation
			}
			k.ended(call.Method, call.Released.Claim, process)
		}
	}
	k.callsRead = len(calls)
}

func (k *takeRun) ended(method string, token claim.Token, process string) {
	k.say("%s of %s, process %q", method, token, process)
	if k.live != nil && string(token) == k.live.token && k.live.ended == 0 && k.live.cut == "" && process != k.processes[token] {
		k.live.cut = fmt.Sprintf("the daemon's %s naming process %q while its turn ran", method, process)
	}
	if k.gone[string(token)+" "+process] {
		return
	}
	if process != "" && k.processes[token] == process {
		k.drop(token, "the daemon's "+method+" of its process")
		return
	}
	for _, l := range k.launches {
		if l.spec.Claim == token && l.outcome == "" && (l.c != nil || process == "") {
			l.outcome = "ended by the daemon's " + method + " before it was ready"
			k.drop(token, l.outcome)
		}
	}
}

func (k *takeRun) drop(token claim.Token, why string) {
	c := k.r.claims[token]
	if c == nil {
		return
	}
	if unread := len(c.prompts); unread > 0 {
		k.note("NOTE %d prompts of %s in %s were not read before its end: %s", unread, token, c.session, why)
	}
	if turn := k.turns[token]; turn != nil {
		k.note("NOTE an open turn of %s in %s was cut: %s", token, c.session, why)
		if turn.live {
			k.live.cut, k.live.ended = why, k.since()
		}
		delete(k.turns, token)
	}
	if process := k.processes[token]; process != "" {
		k.gone[string(token)+" "+process] = true
	}
	c.closeConn()
	delete(k.r.claims, token)
	delete(k.processes, token)
}

func (k *takeRun) serveLaunches() {
	for i, l := range k.launches {
		if l.outcome != "" {
			continue
		}
		if slices.ContainsFunc(k.launches[i+1:], func(later *takeLaunch) bool {
			return later.spec.Claim == l.spec.Claim && later.spec.Generation > l.spec.Generation
		}) {
			l.outcome = "superseded"
			if l.c != nil && k.r.claims[l.spec.Claim] == l.c {
				k.drop(l.spec.Claim, "a later generation superseded it")
			}
			continue
		}
		wait := k.serve(l)
		if wait == "" {
			l.outcome = "served"
			k.say("SERVED %s", l)
		} else if wait != l.wait {
			k.say("WAIT %s: %s", l, wait)
		}
		l.wait = wait
	}
}

func (k *takeRun) serve(l *takeLaunch) string {
	r, spec := k.r, l.spec
	if l.secret == "" {
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: spec.BootToken, SessionID: l.session, OmpSessionFile: sessionFile(l.session), AgentID: l.session, PluginContract: api.DaemonAPIVersion(),
		}, false)
		var registered claim.RegisterResponse
		if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Secret == "" {
			return fmt.Sprintf("its registration is answered %d %.300s", status, body)
		}
		l.secret = registered.Secret
	}
	if l.c == nil {
		k.drop(spec.Claim, fmt.Sprintf("generation %d replaced it", spec.Generation))
		model := cmp.Or(spec.Model, stepRecordsModel)
		c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: r.key, tree: spec.Tree, role: claim.Role(spec.Role), session: l.session, secret: l.secret,
			model: model, setModel: model, bootToken: spec.BootToken, prompts: make(chan shimwire.Prompt, 8)}
		if err := k.connect(c); err != nil {
			return "its hello is refused: " + err.Error()
		}
		l.c = c
	}
	stored, found, err := r.st.ReadClaim(context.Background(), spec.Claim)
	if err != nil || !found || stored.Locator == nil || stored.Generation != spec.Generation {
		return fmt.Sprintf("the store holds no process of it: found %t, generation %d, %v", found, stored.Generation, err)
	}
	seen, err := r.rt.Probe(context.Background(), *stored.Locator)
	if err != nil || seen.Kind != runtime.Alive {
		return fmt.Sprintf("the runtime reads its process %q, %v", seen.Kind, err)
	}
	k.processes[spec.Claim] = stored.Locator.Incarnation
	if status, body := l.c.requestReady(spec.Generation); status != http.StatusNoContent {
		return fmt.Sprintf("its ready is answered %d %.300s", status, body)
	}
	return ""
}

func (k *takeRun) readPrompts(c *stepClaimant) {
	for c != nil && !(k.holding && c.role == claim.RoleArchitect) {
		select {
		case prompt := <-c.prompts:
			k.take(c, prompt)
		default:
			return
		}
	}
}

func (k *takeRun) take(c *stepClaimant, prompt shimwire.Prompt) {
	turn, index := k.turns[c.token], -1
	if k.every != nil || c.role == claim.Role(k.facts.Role) {
		class, difference := "task", ""
		if k.every == nil {
			class, difference = k.classify(prompt.Message)
			if class == "other" && strings.HasPrefix(prompt.DeliveryID, "relaunch:") {
				class = "relaunch"
			}
		}
		p := takePrompt{at: k.since(), token: string(c.token), session: c.session, boot: c.bootToken, class: class, delivery: prompt.DeliveryID, live: turn != nil && turn.live}
		if k.row.crash && !k.crashed && takesWork(class) && turn == nil {
			k.crashed, p.unconfirmed = true, true
			k.prompts = append(k.prompts, p)
			k.note("CRASH the process of %s in %s ends after it received %s as %s and before it confirms it: %.200q", c.token, c.session, prompt.DeliveryID, class, prompt.Message)
			if stored, found, err := k.r.st.ReadClaim(context.Background(), c.token); err == nil && found && stored.Locator != nil {
				k.r.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
				k.r.rt.Emit(runtime.Observation{Locator: *stored.Locator, Kind: runtime.Gone, Detail: "the process crashed before it confirmed its task"})
			}
			c.exited.Store(true)
			k.drop(c.token, "it crashed after its start, before it confirmed its task")
			return
		}
		if _, tail, named := strings.Cut(prompt.Message, "Task report identity: "); named {
			var identity struct {
				Run       string `json:"run"`
				Launch    uint64 `json:"launch"`
				BindingID string `json:"binding_id"`
			}
			if err := json.NewDecoder(strings.NewReader(tail)).Decode(&identity); err != nil {
				k.note("NOTE the report identity of %s is unread: %v", prompt.DeliveryID, err)
			}
			p.attempt, p.launch, p.binding = identity.Run, identity.Launch, identity.BindingID
		}
		adopted := textRows(k.t, k.r.st.Pool(), `select coalesce(task_launch->>'attempt', '') || ' launch ' || coalesce(task_launch->>'launch', '') from pending_task_deliveries
			where claim_token = $1 and delivery_id = $2 and task_launch is not null`, string(c.token), prompt.DeliveryID)
		k.prompts = append(k.prompts, p)
		index = len(k.prompts) - 1
		k.note("PROMPT %d to %s in %s as %s, in a turn %t: class %s, attempt %q launch %d binding %q; stored for attempt %q: %.260q", index+1, p.token, p.session, p.delivery, turn != nil,
			p.class, p.attempt, p.launch, p.binding, adopted, prompt.Message)
		if difference != "" {
			k.note("PROMPT %d %s", index+1, difference)
		}
	} else {
		k.others[c.role]++
		k.say("OTHER message to the %s, not counted: %.100q", c.role, prompt.Message)
	}
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	switch {
	case turn == nil:
		k.turns[c.token] = &takeTurn{c: c, due: time.Now().Add(takeTaskTurnLasts), prompt: index}
	case !turn.live && index >= 0 && takesWork(k.prompts[index].class) && (turn.prompt < 0 || !takesWork(k.prompts[turn.prompt].class)):
		turn.prompt, turn.due = index, time.Now().Add(takeTaskTurnLasts)
	}
}

// takesWork is false for a text that gives the agent no task of its own: a relaunch's record still counts as a
// text the agent was given, so it counts against one text, but the stand-in reports on the task alone.
func takesWork(class string) bool { return class != "other" && class != "relaunch" }

func (k *takeRun) classify(text string) (class, difference string) {
	body := k.facts.Old.Text
	if strings.HasPrefix(body, "Working copy: ") {
		_, body, _ = strings.Cut(body, "\n")
	}
	body = strings.TrimSpace(body)
	whole, native := strings.Contains(text, body), strings.Contains(text, "Work on task ")
	switch at := strings.Index(text, body[:min(len(body), 60)]); {
	case whole && native:
		return "mixed", ""
	case whole:
		return "old", ""
	case native && strings.Contains(text, secondWording):
		return "new-v2", ""
	case native && strings.Contains(text, deploymentTaskText):
		return "new-v1", ""
	case native:
		return "new-other", ""
	case at >= 0:
		sent, i := text[at:], 0
		for i < len(body) && i < len(sent) && body[i] == sent[i] {
			i++
		}
		return "old-rewritten", fmt.Sprintf("leaves the saved old text at byte %d: saved %.160q, sent %.160q", i, body[i:], sent[i:])
	}
	return "other", ""
}

func (k *takeRun) endTurns() {
	for _, token := range slices.Sorted(maps.Keys(k.turns)) {
		turn := k.turns[token]
		if time.Now().Before(turn.due) {
			continue
		}
		k.readCalls()
		k.readPrompts(k.r.claims[token])
		if k.turns[token] != turn || time.Now().Before(turn.due) {
			continue
		}
		checking := turn.c.role == claim.Role(k.facts.Role)
		if turn.live {
			k.live.served, k.live.ended = k.working(token), k.since()
		}
		old := false
		if k.every != nil && turn.prompt >= 0 {
			k.every(turn.c, k.prompts[turn.prompt])
		} else if turn.prompt >= 0 && takesWork(k.prompts[turn.prompt].class) {
			p := k.prompts[turn.prompt]
			old = strings.HasPrefix(p.class, "old")
			if old && k.row.silent {
				k.note("UNREPORTED the turn of %s in %s on %s ends with no report", p.token, p.session, p.delivery)
			} else {
				k.reportRun(turn.c, p)
			}
		}
		delete(k.turns, token)
		turn.c.endTurn()
		if checking {
			k.lastEnd = k.since()
			if old && k.oldEnd == 0 {
				k.oldEnd = k.lastEnd
			}
		}
		k.say("END of the turn of %s in %s", token, turn.c.session)
	}
}

func (k *takeRun) reportRun(c *stepClaimant, p takePrompt) {
	answer := takeAnswer{class: p.class, route: "daemon"}
	before := p.attempt
	if before == "" {
		before = k.facts.Attempt
	}
	if k.reported(before) {
		k.check("not-reported-before", false, "Dispatch's attempt %s already held a report when the agent of %s gave its own", before, p.delivery)
	}
	said, tester := "", k.facts.Role == string(claim.RoleTester)
	if tester {
		said = handoffReport(k.r.key, c.session, "test")
	}
	if strings.HasPrefix(p.class, "new-") {
		answer.route = "dispatch"
		receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, p.attempt, report.Submission{Launch: p.launch, BindingID: p.binding, Session: c.session,
			Facts: report.Facts{Summary: "the probes pass", Verdict: "pass", Commit: stepRecordsHead, Body: said}})
		answer.accepted = err == nil && receipt.ForLaunch(k.r.key, p.attempt, p.launch, c.session)
		answer.text = fmt.Sprintf("receipt %q for run %q launch %d in %q, %v", receipt.ID, receipt.Run, receipt.Launch, receipt.Session, err)
	} else {
		k.identities("just before the report of " + p.delivery)
		granted, status, refused := k.grant(c)
		answer.text = fmt.Sprintf("%d %s", status, refused)
		if granted != "" {
			req := api.HandoffCompleteRequest{GrantID: granted, Summary: "the probes pass", Verdict: "pass", Commit: stepRecordsHead}
			if tester {
				req.Report = said
			}
			status, body := k.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
			answer.accepted, answer.text = status == http.StatusOK, fmt.Sprintf("%d %.500s", status, body)
		}
	}
	answer.at = k.since()
	k.answers = append(k.answers, answer)
	k.note("REPORT of %s in %s on %s by the %s route: accepted %t: %s", c.token, c.session, p.delivery, answer.route, answer.accepted, answer.text)
	if !answer.accepted {
		k.identities("just after the refused report of " + p.delivery)
	}
}

func (k *takeRun) ownLaunch(from int) (takePrompt, string, bool) {
	for _, p := range k.prompts[from:] {
		if !strings.HasPrefix(p.class, "new-") {
			continue
		}
		rows := textRows(k.t, k.r.st.Pool(), `select 'task ' || task_key || ' attempt ' || attempt || ' launch ' || launch || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || session || ' process generation ' || process_generation
			from task_agent_launches where issue = $1 and attempt::text = $2 and launch::text = $3 and binding_id::text = $4 and claim_token = $5 and session = $6 and process_generation > 0`,
			k.r.key, p.attempt, fmt.Sprint(p.launch), p.binding, p.token, p.session)
		if len(rows) == 1 {
			return p, rows[0], true
		}
	}
	return takePrompt{}, "", false
}

func (k *takeRun) identities(when string) {
	pool := k.r.st.Pool()
	rows := textRows(k.t, pool, `select 'launch row ' || launch || ' of task ' || task_key || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || coalesce(nullif(session, ''), '-') || ' process generation ' || process_generation ||
		' settled ' || settled || ' ended ' || (ended_at is not null) from task_agent_launches where issue = $1 and attempt::text = $2 order by launch`, k.r.key, k.facts.Attempt)
	rows = append(rows, textRows(k.t, pool, `select 'claim ' || token || ' ' || state || ' session ' || coalesce(nullif(session, ''), '-') || ' generation ' || generation || ' process ' || (locator is not null) || ' plugin contract ' || plugin_contract
		from claims where issue = $1 and role = $2 order by token`, k.r.key, k.facts.Role)...)
	rows = append(rows, textRows(k.t, pool, `select 'message ' || delivery_id || ' on ' || claim_token || ' delivered ' || (delivered_at is not null) || ' prompted ' || prompted || ' confirmed ' || (confirmed_at is not null) || ' task launch ' || coalesce(task_launch::text, '-')
		from pending_task_deliveries order by claim_token`)...)
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	if err != nil {
		rows = append(rows, "Dispatch's workflow is unread: "+err.Error())
	}
	for _, attempt := range view.Attempts {
		if attempt.ID == k.facts.Attempt {
			rows = append(rows, attemptText(attempt))
		}
	}
	k.note("IDS %s, target attempt %s: %s", when, k.facts.Attempt, strings.Join(rows, "; "))
}

func attemptText(attempt dispatch.WorkflowAttempt) string {
	var launches []string
	for _, l := range attempt.Launches {
		launches = append(launches, fmt.Sprintf("#%d session %s binding %s retired %t", l.Number, cmp.Or(l.Session, "-"), cmp.Or(l.BindingID, "-"), l.Retired))
	}
	return fmt.Sprintf("Dispatch attempt %s of task %s role %s, plan version %d, current %t, started %t, reported %t, launches %q", attempt.ID, attempt.TaskKey, attempt.Definition.Role,
		attempt.PlanVersion, attempt.Current, attempt.StartedAt != nil, attempt.Report != nil, launches)
}

func (k *takeRun) snapshot(label string) map[string]bool {
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	if err != nil {
		k.note("SNAP %s: Dispatch's workflow is unread: %v", label, err)
	}
	for _, task := range view.Tasks {
		k.note("SNAP %s: Dispatch task %s key %s role %s state %s attempt %s, ready %t, launch ready %t at revision %d, cancelled %t", label, task.ID, task.Key, task.Role, stateText(task),
			cmp.Or(task.Attempt, "-"), task.Ready, task.LaunchReady, task.ReadinessRevision, task.Cancelled)
	}
	known := map[string]bool{}
	for _, attempt := range view.Attempts {
		known[attempt.ID] = true
		k.note("SNAP %s: %s", label, attemptText(attempt))
	}
	for _, query := range []string{
		`select 'launch row ' || launch || ' of attempt ' || attempt || ' task ' || task_key || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || coalesce(nullif(session, ''), '-') || ' process generation ' || process_generation ||
			' settled ' || settled || ' ended ' || (ended_at is not null) from task_agent_launches where issue = $1 order by task_key, attempt, launch`,
		`select 'take of task ' || task_key || ' at revision ' || readiness_revision || ' attempt ' || coalesce(attempt::text, '-') || ' refused ' || refused from task_take_requests where issue = $1 order by task_key, readiness_revision`,
		`select 'claim ' || token || ' ' || state || ' session ' || coalesce(nullif(session, ''), '-') || ' generation ' || generation || ' process ' || (locator is not null) || ' plugin contract ' || plugin_contract || ' failure ' || coalesce(nullif(failure, ''), '-')
			from claims where issue = $1 order by token`,
	} {
		for _, line := range textRows(k.t, k.r.st.Pool(), query, k.r.key) {
			k.note("SNAP %s: %s", label, line)
		}
	}
	if err != nil {
		return nil
	}
	return known
}

func stateText(task any) string {
	text, err := json.Marshal(task)
	if err != nil {
		return "unread"
	}
	var fields struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(text, &fields); err != nil {
		return "unread"
	}
	return cmp.Or(fields.State, "-")
}

func (k *takeRun) entries() []takeEntry {
	var entries []takeEntry
	for line := range strings.Lines(k.r.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		e := takeEntry{at: -1}
		e.level, _ = entry["level"].(string)
		e.msg, _ = entry["msg"].(string)
		e.claim, _ = entry["claim"].(string)
		if entry["error"] != nil {
			e.err = fmt.Sprint(entry["error"])
		}
		if text, _ := entry["time"].(string); text != "" {
			if logged, err := time.Parse(time.RFC3339Nano, text); err == nil {
				e.at = logged.Sub(k.booted)
			}
		}
		entries = append(entries, e)
	}
	return entries
}

func (k *takeRun) refusals(from time.Duration) []takeEntry {
	return slices.DeleteFunc(k.entries(), func(e takeEntry) bool {
		said := e.msg + " " + e.err
		return from > 0 && e.at < from || e.level != "WARN" && e.level != "ERROR" || !strings.Contains(said, fmt.Sprintf("role %q is undefined for %s", k.facts.Role, k.r.key))
	})
}

func (e takeEntry) String() string {
	return strings.TrimSpace(fmt.Sprintf("%s at +%s %s %s %s", e.level, tenths(e.at), e.claim, e.msg, e.err))
}

func entriesText(entries []takeEntry) string {
	if len(entries) == 0 {
		return "none"
	}
	return fmt.Sprintf("%d, the first %q and the last %q", len(entries), entries[0].String(), entries[len(entries)-1].String())
}

func (k *takeRun) checkLiveTurn() takeLive {
	if k.live == nil {
		k.check("live-turn", false, "no worker was connected in a turn")
		return takeLive{}
	}
	live := *k.live
	k.check("live-turn", live.served && live.cut == "" && live.ended > 0, "%s in %s was in its turn from +%s to +%s; the daemon held it in a turn just before the end %t; cut by %q",
		live.token, live.session, tenths(live.began), tenths(live.ended), live.served, live.cut)
	starts, prompts := 0, 0
	for _, l := range k.starts() {
		if live.ended == 0 || l.seen < live.ended {
			starts++
		}
	}
	for _, p := range k.prompts {
		if p.live {
			prompts++
		}
	}
	k.check("nothing-in-the-live-turn", starts == 0 && prompts == 0, "%d starts of the checking role and %d messages to it came before the turn ended", starts, prompts)
	return live
}

func (k *takeRun) sampleWriters() {
	if k.r == nil || k.every != nil {
		return
	}
	live := textRows(k.t, k.r.st.Pool(), `select token || ' generation ' || generation || ' process ' || coalesce(locator->>'incarnation', '-') from claims
		where issue = $1 and role = $2 and locator is not null and process_ended_generation is distinct from generation order by token`, k.r.key, k.facts.Role)
	for _, line := range live {
		k.liveOf[line] = true
	}
	shown := 0
	for _, c := range k.r.claims {
		if c.role == claim.Role(k.facts.Role) && !c.exited.Load() {
			shown++
		}
	}
	k.maxLive, k.maxShown = max(k.maxLive, len(live)), max(k.maxShown, shown)
}

func (k *takeRun) countWriters() {
	if k.every != nil {
		return
	}
	perClaim := map[claim.Token]int{}
	for _, l := range k.starts() {
		perClaim[l.spec.Claim]++
	}
	var starts []string
	for _, token := range slices.Sorted(maps.Keys(perClaim)) {
		starts = append(starts, fmt.Sprintf("%s %d", token, perClaim[token]))
	}
	texts, confirmed := k.texts(), 0
	for _, p := range texts {
		if !p.unconfirmed {
			confirmed++
		}
	}
	accepted := 0
	for _, a := range k.answers {
		if a.accepted {
			accepted++
		}
	}
	k.note("COUNTS processes of the %s: %d starts (%s); at most %d processes of the role at once in the store and %d stand-ins at once; processes seen %q; texts %d, of which %d confirmed; reports %d, of which %d accepted",
		k.facts.Role, len(k.starts()), strings.Join(starts, ", "), k.maxLive, k.maxShown, slices.Sorted(maps.Keys(k.liveOf)), len(texts), confirmed, len(k.answers), accepted)
	k.check("one-writer-at-a-time", k.maxLive <= 1 && k.maxShown <= 1 && len(perClaim) <= 1,
		"at most %d processes of the %s at once in the store, %d stand-ins at once, starts on %d claims; want at most one of each, on one claim", k.maxLive, k.facts.Role, k.maxShown, len(perClaim))
}

func (k *takeRun) lateSender() {
	held := func() []string {
		pool := k.r.st.Pool()
		rows := textRows(k.t, pool, `select delivery_id || ' pending on ' || claim_token || ' generation ' || generation || ' delivered ' || coalesce(extract(epoch from delivered_at)::text, '-') ||
			' confirmed ' || coalesce(extract(epoch from confirmed_at)::text, '-') || ' prompted ' || prompted || ' marked ' || (marked_by <> '') || ' text ' || md5(coalesce(task, '')) from pending_task_deliveries where claim_token = $1 order by delivery_id`, k.facts.Token)
		return append(rows, textRows(k.t, pool, `select 'outbox:' || id || ' start of ' || (payload->>'role') || ' pause ' || coalesce(payload->>'pause', '-') || ' generation ' || coalesce(payload->>'generation', '-') || ' text ' || md5(coalesce(payload->>'task', ''))
			from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1 order by id`, k.facts.Role)...)
	}
	kept := held()
	k.r.built.mu.Lock()
	address := k.r.built.address
	k.r.built.mu.Unlock()
	sh, err := ackedHello(k.t, address, countingHello(k.facts.EndedBoot))
	if err != nil {
		k.note("LATE the ended process of the old daemon was refused at its hello: %.200v", err)
	} else {
		k.note("LATE the ended process of the old daemon connected; it says that it began %s: %v", k.facts.Old.ID, sh.writer.WriteFrame(shimwire.AgentStart{DeliveryID: k.facts.Old.ID}))
		time.Sleep(2 * time.Second)
		_ = sh.conn.Close()
	}
	now := held()
	k.check("an-ended-sender-cannot-confirm", k.facts.EndedBoot != "" && slices.Equal(kept, now), "the ended process's boot token is known %t; the held rows were %q and are %q", k.facts.EndedBoot != "", kept, now)
}

func takeCrash(k *takeRun) {
	confirmed := func() []takePrompt {
		return slices.DeleteFunc(k.texts(), func(p takePrompt) bool { return p.unconfirmed })
	}
	k.until(k.row.watch-k.since(), func() bool { return len(confirmed()) > 0 })
	k.until(2*takeOnceOnlyWatch, func() bool { return !k.checking() && k.lastEnd > 0 && k.since()-k.lastEnd > takeOnceOnlyWatch })
	starts, texts := k.starts(), confirmed()
	k.check("the-process-crashed", k.crashed, "a process of the %s crashed after its start, before it confirmed its task: %t", k.facts.Role, k.crashed)
	k.check("every-start-resumes-the-original-conversation", len(starts) >= 2 && !slices.ContainsFunc(starts, func(l *takeLaunch) bool {
		return l.method != "Resume" || l.session != k.facts.Session || l.spec.Claim != claim.Token(k.facts.Token)
	}), "%s, want the start that crashed and one more, each a Resume of %s in %s", k.startsText(), k.facts.Token, k.facts.Session)
	k.check("one-confirmed-text-in-the-original-conversation", len(texts) == 1 && k.kept(texts[0]) && k.target(texts[0]),
		"%s, want the message %s or the brief of attempt %s confirmed once in %s", k.textsText(), k.facts.Old.ID, k.facts.Attempt, k.facts.Session)
	k.checkReport()
}

func (k *takeRun) checkReport() {
	if len(k.texts()) == 0 {
		k.note("SKIP report-accepted: no text came, so the agent had nothing to report")
		return
	}
	k.check("report-accepted", len(k.answers) == 1 && k.answers[0].accepted, "%s, want one that is accepted", k.answersText())
	k.checkReported(k.facts.Attempt)
}

func (k *takeRun) checkReported(attempt string) {
	began := k.since()
	k.check("report-in-dispatch", k.until(takeReportArrives, func() bool { return k.reported(attempt) }), "Dispatch's attempt %s holds a report %t, %s after the wait for it began", attempt, k.reported(attempt), tenths(k.since()-began))
}

func (k *takeRun) reported(attempt string) bool {
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	return err == nil && slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt && a.Report != nil })
}

func (k *takeRun) kept(p takePrompt) bool {
	return p.token == k.facts.Token && p.session == k.facts.Session
}

func (k *takeRun) target(p takePrompt) bool {
	return strings.HasPrefix(p.class, "old") && p.delivery == k.facts.Old.ID || strings.HasPrefix(p.class, "new-") && p.attempt == k.facts.Attempt
}

func (k *takeRun) working(token claim.Token) bool {
	return k.r.d.claim(token).InTurn && storedClaimState(k.t, k.r.st.Pool(), token) == supervise.StateWorking
}

func (k *takeRun) checking() bool {
	for _, turn := range k.turns {
		if turn.c.role == claim.Role(k.facts.Role) {
			return true
		}
	}
	return false
}

func (k *takeRun) starts() []*takeLaunch {
	return slices.DeleteFunc(slices.Clone(k.launches), func(l *takeLaunch) bool { return string(l.spec.Role) != k.facts.Role })
}

func (k *takeRun) texts() []takePrompt {
	return slices.DeleteFunc(slices.Clone(k.prompts), func(p takePrompt) bool { return p.class == "other" })
}

func (l *takeLaunch) String() string {
	return fmt.Sprintf("%s of %s generation %d in %s on %q as %s, seen at +%s, %s", l.method, l.spec.Claim, l.spec.Generation, l.session, l.spec.Model, l.spec.Role, tenths(l.seen), cmp.Or(l.outcome, "not served yet"))
}

func (k *takeRun) startsText() string {
	var said []string
	for _, l := range k.starts() {
		said = append(said, l.String())
	}
	return fmt.Sprintf("%d starts of the %s %q", len(said), k.facts.Role, said)
}

func (k *takeRun) textsText() string {
	var said []string
	for _, p := range k.texts() {
		said = append(said, fmt.Sprintf("%s text %s for attempt %q to %s in %s at +%s", p.class, p.delivery, p.attempt, p.token, p.session, tenths(p.at)))
	}
	return fmt.Sprintf("%d task texts came to the %s %q", len(said), k.facts.Role, said)
}

func (k *takeRun) answersText() string {
	var said []string
	for _, a := range k.answers {
		said = append(said, fmt.Sprintf("%s text by the %s route at +%s, accepted %t: %s", a.class, a.route, tenths(a.at), a.accepted, a.text))
	}
	return fmt.Sprintf("%d reports %q", len(said), said)
}

func tenths(d time.Duration) time.Duration { return d.Round(100 * time.Millisecond) }

func (k *takeRun) since() time.Duration { return time.Since(k.booted) }

func (k *takeRun) note(format string, args ...any) {
	at := "before the boot"
	if !k.booted.IsZero() {
		at = "+" + tenths(k.since()).String()
	}
	fmt.Printf("NEW [%s] %s %s\n", k.id, at, strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " "))
}

func (k *takeRun) say(format string, args ...any) {
	limit := 45
	if k.row.silent {
		limit = 90
	}
	if k.lines++; k.lines < limit {
		k.note(format, args...)
	} else if k.lines == limit {
		k.note("CUT the running lines of this row stop here; its checks go on")
	}
}

func (k *takeRun) fail() {
	k.rig = k.rig || !k.own && k.t.Failed()
	k.own = true
	k.t.Fail()
}

func (k *takeRun) check(name string, ok bool, format string, args ...any) {
	result := "PASS"
	if k.frozen {
		k.note("AFTER THE FROZEN VERDICT "+name+" %t: "+format, append([]any{ok}, args...)...)
		return
	}
	if !ok {
		result = "FAIL"
		k.failed = append(k.failed, name)
		k.fail()
	}
	k.note("CHECK "+result+" "+name+": "+format, args...)
}

func (k *takeRun) cannotSay(name, format string, args ...any) {
	if k.frozen {
		k.note("AFTER THE FROZEN VERDICT, NOT PROVEN "+name+": "+format, args...)
		return
	}
	k.unproven = append(k.unproven, name)
	k.fail()
	k.note("CHECK NOT PROVEN "+name+": "+format, args...)
}

func (k *takeRun) settle() {
	if k.settled {
		return
	}
	k.settled = true
	unserved := func(l *takeLaunch) bool { return l.outcome == "" && string(l.spec.Role) == k.facts.Role }
	k.until(10*time.Second, func() bool { return !slices.ContainsFunc(k.launches, unserved) })
	for _, l := range k.launches {
		switch {
		case unserved(l):
			k.check("launch-served", false, "%s: %s", l, l.wait)
		case l.outcome == "":
			k.note("NOTE a launch of another role is still unserved: %s: %s", l, l.wait)
		}
	}
	imported, err := store.ReadTaskWorkflowImport(context.Background(), k.r.st.Pool(), k.r.key)
	k.check("import-sealed", err == nil && imported.Imported, "the import of %s is sealed %t, %v", k.r.key, imported.Imported, err)
}

func (k *takeRun) finish() {
	k.settle()
	k.countWriters()
	for _, role := range slices.Sorted(maps.Keys(k.others)) {
		k.note("OTHER %d messages to the %s, not counted", k.others[role], role)
	}
	k.identities("at the end")
	quiet := []string{"the Envoy listener answers 404", "controller not registered", "every pane runs as this daemon's own Unix user", "capability "}
	times, first := map[string]int{}, []takeEntry(nil)
	for _, e := range k.entries() {
		contract := e.claim == k.facts.Token && strings.Contains(e.msg, "plugin contract")
		if e.level != "WARN" && e.level != "ERROR" && !contract || slices.ContainsFunc(quiet, func(noise string) bool { return strings.Contains(e.msg, noise) }) {
			continue
		}
		said := e.level + e.claim + e.msg + e.err
		if times[said]++; times[said] == 1 {
			first = append(first, e)
		}
	}
	for _, e := range first[:min(len(first), 20)] {
		k.note("LOG %d times, first %.600s", times[e.level+e.claim+e.msg+e.err], e)
	}
	k.finished = true
}

func (k *takeRun) verdict() {
	k.rig = k.rig || !k.own && k.t.Failed()
	result := "GREEN"
	switch {
	case len(k.failed) > 0:
		result = "RED"
	case !k.finished:
		result = "NOT RUN TO ITS END"
	case len(k.unproven) > 0:
		result = "NOT PROVEN"
	case k.rig:
		result = "RED, by an error of the rig itself"
	}
	original := ""
	if k.row.silent {
		original = "; original stage " + cmp.Or(k.original, "NOT RUN")
		if k.original == "RED" && k.row.fileModel == "" {
			original += ", the import fault this row expects"
		}
	}
	k.note("VERDICT %s%s; failed %q; not proven %q; known faults %q; ran to its end %t; error of the rig or a stop %t: %s", result, original, k.failed, k.unproven, k.known, k.finished, k.rig, k.row.name)
	if out := os.Getenv("UPGRADE_OUT"); out != "" && k.r != nil {
		name := filepath.Join(filepath.Dir(out), "mainwatch", "u"+k.id+".daemon.log")
		k.note("DAEMON LOG in %s: %v", name, os.WriteFile(name, []byte(k.r.logs.String()), 0o644))
	}
}

func copyDatabase(t *testing.T, from string) string {
	t.Helper()
	ctx := context.Background()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name, err := testdb.RandomName("upgraded")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `create database "`+name+`" template `+from); err != nil {
		t.Fatalf("copy %s: %v", from, err)
	}
	dsn, err := testdb.DatabaseURL(server, name)
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

type absenceProvingRuntime struct{ *fake.Runtime }

func (absenceProvingRuntime) TaskProcessMissProvesAbsence() bool { return true }

func upgradeRuntimeTune(o *overrides) {
	if os.Getenv("UPGRADE_PROVES_ABSENCE") == "" {
		return
	}
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, err := build(ctx, listener, address, apps, roleApps, repository, st, cached, held)
		if f, ok := rt.(*fake.Runtime); ok {
			return absenceProvingRuntime{f}, err
		}
		return rt, err
	}
}
