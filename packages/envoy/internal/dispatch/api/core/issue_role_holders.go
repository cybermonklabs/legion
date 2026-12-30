package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

// RoleHoldersChangedEvent is the type of the event of a change of who holds the roles of an issue.
const RoleHoldersChangedEvent = "issue.role_holders_changed"

// IssueRoleHolderRecord is the one session that an answer in the first form, and the event, give for a role.
type IssueRoleHolderRecord struct {
	Role       string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

// SeenRoleHolders are the holders whose session sees passes.
func SeenRoleHolders(holders []IssueRoleHolderRecord, sees func(session string) bool) []IssueRoleHolderRecord {
	if !slices.ContainsFunc(holders, func(holder IssueRoleHolderRecord) bool { return !sees(holder.Session) }) {
		return holders
	}
	return slices.DeleteFunc(slices.Clone(holders), func(holder IssueRoleHolderRecord) bool { return !sees(holder.Session) })
}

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

func LegionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

const LegionDaemonSessionPrefix = ciphertoken.LegionDaemonSessionPrefix

func LegionDaemonSessionOf(key string) string {
	return LegionDaemonSessionPrefix + LegionProjectOf(key)
}

func (s *Server) isIssueDaemon(r *http.Request, actor model.Actor, key string) bool {
	if actor.Kind != "session" {
		return false
	}
	if actor.ID == LegionDaemonSessionOf(key) {
		caller, _, ok := AdmittedCallerOf(r)
		return ok && OwnDaemonCaller(caller, actor.ID)
	}
	project, daemon := strings.CutPrefix(actor.ID, LegionDaemonSessionPrefix)
	if !daemon {
		return false
	}
	session, proved, err := s.CallerSession(r)
	if err != nil {
		return false
	}
	named, ok, err := s.CallerProject(r)
	return err == nil && proved && session == actor.ID && ok && named == project && s.CallerHoldsScope(r, model.ScopeLegionStatus)
}

func OwnDaemonCaller(caller model.Actor, daemon string) bool {
	switch {
	case caller.Credential.Holds(model.ScopePerson):
		return false
	case CredentialProvesSession(caller):
		return caller.ID == daemon && caller.Credential.Holds(model.ScopeLegionStatus)
	}
	return caller.Owner == nil
}

func UnprovenRoleHolderNotice(issue, role, session string) string {
	return fmt.Sprintf("Dispatch has no proof that the daemon published session %s as %s of %s. The daemon must republish %s's role holders with its own credential.", session, role, issue, issue)
}

const roleHolderEligibleSQL = `(not p.proven_sessions or h.daemon_proven)`

type IssueActorRole struct {
	Role, Project, UnprovenRole string `json:"-" dispatch:"private"`
	Unproven                    bool   `json:"-" dispatch:"private"`
	DaemonProven                bool   `json:"-" dispatch:"private"`
}

func ReadIssueActorRole(ctx context.Context, q Queryer, issueKey string, actor model.Actor) (IssueActorRole, error) {
	session := SessionOf(actor)
	if session == "" {
		return IssueActorRole{}, nil
	}
	var held IssueActorRole
	var provenSessions, holderEligible bool
	err := q.QueryRow(ctx, `
		select p.key, p.proven_sessions, coalesce(h.role, ''), coalesce(`+roleHolderEligibleSQL+`, false), coalesce(h.daemon_proven, false)
		from issues i
		join projects p on p.key = i.project_key
		left join issue_role_session_holders h on h.issue_key = i.key and h.session = $2
		where i.key = $1
	`, issueKey, session).Scan(&held.Project, &provenSessions, &held.Role, &holderEligible, &held.DaemonProven)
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
	select i.key, h.role, h.session, h.claim, h.works_step, h.recorded_at, coalesce(h.daemon_proven, false)
	from issues i
	left join issue_role_session_holders h on h.issue_key = i.key
	where i.key = $1
	order by array_position($2::text[], h.role) nulls last, h.role collate "C", h.session collate "C"
`

func ReadIssueRoleHolderSet(ctx context.Context, q store.Queryer, issueKey string) (IssueRoleHolderSet, bool, error) {
	rows, err := q.Query(ctx, issueRoleHolderSetStatement, issueKey, legionclaim.Roles)
	if err != nil {
		return IssueRoleHolderSet{}, false, err
	}
	defer rows.Close()
	read := IssueRoleHolderSet{Holders: []IssueRoleHolderSetRecord{}}
	found := false
	for rows.Next() {
		var role, session, claim *string
		var worksStep *bool
		var daemonProven bool
		var recordedAt *time.Time
		if err := rows.Scan(&read.Issue, &role, &session, &claim, &worksStep, &recordedAt, &daemonProven); err != nil {
			return IssueRoleHolderSet{}, false, err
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
		return IssueRoleHolderSet{}, false, err
	}
	return read, found, nil
}

func CompareRoleHolderOrder(aRole, aSession, bRole, bSession string) int {
	return cmp.Or(legionclaim.CompareRoles(aRole, bRole), strings.Compare(aSession, bSession))
}
