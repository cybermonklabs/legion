package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/listenerwire"
)

const PrivateProjectsSyncedKey = "synced"

// PrivateProjectsListedFor is how long a Sync or listener trusts a complete list while its stream
// reads as unmoved. NATS can lose readable bytes without changing that state, so another full list
// must renew freshness. It stays below privateprojects.Interval so each timed writer pass lists in full.
const PrivateProjectsListedFor = 3 * time.Second

const privateProjectsWriteWait = 2 * time.Second

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	client *Client

	mu       privateProjectsGate
	kv       KeyValue
	listed   *privateProjectsListed
	compared bool
	copies   CopyNote
}

type privateProjectsListed struct {
	began    time.Time
	named    map[string]int64
	projects map[string]ProjectPrivacy
	entries  map[string]StoredPrivateProject
	state    StreamState
}

// ProjectPrivacy is the database's newest switch and its project's Slack channels.
// Deferred puts an entry off to a later pass: another transaction owns its project's lock, or
// another process has changed its switch since the database was read.
type ProjectPrivacy struct {
	Explained     bool
	Newest        int64
	NewestState   string
	NewestAt      time.Time
	SlackChannels []string
	Deferred      bool
}

func (p ProjectPrivacy) standsOnTheList() bool {
	return p.Explained && (p.NewestState == privacyentry.Preparing || p.NewestState == privacyentry.Committed)
}

// UnexplainedProject names an entry whose project or historical switch needs repair.
// An operator's value has no state and names the microsecond at which NATS stored it.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// MissingProject names a newest switch whose missing entry needs a new preparation.
type MissingProject struct {
	Project  string
	Revision int64
	State    string
}

// StoredPrivateProject is an entry read from the store or acknowledged by it.
type StoredPrivateProject struct {
	Revision uint64
	Entry    privacyentry.Entry
}

// PrivateProjectsSync reports the comparison and the exact entries and store it observed.
// StoreID is empty while the list lacks its completion marker, since a listener then reads no list.
// Again asks the caller to continue unfinished work without its normal interval.
// MissingRows holds the newest switch's revision of each project whose entry the list lacks. It is nil where
// none is missing. Where an unread key ended the comparison, it names them only after an earlier Sync has compared:
// before that no answer calls a project private, so nobody needs them.
type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
	Entries      map[string]StoredPrivateProject
	StoreID      string
	Again        bool
	MissingRows  map[string]int64
}

// ReadPrivacy reads every private project, every unfinished switch and the named entries.
type ReadPrivacy = func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error)

// PreparePrivacy appends needed preparations before any entry is written. A project whose lock is
// held, or whose switch has changed since the database was read, answers with Deferred set.
// An error leaves out each project whose preparation failed and keeps the others' answers.
type PreparePrivacy = func(context.Context, []MissingProject) (map[string]ProjectPrivacy, error)

const PrivateProjectsNoGrantBackoff = time.Minute

