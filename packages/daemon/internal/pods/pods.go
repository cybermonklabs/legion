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
)

const (
	WakeDelivery      = "delivery"
	WakeChecks        = "checks"
	WakeRoleMessage   = "role_message"
	WakeAgentMessage  = "agent_message"
	WakeFollowedTopic = "followed_topic"
	WakeBackstop      = "backstop"
	WakePause         = "pause"
	WakeWaitTime      = "wait_time"
)

const RetroWakeWindow = time.Hour

type builtSQL string

var retroWakeInterval = builtSQL(secondsInterval(RetroWakeWindow))

func secondsInterval(d time.Duration) string {
	return "interval '" + strconv.FormatInt(int64(d/time.Second), 10) + " seconds'"
}

func RetroWakeHoldsSQL(root, now string) string {
	return `exists (select 1 from run_retros rw where rw.tree = ` + root + ` and rw.opened_at is not null
		and (rw.ended_at is null or rw.ended_at >= ` + now + ` - ` + string(retroWakeInterval) + `))`
}

type IdleClaim struct {
	Token                  claim.Token
	Role                   claim.Role
	WorkTask               string
	WorkRole               claim.Role
	WorkPhase              phase.Phase
	State                  supervise.ClaimState
	PluginContract         int
	HasProcess             bool
	SuspendedBy            supervise.SuspendSource
	ServingGeneration      uint64
	ServingEntry           int64
	RowEntry               int64
	RowCompleted           bool
	WaitStanding           bool
	MergeForwardHeld       bool
	MergedInMerging        bool
	LastStartRow           int64
	LastTurnAt             time.Time
	LastTurnStart          time.Time
	ActivityAt             time.Time
	ActivityBackground     bool
	ActivityKinds          []string
	ActivityNextReminderAt time.Time
	UpdateRound            string
	UpdatedAt              time.Time
}

func (c *IdleClaim) ReadServing(of supervise.Claim, generation uint64, at phase.Phase) {
	role := c.Role
	if c.WorkTask != "" {
		role = c.WorkRole
	}
	c.ServingGeneration, c.ServingEntry = of.ServingAt(generation, at, role)
}

func (c IdleClaim) Live() bool {
	switch c.State {
	case supervise.StateFailed, supervise.StateRetired, supervise.StateSuspended:
		return false
	}
	return true
}

func (c IdleClaim) SuspensionHolds() bool {
	return c.State == supervise.StateSuspended && c.SuspendedBy.Holds()
}

type IdleRoot struct {
	Phase          phase.Phase
	Status         string
	Generation     uint64
	LingerUntil    *time.Time
	AwaitingPerson bool
	Answered       bool
}

type PodWaitingStart struct {
	Role claim.Role
	Slot claim.Agent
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
	return `coalesce((select s.role from plan_tasks t join plan_steps s on s.issue = t.issue and s.generation = t.generation
		and s.task = t.task and s.position = t.position
		where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.running_kind = 'step' and s.role not in (` + string(legionStepRoles) + `)
		and (t.state in ('running', 'held') and t.step_wait = '' or t.state = 'stopped') order by t.state = 'stopped', t.task limit 1), '')`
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
	return `case when exists (select 1 from plan_steps p where p.issue = ` + key + ` and p.generation = ` + generation + ` and p.together) then ` +
		`(select array_agg(t.task order by t.task) from plan_tasks t ` +
		`where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.state in ('running', 'held') and t.running_kind = 'step' ` +
		`and exists (select 1 from plan_steps j where j.issue = t.issue and j.generation = t.generation and j.task = t.task ` +
		`and j.position = t.position + 1 and j.together) ` +
		`and exists (select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task ` +
		`and s.role = 'reviewer' and ` + joinedToPlaceSQL + `)) end`
}

