package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const PrivateProjectsSyncedKey = "synced"

// PrivateProjectsMarker says whether listed holds an entry of the completion marker, a deletion that the
// NATS server wrote among them, and whether it counts: the server did not write it, and its value is a time
// in the one form Dispatch writes, in UTC and in RFC3339Nano (time.Time.UTC, then Format with
// time.RFC3339Nano). A time in another zone, or one whose fraction ends in a zero, does not count.
func PrivateProjectsMarker(listed Held) (found, counts bool) {
	for _, entry := range listed.Entries {
		if entry.Key() == PrivateProjectsSyncedKey {
			return true, markerCounts(entry)
		}
	}
	return false, false
}

func markerCounts(entry nats.KeyValueEntry) bool {
	return PrivateProjectsMarkerCounts(string(entry.Value()), isServerWritten(entry))
}

// PrivateProjectsMarkerCounts says whether a completion marker with this value counts: the NATS server did
// not write it, and the value is a UTC time in the one form Dispatch writes, time.RFC3339Nano, so that it
// formats back to the same string. A deleted marker has no value, so it does not count.
func PrivateProjectsMarkerCounts(value string, fromServer bool) bool {
	at, err := time.Parse(time.RFC3339Nano, value)
	return !fromServer && err == nil && at.Location() == time.UTC && at.UTC().Format(time.RFC3339Nano) == value
}

// PrivateProjectsListedFor is how long a Sync or listener trusts a complete list while its stream
// reads as unmoved. NATS can lose readable bytes without changing that state, so another full list
// must renew freshness. It stays below privateprojects.Interval so each timed writer pass lists in full.
const PrivateProjectsListedFor = 3 * time.Second

const privateProjectsWriteWait = 2 * time.Second

const (
	switchPreparing = "preparing"
	switchCommitted = "committed"
	switchCancelled = "cancelled"
)

const (
	foundDeletion = "a deletion"
	foundOther    = "another value"
)

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	client     *Client
	unreadable *metrics.Counter

	mu     sync.Mutex
	kv     KeyValue
	listed *privateProjectsListed
	copies CopyNote
}

type privateProjectsListed struct {
	began    time.Time
	named    map[string]int64
	projects map[string]ProjectPrivacy
	refused  []string
	state    StreamState
}

// ProjectPrivacy is what the database says of one project: whether its switches explain it and its
// key, and the revision and the state of the newest one. The zero value is a project the database
// does not have.
type ProjectPrivacy struct {
	Explained   bool
	Newest      int64
	NewestState string
}

func (says ProjectPrivacy) public() bool {
	return says.Explained && says.NewestState != switchPreparing && says.NewestState != switchCommitted
}

// UnexplainedProject is a project whose key and whose rows in the database no person's switch
// explains together. Revision and State are what its key names: 0 where the bucket holds no key, or
// an entry that Dispatch did not write (ForeignEntry). A key that somebody wrote by hand has no
// state, and stands for a switch to private at the microsecond at which NATS stored it, so it too is
// repaired once.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// ForeignEntry is an entry that Dispatch did not write, under a project's key or as the completion
// marker, and that a Sync replaced. Found is "a deletion", the value where it names a switch's
// revision and state, or "another value", which is not shown because it can be any message's text.
type ForeignEntry struct {
	Key   string
	Found string
}

// PrivateProjectsSync is what a Sync did. Unreadable is how many keys the stream's leader lists and
// neither it nor another copy of the stream gives, so the Sync wrote nothing, and how often the guard of
// a key's first write found one more of these, so it left that key.
// The caller adds it to its process's envoy_unreadable_subject_total, under
// PrivateProjectsUnreadableSeries.
type PrivateProjectsSync struct {
	Compared       bool
	Overtaken      bool
	Marked         bool
	Complete       bool
	RewritesFailed bool
	Put, Deleted   []string
	NoProject      []string
	Foreign        []ForeignEntry
	Rewritten      []string
	Refused        []string
	Lost           []string
	Unexplained    []UnexplainedProject
	Unreadable     int64
}

