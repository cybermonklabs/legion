package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepositoryIdentity binds a stored name to the positive id GitHub verified.
// A name can stand more than once after it is reused; a recorded id never moves.
type RepositoryIdentity struct {
	Repository   string `json:"repository"`
	RepositoryID int64  `json:"repository_id"`
}

type RepositoryJoinConfirmation struct {
	Stopper     string    `json:"stopper"`
	Count       int32     `json:"count"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type RepositoryJoin struct {
	Project       string                       `json:"project,omitempty"`
	Repository    string                       `json:"repository"`
	RepositoryID  int64                        `json:"repository_id"`
	RequestedAt   string                       `json:"requested_at"`
	State         string                       `json:"state" enum:"pending,ready"`
	Confirmations []RepositoryJoinConfirmation `json:"confirmations"`
}

const RepositoryTimeLayout = "2006-01-02T15:04:05.000000000Z"

var (
	ErrRepositoryMembersChanged = errors.New("the repository members changed during the GitHub identity reads")
	ErrRepositoryJoinNotReady   = errors.New("the repository has no ready matching join")
)

// RepositoryJoinNotReady includes the route needed to resolve the refusal.
// The same error is used for a missing proof and for a name reused under a new id.
type RepositoryJoinNotReady struct{ Project, Repository string }

func (e *RepositoryJoinNotReady) Error() string {
	return fmt.Sprintf("repository %s needs a ready join: POST /api/v2/projects/%s/privacy/repository-joins", e.Repository, e.Project)
}
func (e *RepositoryJoinNotReady) Unwrap() error { return ErrRepositoryJoinNotReady }

// RepositoryMembers reads the actual membership sources, not resolved issue
// repositories: the default always belongs, and each issue's own name belongs.
func RepositoryMembers(ctx context.Context, q Querier, key string) ([]string, error) {
	rows, err := q.Query(ctx, `select repository from (
		select lower(default_repo) as repository from projects where key = $1
		union select lower(repo) from issues where project_key = $1
	) members where repository is not null order by repository collate "C"`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		members = append(members, name)
	}
	return members, rows.Err()
}

// FencedRepositories gives the durable union, including joins that are not ready.
func FencedRepositories(ctx context.Context, q Querier, key string) ([]RepositoryIdentity, error) {
	rows, err := q.Query(ctx, `select repository, repository_id from (
		select repository, repository_id from project_repository_admissions where project_key = $1
		union select repository, repository_id from project_repository_joins where project_key = $1
	) fenced order by repository collate "C", repository_id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	identities := []RepositoryIdentity{}
	for rows.Next() {
		var identity RepositoryIdentity
		if err := rows.Scan(&identity.Repository, &identity.RepositoryID); err != nil {
			return nil, err
		}
		identities = append(identities, identity)
	}
	return identities, rows.Err()
}

func RepositoryNames(identities []RepositoryIdentity) []string {
	names := make([]string, 0, len(identities))
	for _, identity := range identities {
		if len(names) == 0 || names[len(names)-1] != identity.Repository {
			names = append(names, identity.Repository)
		}
	}
	return names
}

