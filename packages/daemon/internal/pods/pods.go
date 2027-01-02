package pods

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const (
	WakeDelivery      = "delivery"
	WakeChecks        = "checks"
	WakeRoleMessage   = "role_message"
	WakeAgentMessage  = "agent_message"
	WakeFollowedTopic = "followed_topic"
	WakePause         = "pause"
	WakeWaitTime      = "wait_time"
)

const RetroWakeWindow = time.Hour

type builtSQL string

var retroWakeInterval = builtSQL(secondsInterval(RetroWakeWindow))

func secondsInterval(d time.Duration) string {
	return "interval '" + strconv.FormatInt(int64(d/time.Second), 10) + " seconds'"
}

func LegacyRetroWakeHoldsSQL(root, now string) string {
	return `exists (select 1 from retro_lifecycles r
		where r.tree = ` + root + ` and r.opened_at is not null
		  and (r.ended_at is null or r.ended_at >= ` + now + ` - ` + string(retroWakeInterval) + `))`
}

func NativeRetroPodHoldsSQL(root, now string) string {
	return `exists (
		select 1 from (` + NativeRetroLaunchesSQL(root) + `) launch
		where launch.closed and (launch.active or launch.pending or launch.expires > ` + now + `
		    or (launch.ended is null and launch.observed > ` + now + ` - ` + string(retroWakeInterval) + `)))`
}

// NativeRetroLaunchesSQL returns the bound processes of the current verified Close.
func NativeRetroLaunchesSQL(root string) string {
	latest := `not exists (select 1 from task_agent_launches newer
		where newer.issue = l.issue and newer.attempt = l.attempt and newer.launch > l.launch)`
	return `select r.closed_at, retro_root.generation, l.attempt, l.binding_id, l.session, l.retro_exited_at as ended,
		    l.retro_exit_observed_at as observed, coalesce((` + nativeRetroProcessHeld + `), false) and
		        l.ended_at is null and l.retro_exited_at is null and l.retro_exit_observed_at is null as active,
		    l.retro_exited_at is null and l.retro_exit_observed_at is null and l.ended_at is null and
		        (` + nativeRetroProcessHeld + `) is not true as pending,
		    coalesce(l.retro_exited_at + ` + string(retroWakeInterval) + `,
		        case when l.retro_finding_close_at = r.closed_at then l.retro_finding_until end) as expires,
		    case when l.retro_finding_close_at = r.closed_at then l.retro_finding_until end as copy_until,
		    (retro_root.status = 'done' and retro_root.dispatch_status = 'done' and retro_root.stopped_by = '') as closed
		from native_retros_at_close r
		join issues retro_root on retro_root.key = r.issue and retro_root.closed_on_checks_at = r.closed_at
		join task_issue_custody team on team.issue = r.issue and team.team_run = r.team_run
		join task_agent_launches l on l.issue = r.issue and l.attempt = r.attempt and l.team_run = r.team_run and l.task_key = r.task_key
		join claims architect on architect.token = r.architect and architect.session = r.session
			and architect.issue = retro_root.key and architect.tree = retro_root.tree
		left join claims worker on worker.token = l.claim_token and worker.issue = retro_root.key and worker.tree = retro_root.tree
		where retro_root.key = ` + root + ` and retro_root.key = retro_root.tree and retro_root.parent is null
		  and l.session <> '' and l.process_locator is not null and l.process_generation > 0
		  and (` + latest + `)
		  and not exists (select 1 from tree_lifecycles t
			where t.tree = retro_root.key and t.project = lower(retro_root.project) and t.cleanup_started)
		  and (l.retro_exited_at is not null or l.retro_exit_observed_at is not null or (l.ended_at is null and (
		       (` + nativeRetroProcessHeld + `)
		       or exists (select 1 from outbox owed where owed.issue = l.issue and owed.kind = '` + workerevent.NativeRetroExitCheckKind + `'
		           and owed.payload->>'bindingID' = l.binding_id::text
		           and owed.payload->>'generation' = l.process_generation::text))))`
}