func PrivateProjectsUnreadableSeries() UnreadableSeries {
	return UnreadableSeries{Stream: "KV_" + PrivateProjectsBucket, Writer: "private_projects"}
}

// ReadPrivacy reads what the database says of every project that is private, that has a newest
// switch other than a cancelled one, or that named names, each with the revision its key names.
type ReadPrivacy = func(ctx context.Context, named map[string]int64) (map[string]ProjectPrivacy, error)

const PrivateProjectsNoGrantBackoff = time.Minute

func ConnectPrivateProjects(urls []string, options ...ConnectOption) (*PrivateProjects, error) {
	options = append([]ConnectOption{WithCopiedBucketNoGrantBackoff(PrivateProjectsNoGrantBackoff), WithStreamMessageReads()}, options...)
	client, err := Connect(urls, append(options, WithKeptBuckets(PrivateProjectsBucket))...)
	if err != nil {
		return nil, err
	}
	unreadable := RegisterUnreadableSubjects(metrics.New())
	client.subjectGuard.Unreadable = unreadable
	return &PrivateProjects{client: client, unreadable: unreadable}, nil
}

func (p *PrivateProjects) Connected() bool { return p.client.Connected() }

func (p *PrivateProjects) AwaitConnected(ctx context.Context) bool {
	return p.client.AwaitConnected(ctx)
}

func (p *PrivateProjects) Close() { p.client.Close() }