func ConnectPrivateProjects(urls []string, options ...ConnectOption) (*PrivateProjects, error) {
	options = append([]ConnectOption{WithCopiedBucketNoGrantBackoff(PrivateProjectsNoGrantBackoff), WithStreamMessageReads()}, options...)
	client, err := Connect(urls, append(options, WithKeptBuckets(PrivateProjectsBucket))...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{client: client}, nil
}

func (p *PrivateProjects) Connected() bool { return p.client.Connected() }

func (p *PrivateProjects) AwaitConnected(ctx context.Context) bool {
	return p.client.AwaitConnected(ctx)
}

func (p *PrivateProjects) Close() { p.client.Close() }

// Sync compares entries before reading the database, prepares lost switches before writes,
// and writes only at the stored revisions it read. All key writes share two seconds:
// 2 + 5 + 2 stays inside the ten-second repair bound, and two seconds plus the lock wait
// stays inside the five-second startup wait. Both hold where the stream's leader gives every key
// that it lists: a list that needs another copy takes longer. Unfinished key writes continue
// immediately. A completion marker that only another copy gives counts as missing. A refused
// revision of a key that only another copy gave is an error and no race: a server that cannot
// read the key's newest message can refuse every write over it.
// A failed preparation holds back its own project's key and the list's marker alone: Sync
// returns its error with Compared set and with every other project's result.
func (p *PrivateProjects) Sync(ctx context.Context, read ReadPrivacy, prepare ...PreparePrivacy) (PrivateProjectsSync, error) {
	if err := p.mu.lock(ctx); err != nil {
		return PrivateProjectsSync{}, err
	}
	defer p.mu.unlock()
	if err := p.open(ctx); err != nil {
		return PrivateProjectsSync{}, err
	}
	var prepareRows PreparePrivacy
	if len(prepare) != 0 {
		prepareRows = prepare[0]
	}
	synced, err := p.sync(ctx, read, prepareRows)
	if err != nil && !synced.readFailed {
		p.kv = KeyValue{}
	}
	return synced.PrivateProjectsSync, err
}

type privateProjectsPass struct {
	PrivateProjectsSync
	readFailed bool
}

func (pass *privateProjectsPass) miss(project string, says ProjectPrivacy) {
	if pass.MissingRows == nil {
		pass.MissingRows = map[string]int64{}
	}
	pass.MissingRows[project] = says.Newest
}

func (p *PrivateProjects) sync(ctx context.Context, read ReadPrivacy, prepare PreparePrivacy) (pass privateProjectsPass, resultErr error) {
	began := p.client.ownClock().Now()
	if last := p.listed; last != nil && began.Sub(last.began) < PrivateProjectsListedFor {
		projects, err := read(ctx, last.named)
		if err != nil {
			pass.readFailed = true
			return pass, err
		}
		state, err := p.kv.ReadLeadersState(ctx)
		if err != nil {
			return pass, err
		}
		if maps.EqualFunc(projects, last.projects, samePrivacy) && state.Unchanged(last.state) {
			pass.Compared = true
			pass.StoreID = state.StreamID
			pass.Entries = maps.Clone(last.entries)
			return pass, nil
		}
	}
	p.listed = nil
	standing, err := p.listStanding(ctx, read, &pass)
	if err != nil {
		return pass, err
	}
	pass.Compared, p.compared = true, true
	pass.StoreID = standing.state.StreamID
	pass.Entries = map[string]StoredPrivateProject{}
	recovering := standing.state.RecoveryBefore != "" && (standing.state.StreamID == "" || standing.confirmed != standing.state.StreamID)
	marked := standing.marked
	defer func() {
		if recovering || !marked {
			pass.StoreID = ""
		}
		if recovering {
			pass.Entries = nil
		}
	}()
	for project, key := range standing.keys {
		if key.present {
			pass.Entries[project] = StoredPrivateProject{Revision: key.at, Entry: key.entry}
		}
	}
	compared := standing.compared()
	var missing []MissingProject
	for _, project := range compared {
		key, says := standing.keys[project], standing.projects[project]
		if says.standsOnTheList() && !key.present {
			pass.miss(project, says)
			if says.NewestState == privacyentry.Committed || says.NewestState == privacyentry.Preparing && key.created.After(says.NewestAt) {
				missing = append(missing, MissingProject{Project: project, Revision: says.Newest, State: says.NewestState})
			}
		}
	}
	var unprepared error
	if len(missing) > 0 {
		var prepared map[string]ProjectPrivacy
		if prepare != nil {
			prepared, unprepared = prepare(ctx, missing)
		}
		for _, project := range missing {
			says, answered := prepared[project.Project]
			if !answered {
				says = standing.projects[project.Project]
				says.Deferred = true
			}
			standing.projects[project.Project] = says
			pass.Again = pass.Again || says.Deferred && (answered || unprepared == nil)
		}
	}
	complete := unprepared == nil
	for _, project := range compared {
		key, says := standing.keys[project], standing.projects[project]
		if says.Deferred {
			complete = false
			continue
		}
		if key.act(says) == leaveKey {
			pass.Unexplained = append(pass.Unexplained, UnexplainedProject{Project: project, Revision: key.entry.Revision, State: key.entry.State})
			complete = complete && key.present
		}
	}
	writeCtx := ctx
	cancel := func() {}
	started := false
	beginWrites := func() {
		if !started {
			writeCtx, cancel = privateProjectsWrites(ctx, p.client.ownClock())
			started = true
		}
	}
	defer func() { cancel() }()
	slices.SortStableFunc(compared, func(a, b string) int {
		priority := func(project string) int {
			key, says := standing.keys[project], standing.projects[project]
			if key.act(says) == writeKey && !key.present {
				return 0
			}
			return 1
		}
		return priority(a) - priority(b)
	})
	var failed []error
	for _, project := range compared {
		key, says := standing.keys[project], standing.projects[project]
		if says.Deferred {
			continue
		}
		var err error
		switch key.act(says) {
		case writeKey:
			beginWrites()
			var revision uint64
			revision, err = p.write(writeCtx, project, key.at, says)
			if err == nil {
				pass.Put = append(pass.Put, project)
				pass.Entries[project] = StoredPrivateProject{Revision: revision, Entry: entryOf(says)}
			}
		case deleteKey:
			beginWrites()
			err = p.kv.DeleteWithin(writeCtx, project, jetstream.LastRevision(key.at))
			if err == nil {
				pass.Deleted = append(pass.Deleted, project)
				delete(pass.Entries, project)
			}
		}
		if standing.raced(project, err) {
			pass.Again, complete = true, false
			delete(pass.Entries, project)
			continue
		}
		if err != nil {
			delete(pass.Entries, project)
			failed = append(failed, fmt.Errorf("write %s in KV bucket %s: %w", project, PrivateProjectsBucket, err))
			if _, answered := errors.AsType[*nats.APIError](err); !answered {
				stored := len(pass.Put)+len(pass.Deleted) > 0
				pass.Again = pass.Again || outOfTime(writeCtx, err) && (stored || len(failed) == 1)
				break
			}
		}
	}
	if len(failed) > 0 {
		return pass, errors.Join(append(failed, unprepared)...)
	}
	if !complete {
		pass.readFailed = unprepared != nil
		return pass, unprepared
	}
	if recovering {
		return pass, nil
	}
	if !standing.marked || len(pass.Put) > 0 || len(pass.Deleted) > 0 {
		beginWrites()
		if _, err := p.kv.UpdateWithin(writeCtx, PrivateProjectsSyncedKey, []byte(p.client.ownClock().Now().UTC().Format(time.RFC3339Nano)), standing.marker); err != nil {
			if standing.raced(PrivateProjectsSyncedKey, err) {
				pass.Compared, pass.Again = false, true
				return pass, nil
			}
			pass.Again = pass.Again || outOfTime(writeCtx, err)
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
		marked = true
		return pass, nil
	}
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{began: began, named: standing.named(), projects: standing.projects, entries: pass.Entries, state: standing.state}
	}
	return pass, nil
}

func outOfTime(ctx context.Context, err error) bool {
	return !errors.Is(err, ErrPublishDenied) && (ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded))
}

