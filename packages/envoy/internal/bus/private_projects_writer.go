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
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const PrivateProjectsSyncedKey = "synced"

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

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	client *Client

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
	Rewritten    []string
	Refused      []string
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
//
// A key that the leader lists and does not give, and that another copy gave, is written again over its own
// number, since a reader that asks the leader goes on failing there: a deletion as a deletion where the
// database says that the project is public, and a key that no switch explains with the bytes that it holds. A
// key without a readable switch, which stands for the time at which NATS stored it, stays as it is until a
// switch explains it. The keys that the leader gave are written first, then those that only a copy gave and a
// switch changes, then these: all of them share one limit.
//
// A deletion that is not shown to be Dispatch's own (CheckPrivateProjectsDeletion) does not stay: a reader that
// checks it refuses the whole list. Where the database says that the project is public, it is written again as
// a deletion. Where the database does not have the project, the key is written again, as of a switch to private
// now: a key of such a project counts as private too, and its caller makes the project again.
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
			pass.Compared, pass.Refused = true, last.refused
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
	var changed, copied, again []string
	complete := true
	for _, project := range standing.compared() {
		switch key := standing.keys[project]; standing.act(project) {
		case writeKey, restoreKey, deleteKey:
			if slices.Contains(standing.copied, project) {
				copied = append(copied, project)
			} else {
				changed = append(changed, project)
			}
		case leaveKey:
			pass.Unexplained = append(pass.Unexplained, UnexplainedProject{
				Project: project, Revision: key.revision, State: key.state,
			})
			complete = complete && key.at != 0
		}
	}
	for _, project := range slices.Concat(standing.copied, standing.foreign) {
		if act := standing.act(project); act == keepKey || act == leaveKey && standing.keys[project].at != 0 {
			again = append(again, project)
		}
	}
	var failed []error
	for _, project := range slices.Concat(changed, copied, again) {
		key, says := standing.keys[project], standing.projects[project]
		var err error
		switch standing.act(project) {
		case restoreKey:
			says = ProjectPrivacy{Newest: began.UnixMicro(), NewestState: switchCommitted}
			fallthrough
		case writeKey:
			if err = p.write(ctx, project, key.at, standing.deleted[project], says); err == nil {
				pass.Put = append(pass.Put, project)
			}
		case deleteKey:
			if err = p.kv.DeleteWithin(ctx, project, jetstream.LastRevision(key.at)); err == nil {
				pass.Deleted = append(pass.Deleted, project)
			}
		default:
			if err = p.writeAgain(ctx, project, key, standing.deleted[project]); err == nil {
				pass.Rewritten = append(pass.Rewritten, project)
			}
		}
		if IsCASConflict(err) {
			unnumbered := WrongLastSequenceAtZero(err)
			if unnumbered {
				pass.Refused = append(pass.Refused, project)
			}
			complete = complete && unnumbered && says.public()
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
	if !standing.marked || len(pass.Put)+len(pass.Deleted)+len(pass.Rewritten) > 0 {
		if _, err := p.kv.UpdateWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)), standing.marker); err != nil {
			if WrongLastSequenceAtZero(err) {
				pass.Refused = append(pass.Refused, PrivateProjectsSyncedKey)
				return pass, nil
			}
			if IsCASConflict(err) {
				pass.Compared = false
				return pass, nil
			}
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
		return pass, nil
	}
	if len(pass.Unexplained) == 0 {
		p.listed = &privateProjectsListed{began: began, named: standing.named(), projects: standing.projects, refused: pass.Refused, state: standing.state}
	}
	return pass, nil
}

func (p *PrivateProjects) write(ctx context.Context, project string, at, deletedAt uint64, says ProjectPrivacy) error {
	value := []byte(strconv.FormatInt(says.Newest, 10) + " " + says.NewestState)
	_, err := p.kv.UpdateWithin(ctx, project, value, at)
	if at != 0 || deletedAt == 0 || !IsCASConflict(err) {
		return err
	}
	_, err = p.kv.UpdateWithin(ctx, project, value, deletedAt)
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
}

func readProjectKey(entry nats.KeyValueEntry) projectKey {
	number, state, _ := strings.Cut(string(entry.Value()), " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	if err != nil || revision <= 0 || state != switchPreparing && state != switchCommitted {
		revision, state = entry.Created().UnixMicro(), ""
	}
	return projectKey{at: entry.Revision(), revision: revision, state: state, value: entry.Value()}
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
	case k.at != 0 && says.NewestState == switchCancelled:
		return deleteKey
	case says.NewestState == switchCancelled, k.revision == says.Newest && k.state == says.NewestState:
		return keepKey
	}
	return writeKey
}

