package actors

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// fakeOwners is an in-memory Owners that refuses what internal/store's actor owner records refuse
// (internal/store/actor_owner.go), each with the sentinel a store adapter maps the store's error
// onto.
type fakeOwners struct {
	mu       sync.Mutex
	project  string
	issues   map[string]string // issue key -> tree: the issues of the project
	rows     []*fakeRow
	sleeps   map[string]Sleep // by actor UID: what each record holds of a transition
	writes   []Sleep          // each RecordSleep, in order
	answers  []Owner          // the record after each RecordActor, in order
	revision int64
	// since holds, by actor UID, when each record took the transition it holds, as the store's transition_started_at.
	since map[string]time.Time

	// closeAtBind closes each unbound record, as another writer would, when Bind comes for it.
	closeAtBind bool
	// fail answers each named call with its error.
	fail map[string]error
}

type fakeRow struct {
	Owner
	closed bool
}

func newFakeOwners(project string) *fakeOwners {
	return &fakeOwners{project: project, issues: map[string]string{}, fail: map[string]error{}, sleeps: map[string]Sleep{}, since: map[string]time.Time{}}
}

func (f *fakeOwners) addIssue(issue, tree string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[issue] = tree
}

func (f *fakeOwners) failing(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fail[call]
}

func (f *fakeOwners) next() int64 {
	f.revision++
	return f.revision
}

