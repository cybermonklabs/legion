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
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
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
	client *Client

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

type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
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
	return &PrivateProjects{client: client}, nil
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
// has read no marker since it started takes every project for public. Where another writer moved the
// marker after the list, Compared is false with no error, and the next Sync compares again.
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
		eventline.APIError("PrivateProjects.sync", "STREAM.INFO", err)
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
			if _, answered := errors.AsType[*nats.APIError](err); !answered {
				break
			}
		}
	}
	if len(failed) > 0 {
		return pass, errors.Join(failed...)
	}
	if !complete {
		return pass, nil
	}
	if !standing.marked || len(pass.Put) > 0 || len(pass.Deleted) > 0 {
		if _, err := p.kv.UpdateWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)), standing.marker); err != nil {
			if IsCASConflict(err) {
				pass.Compared = false
				return pass, nil
			}
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
		return pass, nil
	}
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{began: began, named: standing.named(), projects: standing.projects, state: standing.state}
	}
	return pass, nil
}

func (p *PrivateProjects) write(ctx context.Context, project string, at, listed uint64, says ProjectPrivacy) error {
	value := []byte(strconv.FormatInt(says.Newest, 10) + " " + says.NewestState)
	_, err := p.kv.UpdateWithin(ctx, project, value, at)
	if at != 0 || !IsCASConflict(err) {
		return err
	}
	marker, readErr := p.kv.newestMarkerWithin(ctx, project)
	if readErr != nil {
		return fmt.Errorf("read its delete marker: %w", readErr)
	}
	if marker == 0 || marker > listed {
		return err
	}
	_, err = p.kv.UpdateWithin(ctx, project, value, marker)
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
	marker   uint64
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
		changed := false
		for _, entry := range held {
			switch {
			case entry.Key() == PrivateProjectsSyncedKey:
				standing.marker = entry.Revision()
				block, err := p.client.StoredHeaderBlock(ctx, listed.Name, entry.Revision())
				if errors.Is(err, ErrNoMessage) {
					changed = true
					continue
				}
				if err != nil {
					return privateProjectsStanding{}, err
				}
				standing.marked = listenerwire.CheckOperatorEndKey(block) == nil
			case projectKeyPattern.MatchString(entry.Key()):
				standing.keys[entry.Key()] = readProjectKey(entry)
			}
		}
		if changed {
			continue
		}
		if standing.marker == 0 {
			// HeldEntries leaves out a delete marker, and a write over one has to name its revision.
			newest, err := p.kv.newestWatched(ctx, PrivateProjectsSyncedKey)
			if err != nil {
				return privateProjectsStanding{}, err
			}
			if deleted, ok := newest[PrivateProjectsSyncedKey]; ok {
				standing.marker = deleted.Revision()
			}
		}
		if standing.projects, err = read(ctx, standing.named()); err != nil {
			pass.readFailed = true
			return privateProjectsStanding{}, err
		}
		after, err := p.kv.ReadStreamState(ctx)
		eventline.APIError("PrivateProjects.listStanding", "STREAM.INFO", err)
		if err != nil {
			return privateProjectsStanding{}, err
		}
		if after.Unchanged(listed) {
			return standing, nil
		}
	}
}