type privateProjectsStanding struct {
	keys     map[string]projectKey
	deleted  map[string]uint64
	copied   []string
	foreign  []string
	projects map[string]ProjectPrivacy
	marked   bool
	marker   uint64
	state    StreamState
}

func (s privateProjectsStanding) act(project string) keyAct {
	key := s.keys[project]
	says, known := s.projects[project]
	if !known && key.at == 0 {
		return restoreKey
	}
	return key.act(says)
}

func (s privateProjectsStanding) named() map[string]int64 {
	named := make(map[string]int64, len(s.keys)+len(s.copied)+len(s.foreign))
	for _, project := range slices.Concat(s.copied, s.foreign) {
		named[project] = 0
	}
	for project, key := range s.keys {
		named[project] = key.revision
	}
	return named
}

func (s privateProjectsStanding) compared() []string {
	projects := slices.AppendSeq(slices.Concat(s.copied, s.foreign), maps.Keys(s.keys))
	projects = slices.AppendSeq(projects, maps.Keys(s.projects))
	slices.Sort(projects)
	return slices.Compact(projects)
}

func (p *PrivateProjects) listStanding(ctx context.Context, read ReadPrivacy, pass *privateProjectsPass) (privateProjectsStanding, error) {
	for {
		listed, err := p.kv.HeldEntries(ctx, ">")
		if err != nil {
			return privateProjectsStanding{}, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.copies.Listed(p.client.log(), PrivateProjectsBucket, listed)
		standing := privateProjectsStanding{
			keys: make(map[string]projectKey, len(listed.Entries)), deleted: listed.Deleted, marker: listed.Deleted[PrivateProjectsSyncedKey], state: listed.State,
		}
		changed := false
		for _, entry := range listed.Entries {
			switch {
			case entry.Key() == PrivateProjectsSyncedKey:
				standing.marker = entry.Revision()
				if slices.Contains(listed.FromCopy, PrivateProjectsSyncedKey) {
					continue
				}
				block, err := p.headerBlock(ctx, listed, entry.Revision())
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
		if standing.foreign, err = p.foreignDeletions(ctx, listed); errors.Is(err, ErrNoMessage) {
			continue
		} else if err != nil {
			return privateProjectsStanding{}, err
		}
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

func (p *PrivateProjects) foreignDeletions(ctx context.Context, listed Held) ([]string, error) {
	given := slices.DeleteFunc(slices.Sorted(maps.Keys(listed.Deleted)), func(key string) bool {
		return !projectKeyPattern.MatchString(key) || slices.Contains(listed.FromCopy, key)
	})
	own := make([]bool, len(given))
	reads, ctx := errgroup.WithContext(ShareLeaderAsks(ctx))
	reads.SetLimit(heldReadsAtOnce)
	for i, project := range given {
		reads.Go(func() error {
			block, err := p.headerBlock(ctx, listed, listed.Deleted[project])
			own[i] = err == nil && CheckPrivateProjectsDeletion(block) == nil
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	var foreign []string
	for i, project := range given {
		if !own[i] {
			foreign = append(foreign, project)
		}
	}
	return foreign, nil
}

func (p *PrivateProjects) headerBlock(ctx context.Context, listed Held, seq uint64) ([]byte, error) {
	block, err := askLeader(ctx, p.kv.owner, func(_ []byte, err error) bool { return !notTheLeaders(err) },
		func(ctx context.Context) ([]byte, error) {
			return p.client.StoredHeaderBlock(ctx, listed.State.Name, seq)
		})
	return block, noLeader(err)
}

// CheckPrivateProjectsDeletion refuses block, the header block stored with a deletion in the private-projects
// bucket, unless it holds what Dispatch's own deletion stores and nothing else: the operation, and the number of
// the message that it replaced. Any other client can delete a key without that number.
func CheckPrivateProjectsDeletion(block []byte) error {
	const operation = "KV-Operation"
	header, err := listenerwire.CheckStoredHeaderBlock(block, []string{operation, nats.ExpectedLastSubjSeqHdr})
	if err != nil {
		return err
	}
	if len(header) != 2 || header[operation][0] != "DEL" {
		return fmt.Errorf("the header block %q is not that of a conditional deletion", block)
	}
	if _, err := strconv.ParseUint(header[nats.ExpectedLastSubjSeqHdr][0], 10, 62); err != nil {
		return fmt.Errorf("the deletion names no message that it replaced: %w", err)
	}
	return nil
}