// Sync compares the bucket's project keys with what read answers, writes each key a switch in the
// database explains and deletes each key a cancelled one ends, and answers the projects neither
// explains, also where a write failed. It never deletes the key of one of those. The completion
// marker waits for each private project to have its key and not for an explanation: a listener that
// has read no marker since it started takes every project for public. Sync writes the marker only over the
// number that it read, and writes it again where it does not count (PrivateProjectsMarker) or was stored
// without that condition. Where another writer moved the marker after the list, Compared is false with no
// error, and the next Sync compares again.
//
// Three forms of an entry do not count as written by Dispatch or by a person: one with the headers of a
// message that the NATS server wrote, or with a header block in any other form than JetStream's own, one with
// an empty value, and one whose value is a JSON object. Of the three, only the first applies to a deletion.
// Sync tells read of no such entry, and puts in its place what read says of the project: its key, or a
// deletion where read says nothing of it.
//
// A key that the leader lists and does not give, and that another copy gave, is written again over its own
// number, since a reader that asks the leader goes on failing there: a deletion as a deletion where the
// database says that the project is public, and a key that no switch changes with the bytes that it holds,
// whether a switch explains it or not. A key without a readable switch, which stands for the time at which
// NATS stored it, stays as it is until a switch explains it. The keys that the leader gave are written first,
// then those that only a copy gave and a switch changes, then those that are written again as they stand, the
// deletions that are not Dispatch's own before the others: all of them share one limit.
//
// Any other deletion that is not shown to be Dispatch's own (CheckPrivateProjectsDeletion) does not stay either:
// a reader that checks it refuses the whole list. A deletion by hand is one, and so is each that only another
// copy gave, since a copy gives no headers. Where the database says that the project is public, it is written
// again as a deletion. Where the database does not have the project, the key is written again, as of a switch to
// private now: a key of such a project counts as private too, and its caller makes the project again.
//
// A leader that cannot open the block of a key finds no number for it, and refuses each write over the number
// that the key has. Refused names those keys. The completion marker does not wait for one whose project the
// database calls public: whatever stands there, no private project reads as public for it.
func (p *PrivateProjects) Sync(ctx context.Context, read ReadPrivacy) (PrivateProjectsSync, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	conn := p.client.ConnectedConn()
	if conn == nil {
		return PrivateProjectsSync{}, ErrReconnecting
	}
	if wait := CopiedBucketGrantWait(conn, PrivateProjectsBucket); wait > 0 {
		return PrivateProjectsSync{}, fmt.Errorf("KV_%s: %w: asks again in %s, when the backoff after the refusal of its open ends (%w)",
			PrivateProjectsBucket, ErrPublishDenied, wait.Round(time.Second), ErrCopiedBucketGrantBackoff)
	}
	if p.kv.Conn() != conn {
		kv, err := OpenKeyValue(ctx, conn, p.client.JS(), PrivateProjectsBucket)
		if err != nil {
			return PrivateProjectsSync{}, fmt.Errorf("open KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.kv = kv
	}
	synced, err := p.sync(ctx, read)
	if err != nil && !synced.readFailed {
		p.kv = KeyValue{}
	}
	return synced.PrivateProjectsSync, err
}

type privateProjectsPass struct {
	PrivateProjectsSync
	readFailed bool
}

func (p *PrivateProjects) sync(ctx context.Context, read ReadPrivacy) (privateProjectsPass, error) {
	var pass privateProjectsPass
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
		if maps.Equal(projects, last.projects) && state.Unchanged(last.state) {
			pass.Compared, pass.Marked, pass.Complete, pass.Refused = true, true, true, last.refused
			return pass, nil
		}
	}
	standing, err := p.listStanding(ctx, read, &pass)
	if err != nil {
		return pass, err
	}
	pass.Compared, pass.Marked = true, standing.markedForListeners
	ctx, cancel := clock.WithShownTimeout(p.client.ownClock(), ctx, privateProjectsWriteWait)
	defer cancel()
	var changed, copied, again []string
	complete := true
	for _, project := range standing.compared() {
		switch key := standing.keys[project]; standing.act(project) {
		case writeKey, restoreKey, deleteKey:
			if slices.Contains(standing.fromCopy, project) {
				copied = append(copied, project)
			} else {
				changed = append(changed, project)
			}
		case leaveKey:
			pass.Unexplained = append(pass.Unexplained, UnexplainedProject{
				Project: project, Revision: key.revision, State: key.state,
			})
			complete = complete && key.at != 0 && key.foreign != foundDeletion
		}
	}
	for _, project := range slices.Concat(standing.unproven, standing.copied) {
		if act := standing.act(project); act == keepKey || act == leaveKey && standing.keys[project].at != 0 {
			again = append(again, project)
		}
	}
	var failed []error
	onlyRewrites, counted := true, p.countedUnreadable()
	for i, project := range slices.Concat(changed, copied, again) {
		key, says := standing.keys[project], standing.projects[project]
		var err error
		switch standing.act(project) {
		case restoreKey:
			says = ProjectPrivacy{Newest: began.UnixMicro(), NewestState: switchCommitted}
			if err = p.write(ctx, project, key.at, standing.deleted[project], says); err == nil {
				pass.NoProject = append(pass.NoProject, project)
			}
		case writeKey:
			if err = p.write(ctx, project, key.at, standing.deleted[project], says); err == nil {
				pass.Put = append(pass.Put, project)
			}
		case deleteKey:
			if err = p.kv.DeleteWithin(ctx, project, jetstream.LastRevision(key.at)); err == nil && key.foreign == "" {
				pass.Deleted = append(pass.Deleted, project)
			}
		default:
			if err = p.writeAgain(ctx, project, key, standing.deleted[project]); err == nil {
				pass.Rewritten = append(pass.Rewritten, project)
			}
		}
		if err == nil && key.foreign != "" {
			pass.Foreign = append(pass.Foreign, ForeignEntry{Key: project, Found: key.foreign})
		}
		if IsCASConflict(err) {
			unnumbered := WrongLastSequenceAtZero(err)
			if unnumbered {
				pass.Refused = append(pass.Refused, project)
			} else {
				pass.Overtaken, pass.Lost = true, append(pass.Lost, project)
			}
			complete = complete && unnumbered && says.public()
			continue
		}
		if err != nil {
			onlyRewrites = onlyRewrites && i >= len(changed)+len(copied)
			failed = append(failed, fmt.Errorf("write %s in KV bucket %s: %w", project, PrivateProjectsBucket, err))
			if _, answered := errors.AsType[*nats.APIError](err); !answered && !errors.Is(err, ErrUnreadableSubject) {
				break
			}
		}
	}
	pass.Unreadable = p.countedUnreadable() - counted
	if len(failed) > 0 {
		pass.RewritesFailed = onlyRewrites
		return pass, errors.Join(failed...)
	}
	if !complete {
		return pass, nil
	}
	if !standing.marked || len(pass.Put)+len(pass.Deleted)+len(pass.NoProject)+len(pass.Rewritten)+len(pass.Foreign) > 0 {
		if _, err := p.kv.UpdateWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)), standing.marker); err != nil {
			if WrongLastSequenceAtZero(err) {
				pass.Refused = append(pass.Refused, PrivateProjectsSyncedKey)
				return pass, nil
			}
			if IsCASConflict(err) {
				pass.Compared, pass.Marked, pass.Overtaken = false, false, true
				return pass, nil
			}
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
		pass.Marked, pass.Complete = true, true
		if standing.foreignMarker != "" {
			pass.Foreign = append(pass.Foreign, ForeignEntry{Key: PrivateProjectsSyncedKey, Found: standing.foreignMarker})
		}
		return pass, nil
	}
	pass.Complete = true
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{began: began, named: standing.named(), projects: standing.projects, refused: pass.Refused, state: standing.state}
	}
	return pass, nil
}

