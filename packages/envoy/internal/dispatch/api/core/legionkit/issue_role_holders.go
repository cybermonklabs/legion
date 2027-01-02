package legionkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

type IssueRoleHolderSetEntry struct {
	Role      string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session   string `json:"session" required:"true"`
	Claim     string `json:"claim,omitempty"`
	WorksStep bool   `json:"works_step,omitempty"`
}

type IssueRoleHolderSetRecord struct {
	Role         string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session      string    `json:"session"`
	Claim        string    `json:"claim"`
	WorksStep    bool      `json:"works_step"`
	RecordedAt   time.Time `json:"recorded_at"`
	DaemonProven bool      `json:"-" dispatch:"private"`
}

type IssueRoleHolderSet struct {
	Issue   string                     `json:"issue"`
	Holders []IssueRoleHolderSetRecord `json:"holders"`
}

type IssueRoleHolderSetInput struct {
	Holders *[]IssueRoleHolderSetEntry `json:"holders" required:"true"`
	Actor   *model.Actor               `json:"actor"`
}

func (in IssueRoleHolderSetInput) Sorted() IssueRoleHolderSetInput {
	if in.Holders == nil {
		return in
	}
	holders := append([]IssueRoleHolderSetEntry(nil), *in.Holders...)
	slices.SortFunc(holders, func(a, b IssueRoleHolderSetEntry) int {
		return CompareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return IssueRoleHolderSetInput{Holders: &holders, Actor: in.Actor}
}

func (set IssueRoleHolderSet) AsInput(actor *model.Actor) IssueRoleHolderSetInput {
	holders := make([]IssueRoleHolderSetEntry, len(set.Holders))
	for index, holder := range set.Holders {
		holders[index] = IssueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep}
	}
	return IssueRoleHolderSetInput{Holders: &holders, Actor: actor}
}

func UnprovenRoleHolderNotice(issue, role, session string) string {
	return fmt.Sprintf("Dispatch has no proof that the daemon published session %s as %s of %s. The daemon must republish %s's role holders with its own credential.", session, role, issue, issue)
}

const roleHolderEligibleSQL = `(not p.proven_sessions or h.daemon_proven)`

type IssueActorRole struct {
	Role, Project, UnprovenRole, Claim string `json:"-" dispatch:"private"`
	Unproven                           bool   `json:"-" dispatch:"private"`
	DaemonProven                       bool   `json:"-" dispatch:"private"`
}

func ReadIssueActorRole(ctx context.Context, q core.Queryer, issueKey string, actor model.Actor) (IssueActorRole, error) {
	session := core.SessionOf(actor)
	if session == "" {
		return IssueActorRole{}, nil
	}
	var held IssueActorRole
	var provenSessions, holderEligible bool
	err := q.QueryRow(ctx, `
		select p.key, p.proven_sessions, coalesce(h.role, ''), coalesce(h.claim, ''), coalesce(`+roleHolderEligibleSQL+`, false), coalesce(h.daemon_proven, false)
		from issues i
		join projects p on p.key = i.project_key
		left join issue_role_session_holders h on h.issue_key = i.key and h.session = $2
		where i.key = $1
	`, issueKey, session).Scan(&held.Project, &provenSessions, &held.Role, &held.Claim, &holderEligible, &held.DaemonProven)
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueActorRole{}, nil
	}
	if err != nil {
		return IssueActorRole{}, fmt.Errorf("read the role that a session holds on %s: %w", issueKey, err)
	}
	switch {
	case provenSessions && !actor.Proven:
		held.Role, held.Unproven = "", true
	case !holderEligible:
		held.Role, held.UnprovenRole = "", held.Role
	}
	return held, nil
}

const issueRoleHolderSetStatement = `
	select i.key, coalesce((select r.revision from issue_role_holder_revisions r where r.issue_key = i.key), 0),
		h.role, h.session, h.claim, h.works_step, h.recorded_at, coalesce(h.daemon_proven, false)
	from issues i
	left join issue_role_session_holders h on h.issue_key = i.key
	where i.key = $1
	order by array_position($2::text[], h.role) nulls last, h.role collate "C", h.session collate "C"
`

// ReadIssueRoleHolderSet reads the stored set of issueKey's role holders, and says whether the
// issue exists.
func ReadIssueRoleHolderSet(ctx context.Context, q store.Queryer, issueKey string) (IssueRoleHolderSet, bool, error) {
	set, _, found, err := ReadIssueRoleHolderSetRevised(ctx, q, issueKey)
	return set, found, err
}

// ReadIssueRoleHolderSetRevised is ReadIssueRoleHolderSet with the revision of the set's fold.
func ReadIssueRoleHolderSetRevised(ctx context.Context, q store.Queryer, issueKey string) (IssueRoleHolderSet, int64, bool, error) {
	rows, err := q.Query(ctx, issueRoleHolderSetStatement, issueKey, legionclaim.Roles)
	if err != nil {
		return IssueRoleHolderSet{}, 0, false, err
	}
	defer rows.Close()
	read := IssueRoleHolderSet{Holders: []IssueRoleHolderSetRecord{}}
	var revision int64
	found := false
	for rows.Next() {
		var role, session, claim *string
		var worksStep *bool
		var daemonProven bool
		var recordedAt *time.Time
		if err := rows.Scan(&read.Issue, &revision, &role, &session, &claim, &worksStep, &recordedAt, &daemonProven); err != nil {
			return IssueRoleHolderSet{}, 0, false, err
		}
		found = true
		if role != nil {
			read.Holders = append(read.Holders, IssueRoleHolderSetRecord{
				Role: *role, Session: *session, Claim: *claim, WorksStep: *worksStep, RecordedAt: *recordedAt,
				DaemonProven: daemonProven,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return IssueRoleHolderSet{}, 0, false, err
	}
	return read, revision, found, nil
}

func CompareRoleHolderOrder(aRole, aSession, bRole, bSession string) int {
	return cmp.Or(legionclaim.CompareRoles(aRole, bRole), strings.Compare(aSession, bSession))
}

func LegionRoleTokenOf(key, role string) string {
	return legionclaim.RoleToken(strings.ToLower(core.LegionProjectOf(key)), key, role)
}

// RoleHolderFoldWins says whether a, and not b, is its role's one holder where a single holder of
// a role is named: the one whose claim works the role's step, then the one recorded last, then the
// greater session id.
func RoleHolderFoldWins(a, b IssueRoleHolderSetRecord) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

// AddressOf is the Legion role token that reaches role's holder on the issue key: the claim the
// daemon stored for the holder that RoleHolderFoldWins picks, since an agent in a free place of the
// issue's pod, a task agent and an agent with a plan's name claim their own names and not the
// role's; and the token of the role's name where the set names no holder of role, or no claim.
func (set IssueRoleHolderSet) AddressOf(key, role string) string {
	var holder IssueRoleHolderSetRecord
	held := false
	for _, candidate := range set.Holders {
		if candidate.Role == role && (!held || RoleHolderFoldWins(candidate, holder)) {
			holder, held = candidate, true
		}
	}
	return cmp.Or(holder.Claim, LegionRoleTokenOf(key, role))
}
