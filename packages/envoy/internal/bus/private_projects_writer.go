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

	"github.com/sjawhar/envoy/internal/contracts"
)

const PrivateProjectsSyncedKey = "synced"

const (
	switchPreparing = "preparing"
	switchCommitted = "committed"
)

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	client *Client

	mu     sync.Mutex
	kv     KeyValue
	listed *privateProjectsListed
}

type privateProjectsListed struct {
	named    map[string]int64
	projects map[string]ProjectPrivacy
	state    StreamState
}

// ProjectPrivacy is what the database says of one project. Newest and NewestState are the revision
// and the state of its newest switch, and NamedState the state of the switch whose revision the
// project's key names: zero and empty where the database holds no such row. The zero value is a
// project the database does not have.
type ProjectPrivacy struct {
	Exists, Private bool
	Newest          int64
	NewestState     string
	NamedState      string
}

// UnexplainedProject is a project that the bucket or the database calls private while the other
// does not, with no row of a person's switch that says why. Revision and State are the switch its
// key names, zero and empty where the key names none or the bucket holds no key.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
	Read     ProjectPrivacy
}

type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
}

// ReadPrivacy reads what the database says of every project that is private, that has a switch to
// private neither cancelled nor older than a cancelled one, or that named names, each with the
// revision its key names.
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
	if last := p.listed; last != nil {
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
	compared := standing.compared()
	complete := true
	for _, project := range compared {
		if key, says := standing.keys[project], standing.projects[project]; key.act(says) == leaveKey {
			pass.Unexplained = append(pass.Unexplained, UnexplainedProject{
				Project: project, Revision: key.revision, State: key.state, Read: says,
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
			if err = p.write(ctx, project, key.at, says); err == nil {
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
		if _, err := p.kv.PutWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
	}
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{named: standing.named(), projects: standing.projects, state: standing.state}
	}
	return pass, nil
}

func (p *PrivateProjects) write(ctx context.Context, project string, at uint64, says ProjectPrivacy) error {
	value := []byte(strconv.FormatInt(says.Newest, 10) + " " + says.NewestState)
	var err error
	if at == 0 {
		_, err = p.kv.CreateWithin(ctx, project, value)
	} else {
		_, err = p.kv.UpdateWithin(ctx, project, value, at)
	}
	return err
}

type projectKey struct {
	at       uint64
	revision int64
	state    string
}

func readProjectKey(at uint64, value string) projectKey {
	key := projectKey{at: at}
	number, state, _ := strings.Cut(value, " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	if err == nil && revision > 0 && (state == switchPreparing || state == switchCommitted) {
		key.revision, key.state = revision, state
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
	held, namesRow := k.at != 0, k.revision != 0
	switch {
	case !says.Exists,
		namesRow && says.NamedState == "",
		k.state == switchCommitted && says.NamedState == switchPreparing,
		says.Private != (says.NewestState == switchCommitted),
		held && !namesRow && !says.Private:
		return leaveKey
	case says.NewestState != switchCommitted && says.NewestState != switchPreparing:
		if held {
			return deleteKey
		}
		return keepKey
	case k.revision == says.Newest && k.state == says.NewestState:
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
				standing.keys[entry.Key()] = readProjectKey(entry.Revision(), string(entry.Value()))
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