func (p *PrivateProjects) countedUnreadable() int64 {
	var counted int64
	for _, series := range p.unreadable.Samples() {
		counted += series.Value
	}
	return counted
}

// write puts what the database says of project over what the list read of its key: its revision at, its
// delete marker's revision deletedAt, or neither where both are 0. A marker later than the list is a later
// switch's, and the write leaves it. A leader that cannot open the marker's block finds no number for it and
// takes a write at 0 alone, which replaces nothing unseen: another copy gave the list that marker.
func (p *PrivateProjects) write(ctx context.Context, project string, at, deletedAt uint64, says ProjectPrivacy) error {
	value := []byte(strconv.FormatInt(says.Newest, 10) + " " + says.NewestState)
	if read := cmp.Or(at, deletedAt); read != 0 {
		_, err := p.kv.UpdateWithin(ctx, project, value, read)
		if at == 0 && WrongLastSequenceAtZero(err) {
			_, err = p.kv.UpdateWithin(ctx, project, value, 0)
		}
		return err
	}
	var refused error
	series, subject := PrivateProjectsUnreadableSeries(), "$KV."+PrivateProjectsBucket+"."+project
	_, err := CreateIfAbsentKeepingRead(ctx, p.client.subjectGuard, series.Stream, subject, series.Writer, func(ctx context.Context) (uint64, error) {
		revision, err := p.kv.UpdateWithin(ctx, project, value, 0)
		refused = err
		return revision, err
	})
	if WrongLastSequenceAtZero(refused) {
		return refused
	}
	if errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrChangedSinceRead) || errors.Is(err, ErrWriteUnknown) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return err
}

func (p *PrivateProjects) writeAgain(ctx context.Context, project string, key projectKey, deletedAt uint64) error {
	if key.at == 0 {
		return p.kv.DeleteWithin(ctx, project, jetstream.LastRevision(deletedAt))
	}
	_, err := p.kv.UpdateWithin(ctx, project, key.value, key.at)
	return err
}

type projectKey struct {
	at       uint64
	revision int64
	state    string
	value    []byte
	foreign  string
}