func entryOf(says ProjectPrivacy) privacyentry.Entry {
	return privacyentry.Entry{Revision: says.Newest, State: says.NewestState, SlackChannels: says.SlackChannels}
}

func samePrivacy(a, b ProjectPrivacy) bool {
	return a.Explained == b.Explained && a.Deferred == b.Deferred && a.NewestAt.Equal(b.NewestAt) && privacyentry.Equal(entryOf(a), entryOf(b))
}

func (p *PrivateProjects) write(ctx context.Context, project string, at uint64, says ProjectPrivacy) (uint64, error) {
	return p.kv.UpdateWithin(ctx, project, privacyentry.Encode(entryOf(says)), at)
}

type projectKey struct {
	at      uint64
	present bool
	created time.Time
	entry   privacyentry.Entry
}

func readProjectKey(entry nats.KeyValueEntry) projectKey {
	key := projectKey{at: entry.Revision(), present: entry.Operation() == nats.KeyValuePut, created: entry.Created()}
	if key.present {
		var ok bool
		key.entry, ok = privacyentry.Decode(entry.Value())
		if !ok {
			key.entry.Revision = entry.Created().UnixMicro()
		}
	}
	return key
}

type keyAct int

const (
	keepKey keyAct = iota
	writeKey
	deleteKey
	leaveKey
)

func (k projectKey) act(says ProjectPrivacy) keyAct {
	switch {
	case !says.Explained:
		return leaveKey
	case k.present && says.NewestState == privacyentry.Cancelled:
		return deleteKey
	case says.NewestState != privacyentry.Preparing && says.NewestState != privacyentry.Committed, k.present && privacyentry.Equal(k.entry, entryOf(says)):
		return keepKey
	}
	return writeKey
}

type privateProjectsStanding struct {
	keys      map[string]projectKey
	projects  map[string]ProjectPrivacy
	marked    bool
	marker    uint64
	confirmed string
	state     StreamState
	fromCopy  []string
}