// AdmitClosingMembers checks the pre-transaction reads again under the owner
// lock. It never calls GitHub, and never admits a member with an absent id.
func AdmitClosingMembers(ctx context.Context, tx pgx.Tx, key string, ids map[string]int64) error {
	members, err := RepositoryMembers(ctx, tx, key)
	if err != nil {
		return err
	}
	for _, name := range members {
		if ids[name] <= 0 {
			return ErrRepositoryMembersChanged
		}
	}
	for _, name := range members {
		if _, err := tx.Exec(ctx, `insert into project_repository_admissions
			(project_key, repository, repository_id, admitted_via) values ($1,$2,$3,'closing')
			on conflict do nothing`, key, name, ids[name]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into project_repository_members(project_key, repository)
			values ($1,$2) on conflict do nothing`, key, name); err != nil {
			return err
		}
	}
	return nil
}

// RepositoryJoins reads open joins and their proofs in one snapshot. Readiness is
// calculated from this process's current setting, never persisted.
func RepositoryJoins(ctx context.Context, q Querier, key string, stoppers []string) ([]RepositoryJoin, error) {
	rows, err := q.Query(ctx, `select j.repository, j.repository_id, j.requested_at,
		coalesce(jsonb_agg(jsonb_build_object('stopper',c.stopper,'count',c.count,'confirmed_at',c.confirmed_at)
			order by c.stopper collate "C") filter (where c.stopper is not null), '[]'::jsonb)
		from project_repository_joins j left join project_repository_join_confirmations c
			using (project_key,repository,requested_at)
		where j.project_key = $1 group by j.repository,j.repository_id,j.requested_at
		order by j.repository collate "C",j.requested_at`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	joins := []RepositoryJoin{}
	for rows.Next() {
		join := RepositoryJoin{State: "pending"}
		var requested time.Time
		if err := rows.Scan(&join.Repository, &join.RepositoryID, &requested, &join.Confirmations); err != nil {
			return nil, err
		}
		join.RequestedAt = requested.UTC().Format(RepositoryTimeLayout)
		ready := true
		for _, stopper := range stoppers {
			if !slices.ContainsFunc(join.Confirmations, func(c RepositoryJoinConfirmation) bool { return c.Stopper == stopper }) {
				ready = false
				break
			}
		}
		if ready {
			join.State = "ready"
		}
		joins = append(joins, join)
	}
	return joins, rows.Err()
}

// UseRepositoryJoin runs under the project's owner lock after GitHub was read.
// A pending join authorizes nothing. The admission and consumption commit with
// the membership write, and rollback together if any later rule refuses it.
func UseRepositoryJoin(ctx context.Context, tx pgx.Tx, key, repository string, id int64, stoppers []string) error {
	var admitted bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_repository_admissions
		where project_key=$1 and repository=$2 and repository_id=$3)`, key, repository, id).Scan(&admitted); err != nil {
		return err
	}
	if admitted {
		return nil
	}
	var requested time.Time
	err := tx.QueryRow(ctx, `select j.requested_at from project_repository_joins j
		where j.project_key=$1 and j.repository=$2 and j.repository_id=$3
		and not exists (select 1 from unnest($4::text[]) required(stopper)
			where not exists (select 1 from project_repository_join_confirmations c
				where c.project_key=j.project_key and c.repository=j.repository and c.requested_at=j.requested_at
				and c.stopper=required.stopper))`, key, repository, id, stoppers).Scan(&requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return &RepositoryJoinNotReady{Project: key, Repository: repository}
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into project_repository_admissions
		(project_key,repository,repository_id,admitted_via) values ($1,$2,$3,'join')`, key, repository, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from project_repository_joins where project_key=$1 and repository=$2 and requested_at=$3`, key, repository, requested); err != nil {
		return err
	}
	return store.AnnounceAccessChange(ctx, tx)
}

// EndRepositoryAdmissions removes all state of the previous closed period in
// the return's own transaction. Confirmation rows cascade with their joins.
func EndRepositoryAdmissions(ctx context.Context, tx pgx.Tx, key string) error {
	for _, statement := range []string{
		`delete from project_repository_joins where project_key=$1`,
		`delete from project_repository_members where project_key=$1`,
		`delete from project_repository_admissions where project_key=$1`,
	} {
		if _, err := tx.Exec(ctx, statement, key); err != nil {
			return err
		}
	}
	return nil
}

// RepositoryIDReader is GitHub's existing App client. The pass calls it only
// outside transactions and checks the membership again under the project lock.
type RepositoryIDReader interface {
	RepositoryID(context.Context, string, string) (int64, error)
}

func ReconcileRepositoryMemberships(ctx context.Context, pool *store.Pool, github RepositoryIDReader) error {
	rows, err := pool.Query(ctx, `select p.key from projects p where p.closing_since is not null or p.visibility='private'
		or exists(select 1 from project_repository_members m where m.project_key=p.key)
		or exists(select 1 from project_repository_admissions a where a.project_key=p.key)
		or exists(select 1 from project_repository_joins j where j.project_key=p.key)
		order by p.key collate "C"`)
	if err != nil {
		return err
	}
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var failures []error
	for _, key := range keys {
		if err := reconcileRepositoryMembership(ctx, pool, github, key); err != nil {
			failures = append(failures, fmt.Errorf("project %s: %w", key, err))
		}
	}
	return errors.Join(failures...)
}

func reconcileRepositoryMembership(ctx context.Context, pool *store.Pool, github RepositoryIDReader, key string) error {
	closed, err := ProjectClosed(ctx, pool, key)
	if err != nil {
		return err
	}
	var ids map[string]int64
	if closed {
		members, err := RepositoryMembers(ctx, pool, key)
		if err != nil {
			return err
		}
		for _, repository := range members {
			var admitted bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from project_repository_admissions where project_key=$1 and repository=$2)`, key, repository).Scan(&admitted); err != nil {
				return err
			}
			if admitted {
				continue
			}
			owner, name, _ := strings.Cut(repository, "/")
			if github == nil {
				return fmt.Errorf("repository %s has no identity reader", repository)
			}
			id, err := github.RepositoryID(ctx, owner, name)
			if err != nil {
				slog.Warn("dispatch: repository membership recovery could not verify an id", "project", key, "repository", repository)
				return err
			}
			if ids == nil {
				ids = make(map[string]int64)
			}
			ids[repository] = id
		}
	}
	var recovered, removed []RepositoryIdentity
	var removedMembers bool
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockProject(ctx, tx, key); err != nil {
			return err
		}
		closed, err := ProjectClosed(ctx, tx, key)
		if err != nil {
			return err
		}
		if !closed {
			removed, err = FencedRepositories(ctx, tx, key)
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select exists(select 1 from project_repository_members where project_key=$1)`, key).Scan(&removedMembers); err != nil {
				return err
			}
			if err := EndRepositoryAdmissions(ctx, tx, key); err != nil {
				return err
			}
			if len(removed) > 0 {
				return store.AnnounceAccessChange(ctx, tx)
			}
			return nil
		}
		members, err := RepositoryMembers(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, repository := range members {
			var admitted bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from project_repository_admissions where project_key=$1 and repository=$2)`, key, repository).Scan(&admitted); err != nil {
				return err
			}
			if admitted {
				continue
			}
			id := ids[repository]
			if id <= 0 {
				return ErrRepositoryMembersChanged
			}
			if _, err := tx.Exec(ctx, `insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values($1,$2,$3,'recovery')`, key, repository, id); err != nil {
				return err
			}
			if err := store.AnnounceAccessChange(ctx, tx); err != nil {
				return err
			}
			recovered = append(recovered, RepositoryIdentity{Repository: repository, RepositoryID: id})
		}
		if _, err := tx.Exec(ctx, `delete from project_repository_members where project_key=$1 and not (repository=any($2::text[]))`, key, members); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into project_repository_members(project_key,repository) select $1,unnest($2::text[]) on conflict do nothing`, key, members)
		return err
	})
	if err != nil {
		return err
	}
	for _, identity := range recovered {
		slog.Warn("dispatch: recovered repository membership", "project", key, "repository", identity.Repository, "repository_id", identity.RepositoryID)
	}
	for _, identity := range removed {
		slog.Warn("dispatch: cleared a public project's repository fence", "project", key, "repository", identity.Repository, "repository_id", identity.RepositoryID)
	}
	if removedMembers && len(removed) == 0 {
		slog.Warn("dispatch: cleared a public project's repository memberships", "project", key)
	}
	return nil
}

// ReconcileRepositoryMembershipsEvery runs once at boot, after the rename pass,
// and then every fifteen seconds. A failed pass is retried without inventing ids.
func ReconcileRepositoryMembershipsEvery(ctx context.Context, pool *store.Pool, github RepositoryIDReader) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if err := ReconcileRepositoryMemberships(ctx, pool, github); err != nil && ctx.Err() == nil {
			slog.Warn("dispatch: repository membership reconciliation failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