func readProjectKey(entry nats.KeyValueEntry) projectKey {
	number, state, _ := strings.Cut(string(entry.Value()), " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	named := err == nil && revision > 0 && (state == switchPreparing || state == switchCommitted)
	switch foreign := foreignValue(entry); {
	case foreign && named && entry.Operation() == nats.KeyValuePut:
		return projectKey{at: entry.Revision(), foreign: string(entry.Value())}
	case foreign:
		return projectKey{at: entry.Revision(), foreign: foundIn(entry)}
	case !named:
		revision, state = entry.Created().UnixMicro(), ""
	}
	return projectKey{at: entry.Revision(), revision: revision, state: state, value: entry.Value()}
}

func foundIn(entry nats.KeyValueEntry) string {
	if entry.Operation() != nats.KeyValuePut {
		return foundDeletion
	}
	return foundOther
}

func foreignValue(entry nats.KeyValueEntry) bool {
	var object map[string]json.RawMessage
	return isServerWritten(entry) || len(entry.Value()) == 0 ||
		json.Unmarshal(entry.Value(), &object) == nil && object != nil
}

type keyAct int

const (
	keepKey keyAct = iota
	writeKey
	deleteKey
	leaveKey
	restoreKey
)

func (k projectKey) act(says ProjectPrivacy) keyAct {
	switch {
	case !says.Explained:
		return leaveKey
	case k.at != 0 && says.public():
		return deleteKey
	case says.public(), k.revision == says.Newest && k.state == says.NewestState:
		return keepKey
	}
	return writeKey
}

type privateProjectsStanding struct {
	keys               map[string]projectKey
	deleted            map[string]uint64
	fromCopy           []string
	copied             []string
	unproven           []string
	projects           map[string]ProjectPrivacy
	marked             bool
	markedForListeners bool
	marker             uint64
	foreignMarker      string
	state              StreamState
}

func (s privateProjectsStanding) act(project string) keyAct {
	key := s.keys[project]
	says, known := s.projects[project]
	switch {
	case !known && key.foreign != "":
		return deleteKey
	case !known && key.at == 0:
		return restoreKey
	}
	return key.act(says)
}

func (s privateProjectsStanding) named() map[string]int64 {
	named := make(map[string]int64, len(s.keys)+len(s.copied)+len(s.unproven))
	for _, project := range slices.Concat(s.copied, s.unproven) {
		named[project] = 0
	}
	for project, key := range s.keys {
		if key.foreign == "" {
			named[project] = key.revision
		}
	}
	return named
}

func (s privateProjectsStanding) compared() []string {
	projects := slices.AppendSeq(slices.Concat(s.copied, s.unproven), maps.Keys(s.keys))
	projects = slices.AppendSeq(projects, maps.Keys(s.projects))
	slices.Sort(projects)
	return slices.Compact(projects)
}

func (p *PrivateProjects) listStanding(ctx context.Context, read ReadPrivacy, pass *privateProjectsPass) (privateProjectsStanding, error) {
	for {
		listed, err := p.kv.HeldEntries(ctx, ">")
		if err != nil {
			if unread, ok := errors.AsType[*UnreadKeysError](err); ok {
				pass.Unreadable = int64(len(unread.Keys))
			}
			return privateProjectsStanding{}, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.copies.Listed(p.client.log(), PrivateProjectsBucket, listed)
		standing := privateProjectsStanding{
			keys: make(map[string]projectKey, len(listed.Entries)), deleted: listed.Deleted, fromCopy: listed.FromCopy,
			marker: listed.Deleted[PrivateProjectsSyncedKey], state: listed.State,
		}
		for _, entry := range listed.Entries {
			switch key := entry.Key(); {
			case key == PrivateProjectsSyncedKey:
				standing.marker = entry.Revision()
				if standing.markedForListeners = markerCounts(entry); !standing.markedForListeners {
					standing.foreignMarker = foundIn(entry)
					continue
				}
				block, given := leaderBlock(entry)
				standing.marked = given && listenerwire.CheckOperatorEndKey(block) == nil
			case projectKeyPattern.MatchString(key):
				standing.keys[key] = readProjectKey(entry)
			}
		}
		standing.unproven = unprovenDeletions(listed)
		for _, key := range listed.FromCopy {
			if projectKeyPattern.MatchString(key) && (listed.Deleted[key] != 0 || standing.keys[key].state != "") {
				standing.copied = append(standing.copied, key)
			}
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

func unprovenDeletions(listed Held) []string {
	var unproven []string
	for _, project := range slices.Sorted(maps.Keys(listed.deletionBlocks)) {
		if projectKeyPattern.MatchString(project) && CheckPrivateProjectsDeletion(listed.deletionBlocks[project]) != nil {
			unproven = append(unproven, project)
		}
	}
	return unproven
}
