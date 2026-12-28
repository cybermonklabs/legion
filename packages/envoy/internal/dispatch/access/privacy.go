package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	switchPreparing = "preparing"
	switchCommitted = "committed"
	switchCancelled = "cancelled"
)

// ProjectPrivacy is what the database says of one project: whether it is private, the revision and
// the state of its newest switch (a row of project_privacy_preparations), and the state of the
// switch whose revision the caller named. A switch it does not hold is zero and empty, and the zero
// value is a project it does not have.
type ProjectPrivacy struct {
	Exists, Private bool
	Newest          int64
	NewestState     string
	NamedState      string
}

const projectPrivacySQL = `
	select p.key, p.visibility = 'private', coalesce(newest.revision, 0), coalesce(newest.state, ''), coalesce(held.state, '')
	from projects p
	left join unnest($1::text[], $2::bigint[]) as named (key, revision) on named.key = p.key
	left join lateral (
		select revision, state from project_privacy_preparations
		where project_key = p.key order by revision desc limit 1) newest on true
	left join project_privacy_preparations held on held.project_key = p.key and held.revision = named.revision
	where `

// ReadPrivacy answers what the database says of each project that is private, that has a newest
// switch other than a cancelled one, or that named names with the revision its key in the
// private-projects bucket names. A project it does not have is not in the answer.
func ReadPrivacy(ctx context.Context, q store.Queryer, named map[string]int64) (map[string]ProjectPrivacy, error) {
	return readPrivacy(ctx, q, named, `p.visibility = 'private' or newest.state <> 'cancelled' or named.key is not null`)
}