func (f *fakeOwners) Reserve(ctx context.Context, owner Owner) (Owner, bool, error) {
	if err := f.failing("Reserve"); err != nil {
		return Owner{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !projectShape.MatchString(f.project):
		return Owner{}, false, fmt.Errorf("fake owners: project %q is not a project key", f.project)
	case owner.Atespace == "" || owner.Name == "" || owner.Key == "":
		return Owner{}, false, fmt.Errorf("fake owners: a record needs its atespace, name and key: %+v", owner)
	case owner.UID != "":
		return Owner{}, false, fmt.Errorf("fake owners: a new record holds no UID: %+v", owner)
	case uuid.Validate(owner.RequestID) != nil:
		return Owner{}, false, fmt.Errorf("fake owners: a new record holds the request ID of its create, a UUID, not %q", owner.RequestID)
	case owner.Activation != "" || len(owner.Volumes) != 0:
		return Owner{}, false, fmt.Errorf("fake owners: a new record holds no answer of Agent Substrate: %+v", owner)
	case owner.DeleteReason != "":
		return Owner{}, false, fmt.Errorf("fake owners: a new record is not intended deleted: %+v", owner)
	case owner.Kind == OwnerController && owner.Key != f.project:
		return Owner{}, false, fmt.Errorf("fake owners: the controller record is keyed by its project %s, not %s", f.project, owner.Key)
	case owner.Kind == OwnerIssue:
		if _, ok := f.issues[owner.Key]; !ok {
			return Owner{}, false, ErrIssueNotInProject
		}
	case owner.Kind != OwnerController:
		return Owner{}, false, fmt.Errorf("fake owners: kind %q", owner.Kind)
	}
	for _, row := range f.rows {
		if !row.closed && row.Kind == owner.Kind && row.Key == owner.Key {
			if row.Deleting() {
				return Owner{}, false, ErrOwnerDeleting
			}
			return row.Owner, false, nil
		}
	}
	for _, row := range f.rows {
		if row.Atespace == owner.Atespace && row.Name == owner.Name {
			return Owner{}, false, ErrNameTaken
		}
	}
	owner.Revision, owner.CreatedAt = f.next(), time.Now()
	f.rows = append(f.rows, &fakeRow{Owner: owner})
	return owner, true, nil
}

func (f *fakeOwners) byName(atespace, name string) *fakeRow {
	for _, row := range f.rows {
		if row.Atespace == atespace && row.Name == name {
			return row
		}
	}
	return nil
}

func (f *fakeOwners) Bind(ctx context.Context, atespace, name, uid string) (Owner, error) {
	if err := f.failing("Bind"); err != nil {
		return Owner{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.byName(atespace, name)
	if row != nil && f.closeAtBind && row.UID == "" {
		row.closed = true
	}
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case row.closed:
		return Owner{}, ErrOwnerClosed
	case row.UID == uid:
		return row.Owner, nil
	case row.UID != "":
		return Owner{}, ErrUIDBound
	}
	for _, other := range f.rows {
		if other != row && other.UID == uid {
			return Owner{}, ErrUIDTaken
		}
	}
	row.UID, row.Revision = uid, f.next()
	return row.Owner, nil
}

func (f *fakeOwners) ByUID(ctx context.Context, uid string) (Owner, bool, error) {
	if err := f.failing("ByUID"); err != nil {
		return Owner{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.rows {
		if !row.closed && uid != "" && row.UID == uid {
			return row.Owner, true, nil
		}
	}
	return Owner{}, false, nil
}

func (f *fakeOwners) Live(ctx context.Context, kind OwnerKind, key string) (Owner, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.rows {
		if !row.closed && row.Kind == kind && row.Key == key {
			return row.Owner, true, nil
		}
	}
	return Owner{}, false, nil
}

func (f *fakeOwners) List(ctx context.Context) ([]Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var live []Owner
	for _, row := range f.rows {
		if !row.closed {
			live = append(live, row.Owner)
		}
	}
	return live, nil
}

func (f *fakeOwners) Tree(ctx context.Context, tree string) ([]Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var live []Owner
	for _, row := range f.rows {
		if !row.closed && row.Kind == OwnerIssue && f.issues[row.Key] == tree {
			live = append(live, row.Owner)
		}
	}
	return live, nil
}

func (f *fakeOwners) byUID(uid string) *fakeRow {
	for _, row := range f.rows {
		if uid != "" && row.UID == uid {
			return row
		}
	}
	return nil
}

func (f *fakeOwners) MarkDeleting(ctx context.Context, uid string, revision int64, reason DeleteReason) (Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.byUID(uid)
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case row.closed:
		return Owner{}, ErrOwnerClosed
	case row.Revision != revision:
		return Owner{}, ErrOwnerChanged
	case reason != DeleteCleanup && reason != DeleteRescued:
		return Owner{}, fmt.Errorf("fake owners: delete reason %q", reason)
	case row.DeleteReason != "" && row.DeleteReason != reason:
		return Owner{}, ErrDeleteReason
	}
	row.DeleteReason, row.Revision = reason, f.next()
	return row.Owner, nil
}

func (f *fakeOwners) MarkDeleted(ctx context.Context, uid string, reason DeleteReason) (Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.byUID(uid)
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case !row.Deleting():
		return Owner{}, ErrNotDeleting
	case row.DeleteReason != reason:
		return Owner{}, ErrDeleteReason
	case row.closed:
		return row.Owner, nil
	}
	row.closed, row.Activation, row.Revision = true, "", f.next()
	return row.Owner, nil
}

// RecordActor writes what a lifecycle answer said of the actor at the record's revision, as the daemon's store does.
func (f *fakeOwners) RecordActor(ctx context.Context, uid string, revision int64, answer Answer) (Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["RecordActor"]; err != nil {
		return Owner{}, err
	}
	row := f.byUID(uid)
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case row.closed:
		return Owner{}, ErrOwnerClosed
	case row.Revision != revision:
		return Owner{}, fmt.Errorf("%w: it is at revision %d, not %d", ErrOwnerChanged, row.Revision, revision)
	}
	row.Activation, row.Volumes, row.WorkerPool, row.Revision = answer.Activation, slices.Clone(answer.Volumes), answer.WorkerPool, f.next()
	f.answers = append(f.answers, row.Owner)
	return row.Owner, nil
}

// setVolumes puts volumes in the record of uid, as a record written before its actor's first resume holds none.
func (f *fakeOwners) setVolumes(uid string, volumes []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row := f.byUID(uid); row != nil {
		row.Volumes, row.Revision = slices.Clone(volumes), f.next()
	}
}

// setActivation puts activation in the record of uid, as a record holds before its actor's first resume answers, or
// once a later resume has answered another.
func (f *fakeOwners) setActivation(uid, activation string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row := f.byUID(uid); row != nil {
		row.Activation, row.Revision = activation, f.next()
	}
}

// setWorkerPool puts pool in the record of uid, as a record written before the worker pool was recorded holds none.
func (f *fakeOwners) setWorkerPool(uid, pool string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row := f.byUID(uid); row != nil {
		row.WorkerPool, row.Revision = pool, f.next()
	}
}

// recordedAnswers is the record after each RecordActor, in order.
func (f *fakeOwners) recordedAnswers() []Owner {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Owner(nil), f.answers...)
}

