package bus

import (
	"context"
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
)

const PrivateProjectsSyncedKey = "synced"

// PrivateProjectsListedFor is how long a Sync trusts the list of an earlier one whose stream reads
// as unmoved. Where NATS loses a message that the list read, the stream can read as it did before
// the list, so only another list shows the loss. It has to stay below privateprojects.Interval, so
// that each timed pass lists in full.
const PrivateProjectsListedFor = 3 * time.Second

const privateProjectsWriteWait = 2 * time.Second

const (
	switchPreparing = "preparing"
	switchCommitted = "committed"
	switchCancelled = "cancelled"
)

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	client     *Client
	unreadable *metrics.Counter

	mu     sync.Mutex
	kv     KeyValue
	listed *privateProjectsListed
}

type privateProjectsListed struct {
	began    time.Time
	named    map[string]int64
	projects map[string]ProjectPrivacy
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

// UnexplainedProject is a project whose key and whose rows in the database no person's switch
// explains together. Revision and State are what its key names: 0 where the bucket holds no key. A
// key that somebody wrote by hand has no state, and stands for a switch to private at the
// microsecond at which NATS stored it, so it too is repaired once.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// PrivateProjectsSync is what a Sync did. Unreadable is how often the guard of a key's first write
// found that the stream's leader lists a record of the key and cannot read it, and so wrote nothing.
// The caller adds it to its process's envoy_unreadable_subject_total, under
// PrivateProjectsUnreadableSeries.
type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
	Unreadable   int64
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
// has read no marker since it started takes every project for public.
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
		state, err := p.kv.ReadStreamState(ctx)
		if err != nil {
			return pass, err
		}
		if maps.Equal(projects, last.projects) && state.Unchanged(last.state) {
			pass.Compared = true
			return pass, nil
		}
	}
	standing, err := p.listStanding(ctx, read, &pass)
	if err != nil {
		return pass, err
	}
	pass.Compared = true
	ctx, cancel := clock.WithShownTimeout(p.client.ownClock(), ctx, privateProjectsWriteWait)
	defer cancel()
	compared := standing.compared()
	complete := true
	for _, project := range compared {
		if key, says := standing.keys[project], standing.projects[project]; key.act(says) == leaveKey {
			pass.Unexplained = append(pass.Unexplained, UnexplainedProject{
				Project: project, Revision: key.revision, State: key.state,
			})
			complete = complete && key.at != 0
		}
	}
	var failed []error
	counted := p.countedUnreadable()
	for _, project := range compared {
		key, says := standing.keys[project], standing.projects[project]
		var err error
		switch key.act(says) {
		case writeKey:
			if err = p.write(ctx, project, key.at, standing.state.LastSeq, says); err == nil {
				pass.Put = append(pass.Put, project)
			}
		case deleteKey:
			if err = p.kv.DeleteWithin(ctx, project, jetstream.LastRevision(key.at)); err == nil {
				pass.Deleted = append(pass.Deleted, project)
			}
		}
		if IsCASConflict(err) {
			complete = false
			continue
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("write %s in KV bucket %s: %w", project, PrivateProjectsBucket, err))
			if _, answered := errors.AsType[*nats.APIError](err); !answered && !errors.Is(err, ErrUnreadableSubject) {
				break
			}
		}
	}
	pass.Unreadable = p.countedUnreadable() - counted
	if len(failed) > 0 {
		return pass, errors.Join(failed...)
	}
	if !complete {
		return pass, nil
	}
	if !standing.marked || len(pass.Put) > 0 || len(pass.Deleted) > 0 {
		if _, err := p.kv.PutWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
		return pass, nil
	}
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{began: began, named: standing.named(), projects: standing.projects, state: standing.state}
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

// write puts what the database says of project over what the list read of its key: its revision at, or
// no value where at is 0. A delete marker above listed, the list's last sequence, is a later switch's,
// and the write leaves it.
func (p *PrivateProjects) write(ctx context.Context, project string, at, listed uint64, says ProjectPrivacy) error {
	value := []byte(strconv.FormatInt(says.Newest, 10) + " " + says.NewestState)
	if at != 0 {
		_, err := p.kv.UpdateWithin(ctx, project, value, at)
		return err
	}
	series, subject := PrivateProjectsUnreadableSeries(), "$KV."+PrivateProjectsBucket+"."+project
	_, err := CreateIfAbsent(ctx, p.client.subjectGuard, series.Stream, subject, series.Writer, func(ctx context.Context, expected uint64) (uint64, error) {
		if expected > listed {
			return 0, fmt.Errorf("bus: stream %s, subject %s holds a marker at sequence %d: %w", series.Stream, subject, expected, ErrChangedSinceRead)
		}
		return p.kv.UpdateWithin(ctx, project, value, expected)
	})
	if errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrChangedSinceRead) || errors.Is(err, ErrWriteUnknown) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return err
}

type projectKey struct {
	at       uint64
	revision int64
	state    string
}

func readProjectKey(entry nats.KeyValueEntry) projectKey {
	number, state, _ := strings.Cut(string(entry.Value()), " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	if err != nil || revision <= 0 || state != switchPreparing && state != switchCommitted {
		revision, state = entry.Created().UnixMicro(), ""
	}
	return projectKey{at: entry.Revision(), revision: revision, state: state}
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
	case k.at != 0 && says.NewestState == switchCancelled:
		return deleteKey
	case says.NewestState == switchCancelled, k.revision == says.Newest && k.state == says.NewestState:
		return keepKey
	}
	return writeKey
}

type privateProjectsStanding struct {
	keys     map[string]projectKey
	projects map[string]ProjectPrivacy
	marked   bool
	state    StreamState
}

func (s privateProjectsStanding) named() map[string]int64 {
	named := make(map[string]int64, len(s.keys))
	for project, key := range s.keys {
		named[project] = key.revision
	}
	return named
}

func (s privateProjectsStanding) compared() []string {
	projects := slices.AppendSeq(slices.Collect(maps.Keys(s.keys)), maps.Keys(s.projects))
	slices.Sort(projects)
	return slices.Compact(projects)
}

func (p *PrivateProjects) listStanding(ctx context.Context, read ReadPrivacy, pass *privateProjectsPass) (privateProjectsStanding, error) {
	for {
		listed, held, err := p.kv.HeldEntries(ctx, ">")
		if err != nil {
			return privateProjectsStanding{}, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		standing := privateProjectsStanding{keys: make(map[string]projectKey, len(held)), state: listed}
		for _, entry := range held {
			if entry.Key() == PrivateProjectsSyncedKey {
				standing.marked = true
			} else if projectKeyPattern.MatchString(entry.Key()) {
				standing.keys[entry.Key()] = readProjectKey(entry)
			}
		}
		if standing.projects, err = read(ctx, standing.named()); err != nil {
			pass.readFailed = true
			return privateProjectsStanding{}, err
		}
		after, err := p.kv.ReadStreamState(ctx)
		if err != nil {
			return privateProjectsStanding{}, err
		}
		if after.Unchanged(listed) {
			return standing, nil
		}
	}
}