func readPrivacy(ctx context.Context, q store.Queryer, named map[string]int64, where string) (map[string]ProjectPrivacy, error) {
	keys, revisions := make([]string, 0, len(named)), make([]int64, 0, len(named))
	for key, revision := range named {
		keys, revisions = append(keys, key), append(revisions, revision)
	}
	rows, err := q.Query(ctx, projectPrivacySQL+where, keys, revisions)
	if err != nil {
		return nil, fmt.Errorf("read the projects' privacy: %w", err)
	}
	projects := make(map[string]ProjectPrivacy, len(named))
	var key string
	says := ProjectPrivacy{Exists: true}
	if _, err := pgx.ForEachRow(rows, []any{&key, &says.Private, &says.Newest, &says.NewestState, &says.NamedState}, func() error {
		projects[key] = says
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the projects' privacy: %w", err)
	}
	return projects, nil
}

func addSwitch(ctx context.Context, tx pgx.Tx, key, state string, by model.Actor) error {
	if _, err := tx.Exec(ctx, `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select $1, greatest(coalesce(max(revision), 0) + 1, (extract(epoch from clock_timestamp()) * 1000000)::bigint),
			$2, $3, clock_timestamp()
		from project_privacy_preparations where project_key = $1
	`, key, state, by.ID); err != nil {
		return fmt.Errorf("record project %s's switch as %s: %w", key, state, err)
	}
	return nil
}

func commitSwitch(ctx context.Context, tx pgx.Tx, key string, by model.Actor) error {
	prepared, err := tx.Exec(ctx, `
		update project_privacy_preparations set state = 'committed'
		where project_key = $1 and state = 'preparing'
			and revision = (select max(revision) from project_privacy_preparations where project_key = $1)
	`, key)
	if err != nil {
		return fmt.Errorf("commit project %s's prepared switch: %w", key, err)
	}
	if prepared.RowsAffected() > 0 {
		return nil
	}
	return addSwitch(ctx, tx, key, switchCommitted, by)
}

func restoreSwitch(ctx context.Context, tx pgx.Tx, key string, revision int64) error {
	if _, err := tx.Exec(ctx, `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, $2, 'committed', $3, clock_timestamp())
		on conflict (project_key, revision) do update set state = 'committed'
	`, key, revision, restorer.ID); err != nil {
		return fmt.Errorf("restore project %s's switch %d: %w", key, revision, err)
	}
	return nil
}

// LostPrivacy is a project that a pass over the private-projects bucket could not explain by a
// person's switch: the switch its key there names, zero and empty where it names none, and what the
// database said of the project when the pass read it.
type LostPrivacy struct {
	Project  string
	Revision int64
	State    string
	Read     ProjectPrivacy
}

func (l LostPrivacy) switchLost(now ProjectPrivacy) bool {
	return l.Revision != 0 && (now.NamedState == "" || l.State == switchCommitted && now.NamedState == switchPreparing)
}

// Restoration is what RestorePrivate did.
type Restoration int

// The answers of RestorePrivate.
const (
	// PrivacyStands is a project whose rows explain its key by now: nothing was written.
	PrivacyStands Restoration = iota
	// PrivacyRecorded is a private project that had no switch on record and has one now.
	PrivacyRecorded
	// PrivacyRestored is a project that is private again, or has its lost switch back.
	PrivacyRestored
	// ProjectRestored is a project the database did not have, made again.
	ProjectRestored
	// ProjectUnowned is a project the database does not have and that no administrator can own yet:
	// nothing was written.
	ProjectUnowned
)

// Restored is what RestorePrivate did, what the database said of the project under its lock before
// that, and the event it appended, the zero value where it appended none.
type Restored struct {
	Did   Restoration
	Found ProjectPrivacy
	Event model.Event
}

var restorer = model.Actor{Kind: "system", ID: "dispatch-private-projects"}

// RestorePrivate makes the project that lost names private in the database again, or makes it
// again, owned by the first of admins whom OwnerAllowed admits, where the database does not have
// it. It is not a person's switch, which is SetVisibility: the pass over the private-projects
// bucket (privateprojects.Writer) alone calls it, and since it only takes back what a person had
// decided, no condition or wait of a switch to private belongs here. It decides on what it reads
// under the project's lock and writes nothing where a person or another process has settled the
// project since the pass read it.
func RestorePrivate(ctx context.Context, tx pgx.Tx, ev *events.Broker, lost LostPrivacy, admins []string) (Restored, error) {
	if err := lockProject(ctx, tx, lost.Project); err != nil {
		return Restored{}, err
	}
	projects, err := readPrivacy(ctx, tx, map[string]int64{lost.Project: lost.Revision}, `named.key is not null`)
	if err != nil {
		return Restored{}, err
	}
	now := projects[lost.Project]
	createdSince := !lost.Read.Exists && now.Newest == 0
	did := PrivacyRestored
	switch {
	case !now.Exists:
		return makeAgain(ctx, tx, ev, lost, admins)
	case lost.switchLost(now):
		err = restoreSwitch(ctx, tx, lost.Project, lost.Revision)
		if err == nil && now.Newest > lost.Revision {
			err = addSwitch(ctx, tx, lost.Project, switchCommitted, restorer)
		}
	case now == lost.Read || createdSince:
		if now.Private {
			did = PrivacyRecorded
		}
		err = addSwitch(ctx, tx, lost.Project, switchCommitted, restorer)
	default:
		return Restored{Did: PrivacyStands, Found: now}, nil
	}
	if err != nil {
		return Restored{}, err
	}
	if now.Private {
		return Restored{Did: did, Found: now}, nil
	}
	_, event, err := writeVisibility(ctx, tx, ev, lost.Project, model.ProjectPrivate, restorer)
	if err != nil {
		return Restored{}, err
	}
	return Restored{Did: did, Found: now, Event: event}, nil
}

func makeAgain(ctx context.Context, tx pgx.Tx, ev *events.Broker, lost LostPrivacy, admins []string) (Restored, error) {
	for _, admin := range admins {
		_, event, err := createProject(ctx, tx, ev, NewProject{Key: lost.Project, Name: lost.Project, DefaultAssignee: admin}, true, restorer)
		if errors.Is(err, ErrOwnerNotAllowed) {
			continue
		}
		if err == nil {
			if lost.Revision != 0 {
				err = restoreSwitch(ctx, tx, lost.Project, lost.Revision)
			} else {
				err = addSwitch(ctx, tx, lost.Project, switchCommitted, restorer)
			}
		}
		if err == nil {
			err = store.AnnounceAccessChange(ctx, tx)
		}
		if err != nil {
			return Restored{}, err
		}
		return Restored{Did: ProjectRestored, Event: event}, nil
	}
	return Restored{Did: ProjectUnowned}, nil
}