const joinedToPlaceSQL = `(s.position >= t.position and not exists (select 1 from plan_steps g where g.issue = t.issue ` +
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
			case when t.running_kind = 'step' then coalesce((select l.role from plan_steps l
			where l.issue = t.issue and l.generation = t.generation and l.task = t.task and l.position = t.position), '') else '' end as lead
			from plan_tasks t left join lateral (select s.role, s.agent_key, s.agent, s.position from plan_steps s
			where s.issue = t.issue and s.generation = t.generation and s.task = t.task
			and (t.running_kind = 'step' and ` + joinedToPlaceSQL + ` and not s.position = any(t.join_reported)
			or t.running_kind in ('retro', 'merge') and s.type = 'implementation' `) +
		(`and not exists (select 1 from plan_steps r where r.issue = t.issue and r.generation = t.generation and r.task = t.task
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
		(`(select agent_step.role from plan_steps agent_step where agent_step.issue = ` + step + `.issue ` +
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
	Status               string
	Generation           uint64
	LingerUntil          *time.Time
	Root                 IdleRoot
	Claims               []IdleClaim
	Waiting              bool
	WaitingStarts        []PodWaitingStart
	HeldFor              string
	RoleStopQueued       bool
	IssueSuspendQueued   bool
	CheckLookOpen        bool
	Releasing            bool
	WorkspaceCheckQueued bool
	Declined             IdleDecline
	PodUID               string
	KeptVolume           bool
	Paused               bool
	PauseHeld            bool
	PauseUnused          bool
	PauseRolesOnly       []claim.Role
	PauseStops           PauseStopPods
	Holding              bool
	RetroHolds           bool
	CheckOpen            bool
}

func (v IdleView) IsRoot() bool { return v.Issue == v.Tree }

func (v IdleView) PauseStopCovers() bool { return v.PauseStops.Covers(v.PodUID) }

type PauseStopPods struct {
	Pods    []string
	Unbound bool
}

func (p PauseStopPods) With(pod string) PauseStopPods {
	if pod == "" {
		p.Unbound = true
	} else if at, found := slices.BinarySearch(p.Pods, pod); !found {
		p.Pods = slices.Insert(slices.Clip(p.Pods), at, pod)
	}
	return p
}

func (p PauseStopPods) Merge(other PauseStopPods) PauseStopPods {
	for _, pod := range other.Pods {
		p = p.With(pod)
	}
	p.Unbound = p.Unbound || other.Unbound
	return p
}

func (p PauseStopPods) Covers(pod string) bool {
	return pod != "" && (p.Unbound || slices.Contains(p.Pods, pod))
}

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

func (v IdleView) QuietSince() (time.Time, bool) {
	var newest time.Time
	for _, c := range v.Claims {
		if c.UpdatedAt.After(newest) {
			newest = c.UpdatedAt
		}
	}
	return newest, !newest.IsZero()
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

const (
	DeclineUnpushedWork      = "unpushed_work"
	DeclineWorkspaceUnread   = "workspace_unread"
	DeclineWorkspaceNoReader = "workspace_no_reader"
)

const DeclineUnreadRetry = time.Hour

type ReleaseConfirmation struct {
	ID         int64
	PodUID     string
	StartedRow int64
	TurnStart  time.Time
}

func (c ReleaseConfirmation) Holds(pod string, claims []IdleClaim) bool {
	if c.ID == 0 || c.PodUID == "" || c.PodUID != pod {
		return false
	}
	for _, held := range claims {
		if held.HasProcess {
			switch held.State {
			case supervise.StateReady, supervise.StateIdle, supervise.StateSuspended, supervise.StateFailed, supervise.StateRetired:
			default:
				return false
			}
		}
		if held.LastStartRow > c.StartedRow || held.LastTurnStart.After(c.TurnStart) {
			return false
		}
	}
	return true
}

type IdleDecline struct {
	At             time.Time
	CheckedAt      time.Time
	Reason         string
	StartedRow     int64
	PodUID         string
	Work           bool
	LaunchWaitTold bool
	Confirmation   ReleaseConfirmation
}

func (d IdleDecline) Stands(v IdleView, now time.Time) bool {
	if d.At.IsZero() || d.podMoved(v) || d.RetryDue(now) || d.Confirmed(v) {
		return false
	}
	for _, c := range v.Claims {
		if d.StartedSince(c.LastStartRow) || c.Live() && d.TurnedSince(c.LastTurnStart) {
			return false
		}
	}
	return true
}

func (d IdleDecline) HoldsUnpushedWork(v IdleView) bool {
	if d.At.IsZero() || !(d.Work || d.Reason == DeclineUnpushedWork) || d.podMoved(v) {
		return false
	}
	for _, c := range v.Claims {
		if d.StartedSince(c.LastStartRow) || d.TurnedSince(c.LastTurnStart) {
			return false
		}
	}
	return true
}

func (d IdleDecline) StartedSince(startRow int64) bool { return startRow > d.StartedRow }

func (d IdleDecline) TurnedSince(turnStart time.Time) bool { return turnStart.After(d.Checked()) }

func (d IdleDecline) CheckedSince(at time.Time) bool { return !d.Checked().Before(at) }

func (d IdleDecline) RetryDue(now time.Time) bool {
	return d.Reason == DeclineWorkspaceUnread && !now.Before(d.Checked().Add(DeclineUnreadRetry))
}

func (d IdleDecline) Confirmed(v IdleView) bool {
	return d.Reason == DeclineWorkspaceNoReader && !d.Work && d.PodUID != "" && v.PodUID == d.PodUID &&
		d.Confirmation.Holds(d.PodUID, v.Claims)
}

func (d IdleDecline) podMoved(v IdleView) bool {
	return d.PodUID != "" && v.PodUID != "" && d.PodUID != v.PodUID
}

func (d IdleDecline) Checked() time.Time {
	if d.CheckedAt.Before(d.At) {
		return d.At
	}
	return d.CheckedAt
}
