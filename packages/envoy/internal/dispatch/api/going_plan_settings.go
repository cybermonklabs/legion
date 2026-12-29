package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingProjectSettings struct {
	Key               string   `json:"key"`
	DefaultAssignee   string   `json:"default_assignee"`
	DefaultRepository *string  `json:"default_repository"`
	ProvenSessions    bool     `json:"proven_sessions"`
	Owner             string   `json:"owner"`
	Visibility        string   `json:"visibility"`
	People            []string `json:"people"`
	LegionStateURL    string   `json:"legion_state_url"`
}

type goingPersonMembership struct {
	Login      string `json:"login"`
	MemberKind string `json:"member_kind"`
}

func (b *planBackend) projectSettings(ctx context.Context, ref string) (json.RawMessage, error) {
	key, err := b.project(ctx, ref)
	if err != nil {
		return nil, err
	}
	settings := goingProjectSettings{Key: key, People: []string{}}
	if err := b.q.QueryRow(ctx, `select default_assignee, default_repo, proven_sessions from projects where key = $1`, key).
		Scan(&settings.DefaultAssignee, &settings.DefaultRepository, &settings.ProvenSessions); err != nil {
		return nil, err
	}
	record, err := access.ReadProject(ctx, b.q, key, b.visibility)
	if err != nil {
		return nil, err
	}
	settings.Owner, settings.Visibility = record.Owner, record.Visibility
	if record.People != nil {
		settings.People = record.People
	}
	daemon, err := legion.GetSettings(ctx, b.q, key)
	if err != nil && !errors.Is(err, legion.ErrNoSettings) {
		return nil, err
	}
	settings.LegionStateURL = daemon.StateURL
	return json.Marshal(settings)
}

func (b *planBackend) personMembership(ctx context.Context, ref string) (json.RawMessage, error) {
	login := model.CanonicalLogin(ref)
	person := goingPersonMembership{Login: login}
	err := b.q.QueryRow(ctx, `select member_kind from people where email = $1`, login).Scan(&person.MemberKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, planTargetRefusal()
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(person)
}

// settingPermitted reads the project or the person a setting row names, through the person's
// own visibility, so a plan holds no row for a record they cannot see. Who may write it stays
// the route's own rule: its owner, an administrator (DISPATCH_ADMINS), and the scopes the
// credential holds. The plan never widens that rule, and every setting row waits for the
// person's approval, whatever the run's mode.
func (b *planBackend) settingPermitted(ctx context.Context, change agentwire.PlanChange) error {
	var args struct {
		Project string `json:"project"`
		Person  string `json:"person"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return goingplan.Refusal{Reason: "the change's arguments do not match its operation"}
	}
	if args.Project != "" {
		if _, err := b.project(ctx, args.Project); err != nil {
			return err
		}
	}
	if args.Person != "" {
		if _, err := b.personMembership(ctx, args.Person); err != nil {
			return err
		}
	}
	return nil
}