func (f *fakeOwners) CloseUnbound(ctx context.Context, atespace, name string) (Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.byName(atespace, name)
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case row.UID != "":
		return Owner{}, ErrUIDBound
	case row.closed:
		return row.Owner, nil
	}
	row.closed, row.Revision = true, f.next()
	return row.Owner, nil
}

// RecordSleep writes the transition at the record's revision, as the daemon's store does.
func (f *fakeOwners) RecordSleep(ctx context.Context, uid string, revision int64, sleep Sleep) (Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["RecordSleep"]; err != nil {
		return Owner{}, err
	}
	row := f.byUID(uid)
	switch {
	case row == nil:
		return Owner{}, ErrNoOwner
	case row.closed:
		return Owner{}, ErrOwnerClosed
	case row.Revision != revision:
		return Owner{}, fmt.Errorf("%w: it is at revision %d, not %d", ErrOwnerChanged, row.Revision, revision)
	}
	f.took(uid, sleep)
	f.writes = append(f.writes, sleep)
	row.Revision = f.next()
	return row.Owner, nil
}

// took writes what the record of uid holds of a transition, and the time it took the transition when that changed, as
// the store keeps transition_started_at across a transition's phases. The caller holds f.mu.
func (f *fakeOwners) took(uid string, sleep Sleep) {
	switch {
	case sleep.Transition == "":
		delete(f.since, uid)
	case sleep.Transition != f.sleeps[uid].Transition:
		f.since[uid] = time.Now().UTC()
	}
	sleep.Since = time.Time{}
	f.sleeps[uid] = sleep
}

// Sleeps reads each live record, of an issue or of the controller, not intended deleted, that is intended
// suspended or holds a transition.
func (f *fakeOwners) Sleeps(ctx context.Context) ([]OwnerSleep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []OwnerSleep
	for _, row := range f.rows {
		sleep := f.sleeps[row.UID]
		if row.closed || row.Deleting() || row.UID == "" || (!sleep.Suspended && sleep.Transition == "") {
			continue
		}
		sleep.Since = f.since[row.UID]
		out = append(out, OwnerSleep{Owner: row.Owner, Sleep: sleep})
	}
	return out, nil
}

// sleepOf is what the record of uid holds of a transition.
func (f *fakeOwners) sleepOf(uid string) Sleep {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sleeps[uid]
}

// written is each transition RecordSleep wrote, in order.
func (f *fakeOwners) written() []Sleep {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Sleep(nil), f.writes...)
}

// setSleep puts sleep in the record of uid, as an earlier daemon that stopped mid-transition left it.
func (f *fakeOwners) setSleep(uid string, sleep Sleep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.took(uid, sleep)
	if row := f.byUID(uid); row != nil {
		row.Revision = f.next()
	}
}

// record is the record of the name, live or closed, for a test that reads what a delete left.
func (f *fakeOwners) record(name string) (fakeRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row := f.byName(atespaceOf(f.project), name); row != nil {
		return *row, true
	}
	return fakeRow{}, false
}

func atespaceOf(project string) string {
	atespace, _ := Atespace(project)
	return atespace
}