// NativeRetroPublicationMatchesSQL keeps a publication on its side of a session's launch boundary.
func NativeRetroPublicationMatchesSQL(launch, root, publishedAt string) string {
	return `not exists (select 1 from task_agent_launches previous
		where previous.issue = ` + root + ` and previous.session = ` + launch + `.session
		  and previous.binding_id <> ` + launch + `.binding_id
		  and coalesce(previous.retro_exited_at, previous.retro_exit_observed_at, previous.execution_ended_at,
		      previous.ended_at, 'infinity'::timestamptz) >= ` + publishedAt + `)
		and not exists (select 1 from native_retros_at_close prior
		  where prior.issue = ` + root + ` and prior.attempt = ` + launch + `.attempt
		    and prior.closed_at < ` + launch + `.closed_at and ` + publishedAt + ` < ` + launch + `.closed_at)`
}

const nativeRetroProcessHeld = `worker.session = l.session and worker.generation = l.process_generation
	and worker.locator = l.process_locator and worker.process_ended_generation is distinct from worker.generation`

type IdleClaim struct {
	Token              claim.Token
	Role               claim.Role
	State              supervise.ClaimState
	HasProcess         bool
	LastStartRow       int64
	LastTurnAt         time.Time
	LastTurnStart      time.Time
	ActivityAt         time.Time
	ActivityBackground bool
	ActivityKinds      []string
}

func (c IdleClaim) Live() bool {
	switch c.State {
	case supervise.StateQueued, supervise.StateFailed, supervise.StateExhausted:
		return false
	}
	return true
}

type IdleRoot struct {
	Phase       phase.Phase
	Status      string
	Generation  uint64
	LingerUntil *time.Time
}

const StartWaitsForPodPrefix = "the start waits for its issue's pod: "

func StartWaitsForPodSQL(row string) string {
	return `(` + row + `.kind = 'supervise' and ` + row + `.payload->>'op' = 'start' and ` + row + `.awaits_pod_since is not null)`
}

func RunPhase(kind string, role claim.Role) (phase.Phase, bool) {
	switch kind {
	case "retro":
		return phase.Retro, true
	case "merge":
		return phase.Merging, true
	case "step":
		switch role {
		case "":
			return "", false
		case claim.RoleArchitect:
			return phase.Accepting, true
		}
		return plan.RunsAs(string(role)), true
	}
	return "", false
}

var legionStepRoles = builtSQL("'" + strings.Join([]string{string(claim.RolePlanner), string(claim.RoleImplementer),
	string(claim.RoleTester), string(claim.RoleReviewer), "acceptance"}, "', '") + "'")

func StepRoleSQL(key, generation string) string {
	return `coalesce((select s.role from retained_tasks t join retained_roles s on s.issue = t.issue and s.generation = t.generation
		and s.task = t.task and s.position = t.position
		where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.running_kind = 'step' and s.role not in (` + string(legionStepRoles) + `)
		and t.state in ('running', 'held') and t.step_wait = '' order by t.task limit 1), '')`
}

type RunningRow struct {
	Task            string `json:"task"`
	Held            bool   `json:"held"`
	Kind            string `json:"kind"`
	Position        int    `json:"position"`
	Role            string `json:"role"`
	Key             string `json:"key"`
	Agent           string `json:"agent"`
	At              int    `json:"at"`
	OfAnotherRole   bool   `json:"of_another_role"`
	Lead            string `json:"lead"`
	AgentWaitEffect int64  `json:"agent_wait_effect"`
}

func RunningColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state in ('running', 'held') and t.step_wait = ''`, `t.task collate "C"`)
}

func JoinedReviewColumn(key, generation string) string {
	return `case when exists (select 1 from retained_roles p where p.issue = ` + key + ` and p.generation = ` + generation + ` and p.together) then ` +
		`(select array_agg(t.task order by t.task) from retained_tasks t ` +
		`where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.state in ('running', 'held') and t.running_kind = 'step' ` +
		`and exists (select 1 from retained_roles j where j.issue = t.issue and j.generation = t.generation and j.task = t.task ` +
		`and j.position = t.position + 1 and j.together) ` +
		`and exists (select 1 from retained_roles s where s.issue = t.issue and s.generation = t.generation and s.task = t.task ` +
		`and s.role = 'reviewer' and ` + joinedToPlaceSQL + `)) end`
}

const joinedToPlaceSQL = `(s.position >= t.position and not exists (select 1 from retained_roles g where g.issue = t.issue ` +
	`and g.generation = t.generation and g.task = t.task and g.position > t.position and g.position <= s.position and not g.together))`

func StoppedColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'stopped'`, `t.task`)
}

func ActsColumn(key, generation string) string {
	return stepsColumn(key, generation, `true`, `t.task`)
}

func AgentWaitersColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'running' and t.step_wait = 'agent'`, `t.step_wait_since, t.task`)
}

func stepsColumn(key, generation, which, order string) string {
	return (`case when exists (select 1 from issue_plans p where p.issue = ` + key + ` and p.generation = ` + generation + `) then ` +
		`coalesce((with task_steps as materialized (`) +
		(`select t.issue, t.generation, t.task, t.state, t.running_kind, t.position, t.step_wait_since, t.agent_wait_effect,
			a.role, a.agent_key, a.agent, a.position as at,
			case when t.running_kind = 'step' then coalesce((select l.role from retained_roles l
			where l.issue = t.issue and l.generation = t.generation and l.task = t.task and l.position = t.position), '') else '' end as lead
			from retained_tasks t left join lateral (select s.role, s.agent_key, s.agent, s.position from retained_roles s
			where s.issue = t.issue and s.generation = t.generation and s.task = t.task
			and (t.running_kind = 'step' and ` + joinedToPlaceSQL + ` and not s.position = any(t.join_reported)
			or t.running_kind = 'retro' and s.type = 'implementation' `) +
		(`and not exists (select 1 from retained_roles r where r.issue = t.issue and r.generation = t.generation and r.task = t.task
			and r.type = 'implementation' and r.position > s.position))) a on true
			where t.issue = ` + key + ` and t.generation = ` + generation + ` and ` + which +
			` and (t.running_kind in ('retro', 'merge') or t.running_kind = 'step' and a.role is not null)),
			` + AgentRolesCTE("task_steps") + ` `) +
		(`select json_agg(json_build_object('task', t.task, 'held', t.state = 'held', 'kind', t.running_kind,
			'position', t.position, 'role', coalesce(t.role, ''), 'key', coalesce(t.agent_key, ''), 'agent', coalesce(t.agent, ''),
			'at', coalesce(t.at, 0), 'lead', t.lead, 'agent_wait_effect', t.agent_wait_effect, 'of_another_role', coalesce(` + OfAnotherRoleSQL("t") +
			`, false)) order by ` + order + `, t.at)
			from task_steps t ` + AgentRoleJoinSQL("t") + `), '[]') end`)
}

func ClaimNameReserved(name claim.Agent, role claim.Role) bool {
	if name == "" || name == claim.Agent(role) {
		return false
	}
	return slices.Contains(claim.Roles, claim.Role(name))
}

func AgentRoleSQL(step string) string {
	token := (`'legion-' || (select regexp_replace(lower(agent_issue.project), '[^a-z0-9]', '', 'g') from issues agent_issue ` +
		`where agent_issue.key = ` + step + `.issue) || '-' || lower(` + step + `.issue) || '-' || `) + step + `.agent`
	return (`coalesce((select nullif(agent_claim.role, '') from claims agent_claim where agent_claim.token = ` + token + `), `) +
		(`(select agent_step.role from retained_roles agent_step where agent_step.issue = ` + step + `.issue ` +
			`and agent_step.generation = ` + step + `.generation and agent_step.agent = ` + step + `.agent ` +
			`and agent_step.agent_key <> 'owner' order by agent_step.task collate "C", agent_step.position limit 1))`)
}

func AgentRolesSQL(steps string) string {
	return (`select agent.issue, agent.generation, agent.agent, ` + AgentRoleSQL("agent") + ` as role `) +
		(`from (select distinct issue, generation, agent from ` + steps + ` where agent <> '' and agent_key <> 'owner') agent`)
}

func AgentRolesCTE(steps string) string {
	return `agent_roles as materialized (` + AgentRolesSQL(steps) + `)`
}

func AgentRoleJoinSQL(step string) string {
	return (`left join agent_roles agent_role on agent_role.issue = ` + step + `.issue`) +
		(` and agent_role.generation = ` + step + `.generation and agent_role.agent = ` + step + `.agent`)
}

func OfAnotherRoleSQL(step string) string {
	return (`(` + step + `.agent <> '' and ` + step + `.agent_key <> 'owner' and `) +
		(step + `.role <> agent_role.role)`)
}

func DecodeRunning(raw []byte) (rows []RunningRow, planned bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, false, fmt.Errorf("decode the plan rows %s: %w", raw, err)
	}
	for i := range rows {
		row := &rows[i]
		row.OfAnotherRole = row.OfAnotherRole ||
			ClaimNameReserved(plan.StoredAgentName(row.Key, claim.Agent(row.Agent)), claim.Role(row.Role))
	}
	return rows, true, nil
}

type StepStanding struct {
	Phase    phase.Phase
	HeldFrom phase.Phase
	Planned  bool
	Running  []RunningRow
}

type IdleView struct {
	Issue   string
	Project string
	Tree    string
	Found   bool
	StepStanding
	Status             string
	Generation         uint64
	LingerUntil        *time.Time
	Root               IdleRoot
	Claims             []IdleClaim
	Waiting            bool
	RoleStopQueued     bool
	IssueSuspendQueued bool
	CheckLookOpen      bool
	PodUID             string
	Paused             bool
	Holding            bool
	RetroHolds         bool
	CheckOpen          bool
}

func (v IdleView) IsRoot() bool { return v.Issue == v.Tree }

type Standing struct {
	Phase      phase.Phase
	Status     string
	Lingers    bool
	RetroHolds bool
	CheckOpen  bool
}

func (v IdleView) Standing() Standing {
	return Standing{Phase: v.Phase, Status: v.Status, Lingers: v.LingerUntil != nil, RetroHolds: v.RetroHolds, CheckOpen: v.CheckOpen}
}

func (v IdleView) RootStanding() Standing {
	return Standing{Phase: v.Root.Phase, Status: v.Root.Status, Lingers: v.Root.LingerUntil != nil}
}

func (s Standing) InWorkflow(outOfWorkflow func(status string) bool) bool {
	return !outOfWorkflow(s.Status) && s.Phase != phase.Done
}

func InWorkflowNotLingering(issue, root Standing, outOfWorkflow func(status string) bool) bool {
	check := issue.CheckOpen && (issue.Phase == phase.Verifying || !issue.InWorkflow(outOfWorkflow))
	return check || issue.RetroHolds || issue.live(outOfWorkflow) && root.live(outOfWorkflow)
}

func (s Standing) live(outOfWorkflow func(status string) bool) bool {
	return s.InWorkflow(outOfWorkflow) && !s.Lingers
}

func (v IdleView) NewestTurnStart() time.Time {
	var newest time.Time
	for _, c := range v.Claims {
		if c.LastTurnStart.After(newest) {
			newest = c.LastTurnStart
		}
	}
	return newest
}