func (s privateProjectsStanding) raced(key string, err error) bool {
	return IsCASConflict(err) && !slices.Contains(s.fromCopy, key)
}

func (s privateProjectsStanding) named() map[string]int64 {
	named := make(map[string]int64, len(s.keys))
	for project, key := range s.keys {
		if key.present {
			named[project] = key.entry.Revision
		}
	}
	return named
}

func (s privateProjectsStanding) compared() []string {
	projects := slices.Collect(maps.Keys(s.projects))
	for project, key := range s.keys {
		if key.present {
			projects = append(projects, project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

func (p *PrivateProjects) listStanding(ctx context.Context, read ReadPrivacy, pass *privateProjectsPass) (privateProjectsStanding, error) {
	for {
		listed, err := p.kv.HeldEntries(ctx, ">")
		if unread, ok := errors.AsType[*UnreadKeysError](err); ok && p.compared {
			err = errors.Join(err, pass.missBeside(ctx, read, listed, unread.Keys))
		}
		if err != nil {
			return privateProjectsStanding{}, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.copies.Listed(p.client.log(), PrivateProjectsBucket, listed)
		standing := privateProjectsStanding{keys: make(map[string]projectKey, len(listed.Entries)+len(listed.Deleted)), state: listed.State, fromCopy: listed.FromCopy}
		changed := false
		for _, entry := range slices.Concat(listed.Entries, listed.Deleted) {
			switch {
			case entry.Key() == PrivateProjectsSyncedKey:
				standing.marker = entry.Revision()
				if entry.Operation() == nats.KeyValuePut && !slices.Contains(listed.FromCopy, PrivateProjectsSyncedKey) {
					block, err := askLeader(ctx, p.kv, func(_ []byte, err error) bool { return !notTheLeaders(err) },
						func(ctx context.Context) ([]byte, error) {
							return p.client.StoredHeaderBlock(ctx, listed.State.Name, entry.Revision())
						})
					if errors.Is(err, ErrNoMessage) {
						changed = true
						continue
					}
					if err != nil {
						return privateProjectsStanding{}, err
					}
					standing.marked = listenerwire.CheckOperatorEndKey(block) == nil
				}
			case entry.Key() == "confirmed":
				if entry.Operation() == nats.KeyValuePut {
					standing.confirmed = string(entry.Value())
				}
			case projectKeyPattern.MatchString(entry.Key()):
				standing.keys[entry.Key()] = readProjectKey(entry)
			}
		}
		if changed {
			continue
		}
		if standing.projects, err = read(ctx, standing.named()); err != nil {
			pass.readFailed = true
			return privateProjectsStanding{}, err
		}
		after, err := p.kv.ReadLeadersState(ctx)
		if err != nil {
			return privateProjectsStanding{}, err
		}
		if after.Unchanged(listed.State) {
			return standing, nil
		}
	}
}

func (pass *privateProjectsPass) missBeside(ctx context.Context, read ReadPrivacy, listed Held, unread []string) error {
	projects, err := read(ctx, nil)
	if err != nil {
		return err
	}
	held := slices.Clone(unread)
	for _, entry := range listed.Entries {
		held = append(held, entry.Key())
	}
	for project, says := range projects {
		if says.standsOnTheList() && !slices.Contains(held, project) {
			pass.miss(project, says)
		}
	}
	return nil
}

// Confirm reads the entry between two leader store reads and accepts only its exact identity.
func (p *PrivateProjects) Confirm(ctx context.Context, project, storeID string, expected StoredPrivateProject) (bool, error) {
	if err := p.mu.lock(ctx); err != nil {
		return false, err
	}
	defer p.mu.unlock()
	if p.kv.Conn() == nil || p.kv.Conn() != p.client.ConnectedConn() {
		return false, ErrReconnecting
	}
	before, err := p.kv.ReadLeadersState(ctx)
	if err != nil {
		return false, err
	}
	if storeID == "" || before.StreamID != storeID {
		return false, nil
	}
	entry, err := p.kv.GetListedFromLeader(ctx, project)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	after, err := p.kv.ReadLeadersState(ctx)
	if err != nil {
		return false, err
	}
	value, ok := privacyentry.Decode(entry.Value())
	return after.Unchanged(before) && entry.Revision() == expected.Revision &&
		ok && privacyentry.Equal(value, expected.Entry), nil
}
