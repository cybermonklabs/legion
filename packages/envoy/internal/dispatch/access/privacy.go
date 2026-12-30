package access

import (
	"cmp"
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
// the state of its newest switch (a row of project_privacy_preparations), zero and empty where it
// has none, and whether it lost the switch that its key names, whose revision no row has. The zero
// value is a project the database does not have.
type ProjectPrivacy struct {
	Exists, Private bool
	Newest          int64
	NewestState     string
	Lost            bool
}

// Explained reports whether the project's own switches say why it is private or public and why its
// key stands. Only such a project may lose its key.
func (p ProjectPrivacy) Explained() bool {
	return p.Exists && !p.Lost && p.Private == (p.NewestState == switchCommitted)
}

// PublicFor reports whether something written in the project may go where every reader of the public subjects can take it.
// writtenPrivate says whether the project was private at the write. Such a write stays private after the project is public
// again, since a reader may keep its copy and no later switch takes that back. Where writtenPrivate is nil, the state at the
// write is not known, and only a project that never had a switch shows that it was public.
func (p ProjectPrivacy) PublicFor(writtenPrivate *bool) bool {
	switch {
	case p.Private || !p.Explained():
		return false
	case writtenPrivate == nil:
		return p.Newest == 0
	}
	return !*writtenPrivate
}

const projectPrivacySQL = `
	select p.key, p.visibility = 'private', coalesce(newest.revision, 0), coalesce(newest.state, ''),
		coalesce(named.revision > 0, false) and held.revision is null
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
	if _, err := pgx.ForEachRow(rows, []any{&key, &says.Private, &says.Newest, &says.NewestState, &says.Lost}, func() error {
		projects[key] = says
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the projects' privacy: %w", err)
	}
	return projects, nil
}

const revisionsAhead = 1_000_000

func addSwitch(ctx context.Context, tx pgx.Tx, key, state string, by model.Actor) error {
	if _, err := tx.Exec(ctx, `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select $1, case when clock.micros > last.revision then clock.micros
				else last.revision + 1 + floor(random() * $4)::bigint end, $2, $3, clock_timestamp()
		from (select coalesce(max(revision), 0) as revision from project_privacy_preparations where project_key = $1) last,
			(select (extract(epoch from clock_timestamp()) * 1000000)::bigint as micros) clock
	`, key, state, by.ID, revisionsAhead); err != nil {
		return fmt.Errorf("record project %s's switch as %s: %w", key, state, err)
	}
	return nil
}

// LostPrivacy is a project that a pass over the private-projects bucket could not explain by its
// own switches, with the revision and the state that its key there names: 0 where it has no key, and
// no state where somebody wrote the key by hand.
type LostPrivacy struct {
	Project  string
	Revision int64
	State    string
}

func (l LostPrivacy) restoreSwitches(ctx context.Context, tx pgx.Tx, now ProjectPrivacy) error {
	if now.Lost {
		if _, err := tx.Exec(ctx, `
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ($1, $2, $3, $4, clock_timestamp())
		`, l.Project, l.Revision, cmp.Or(l.State, switchCommitted), restorer.ID); err != nil {
			return fmt.Errorf("restore project %s's switch %d: %w", l.Project, l.Revision, err)
		}
	}
	if now.Lost && now.Newest <= l.Revision && l.State != switchPreparing {
		return nil
	}
	return addSwitch(ctx, tx, l.Project, switchCommitted, restorer)
}

// Restoration is what RestorePrivate did.
type Restoration int

// The answers of RestorePrivate.
const (
	// PrivacyStands is a project whose switches explain it and its key by now, or one that had no key
	// and that the database no longer has: nothing was written.
	PrivacyStands Restoration = iota
	// PrivacyRecorded is a private project with no switch that says so, or with a key that somebody
	// wrote by hand. It has the switch now.
	PrivacyRecorded
	// PrivacyRestored is a project that is private again, has its lost switch back, or was made again.
	PrivacyRestored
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

// RestorePrivate makes the project that lost names private in the database again where its switches
// do not explain it and its key (ProjectPrivacy.Explained), or makes it again, owned by the first of
// admins whom OwnerAllowed admits, where it has a key and the database does not have it. It is not a
// person's switch, which is SetVisibility: the pass over the private-projects bucket
// (privateprojects.Writer) alone calls it, and since it only takes back what a person had decided, no
// condition or wait of a switch to private belongs here. It decides only on what stands under the
// project's lock. It stores the switch that the key names, so each key is taken up once, and what a
// person decides after that counts: a pass that read an earlier key, whose switch is still missing,
// can only make the project private once more.
//
// A switch that was still preparing it stores as preparing and commits with a newer one: a later
// backup can hold the revision too, and has to mean the same switch by it.
func RestorePrivate(ctx context.Context, tx pgx.Tx, ev *events.Broker, lost LostPrivacy, admins []string) (Restored, error) {
	if err := lockProject(ctx, tx, lost.Project); err != nil {
		return Restored{}, err
	}
	projects, err := readPrivacy(ctx, tx, map[string]int64{lost.Project: lost.Revision}, `named.key is not null`)
	if err != nil {
		return Restored{}, err
	}
	now := projects[lost.Project]
	restored := Restored{Did: PrivacyRestored, Found: now}
	switch {
	case !now.Exists && lost.Revision == 0:
		restored.Did = PrivacyStands
		return restored, nil
	case !now.Exists:
		return makeAgain(ctx, tx, ev, lost, admins)
	case now.Explained():
		restored.Did = PrivacyStands
		return restored, nil
	case now.Private && (lost.State == "" || !now.Lost):
		restored.Did = PrivacyRecorded
	}
	if err := lost.restoreSwitches(ctx, tx, now); err != nil {
		return Restored{}, err
	}
	if !now.Private {
		if _, restored.Event, err = writeVisibility(ctx, tx, ev, lost.Project, model.ProjectPrivate, restorer); err != nil {
			return Restored{}, err
		}
	}
	return restored, nil
}

func makeAgain(ctx context.Context, tx pgx.Tx, ev *events.Broker, lost LostPrivacy, admins []string) (Restored, error) {
	for _, admin := range admins {
		_, event, err := createProject(ctx, tx, ev, NewProject{Key: lost.Project, Name: lost.Project, DefaultAssignee: admin}, true, restorer)
		if errors.Is(err, ErrOwnerNotAllowed) {
			continue
		}
		if err == nil {
			err = lost.restoreSwitches(ctx, tx, ProjectPrivacy{Lost: true})
		}
		if err == nil {
			err = store.AnnounceAccessChange(ctx, tx)
		}
		if err != nil {
			return Restored{}, err
		}
		return Restored{Did: PrivacyRestored, Event: event}, nil
	}
	return Restored{Did: ProjectUnowned}, nil
}
