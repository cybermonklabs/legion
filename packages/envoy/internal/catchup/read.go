package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The read verb's two operations: the operation-scoped stored read of one subject of
// ENVOY_NOTIFICATIONS, envoy.catchup.v1.read.<kind>.<caller>, and a Legion daemon's trusted read of
// one mailbox of ENVOY_MAILBOXES, envoy.catchup.v1.read.daemon.<token>. Each reads its subject by
// leader-routed message reads (bus.Client.NextBySubject, LastBySubject, MessageAt), never through a
// consumer, and writes no session, registration, interest or position. Past what classifying its
// context writes (inForce), the stored read's one write is its read fence over the head that
// decided its scope (readFence); the daemon's trusted read writes nothing.
const (
	// waitBound is the service's own bound on a read's wait: whatever the request's wait_ms, the
	// wait ends within native.StoredReadMaxWaitMs of the read's start.
	waitBound = time.Duration(native.StoredReadMaxWaitMs) * time.Millisecond
	// readsBound bounds a read's reads of the store apart from its wait: they end within
	// readsBound of the wait's end, so a read is answered within its wait and readsBound, and the
	// read of the store made as the wait ends has readsBound to run, never a context the wait's
	// end has expired. A page is a pass of up to native.StoredReadPageMaxItems leader reads, read
	// again through its last item and, after a short second pass, once more (readAgain), after a
	// since start's leader read for each halving of the subject's sequences, each a round trip to
	// the stream's leader: 30 seconds holds them on a loaded cluster.
	readsBound = 30 * time.Second
	// readSettle is how long a waiting read waits, after a read that followed its wait's setup or
	// a notification and found nothing, to read the store once more whatever its notifications
	// say: the cluster's view lags each of those events. The flush that ends the setup
	// (bus.Client.AwaitPublication) proves only that the storage connection's own server holds the
	// subscription; the cluster's other servers learn of it over their routes after that, and a
	// message published through one of them in between is stored but never notified. And the
	// subscription's server sends a notification as it receives the publish, while a stream of
	// more than one copy stores the message only once its leader has a quorum of the copies, so the
	// read a notification wakes can come before the message is stored. Each window is about one
	// route crossing, milliseconds within a cluster; 250 milliseconds covers that on a loaded
	// server and keeps the read early in a wait of up to 30 seconds. Each such read follows one
	// event, so a wait polls nothing: with no event it reads the store again only as it ends.
	readSettle = 250 * time.Millisecond
	// passFreshness is how long before a read, on the service's clock, the covered stored time of
	// the applied copy, and of the copy or pass record of a project's last successful authority
	// read, may be, for a GitHub subject that project's set names to be visible to a caller whose
	// scope sees the project. When either landed never enters.
	passFreshness = 60 * time.Second
	// readPrefix begins every subject of the read verb, and daemonReadPrefix the daemon's.
	readPrefix       = native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "."
	daemonReadPrefix = readPrefix + listenerwire.CatchupDaemonReadKind + "."
	// ciLanePrefix and envoyLanePrefix begin the lanes a stored read refuses to every caller: the
	// CI lane, notifications.ci.>, and Envoy's own families, notifications.envoy.>.
	ciLanePrefix    = bus.NotificationTopicPrefix + "ci."
	envoyLanePrefix = bus.NotificationTopicPrefix + "envoy."
	// authorityIndexSubject is the subject that fan-out's owner of partition 0 stores the
	// authority index on.
	authorityIndexSubject = "notifications.envoy.authority.index"
)

// reads is the handler of every stored-read subscription (readSubscriptions): a request on
// daemonReadPrefix is the daemon's trusted read (daemon), and every other one a stored read
// (stored), whose kind the read refuses unless the closed list of kinds holds it. A request can
// match two of the stored-read subjects, and whichever subscription the servers hand it to answers
// it alike.
func reads(stored, daemon func(context.Context, *bus.ServiceRequest) error) func(context.Context, *bus.ServiceRequest) error {
	return func(ctx context.Context, req *bus.ServiceRequest) error {
		if strings.HasPrefix(req.Subject(), daemonReadPrefix) {
			return daemon(ctx, req)
		}
		return stored(ctx, req)
	}
}

// badRequest is the refusal of a request the service cannot take as its subject names it.
func badRequest() *listenerwire.CatchupRefusal {
	return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}
}

// serveStoredRead is the stored read, envoy.catchup.v1.read.<kind>.<caller>, of one subject of
// ENVOY_NOTIFICATIONS. The kinds are a closed list (listenerwire.AllCatchupStoredReadKinds), and a
// kind it does not hold is refused bad_request: session alone, read.session.<sid>.<ctx> through the
// session account's import, whose caller is that context. The codec has already refused a wildcard
// subject, an ambiguous start, a max above native.StoredReadPageMaxItems and a wait_ms above
// native.StoredReadMaxWaitMs, each bad_request. It refuses restricted_lane the CI lane, Envoy's own
// families and the daemon's agent-input family (restrictedLane); refuses a context whose subject
// holds no record unknown and one whose record in force is a retirement retired; refuses
// subject_not_visible a subject the context's scope does not see (subjectVisible); and answers
// every other read with a page (readPage), which holds back each GitHub copy whose own repository
// the key's set does not list for that scope (repositoryVisible), once R7's read fence over the head
// that decided the scope is acknowledged (readFence). A fence that a newer head refused sends the
// read back to read the head and decide its scope, the subject's visibility and the page again,
// and a fence with no acknowledgement answers unavailable. Its bounds hold from the moment it takes
// the request (readBounds), the reads that decide its scope and visibility and every read again
// included, and end at its request_time at the latest. A store read that fails is answered
// unavailable. A stop ends the read's wait, and the read, admitted before it, still reads, writes
// its fence and answers within its request_time, which the drain limit outlasts (finishingPinned).
// A read that reached the replica while it covers no rate slot, which only its draining
// subscription or a server that has not yet learnt of the drain hands it, is refused unavailable
// for reason rate and reads nothing.
func (s *Service) serveStoredRead(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupStoredReadRequest) (listenerwire.CatchupStoredReadAnswer, bool) {
	ctx = s.headWriteBound(storedReadCaller(ctx))
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupStoredReadAnswer, bool) {
		return listenerwire.CatchupStoredReadAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	// The caller's context, not the stop's: a stop ends the read's wait (readPage) and the read,
	// admitted before it, still finishes within the drain, bounded by readBounds.
	ctx, cancel, waitEnds := readBounds(ctx, min(time.Duration(request.WaitMs)*time.Millisecond, cmp.Or(s.hooks.readWaitBound, waitBound)), cmp.Or(s.hooks.readsBound, readsBound))
	defer cancel()
	kind, caller, _ := strings.Cut(strings.TrimPrefix(req.Subject(), readPrefix), ".")
	var sid, cid string
	switch listenerwire.CatchupStoredReadKind(kind) {
	case listenerwire.CatchupStoredReadSession:
		var ok bool
		if sid, cid, ok = sessionContext(req.Subject(), listenerwire.CatchupVerbRead); !ok {
			return refuse(badRequest())
		}
	default:
		return refuse(badRequest())
	}
	release, refusal := s.admission.admit(listenerwire.CatchupStoredReadSession, caller)
	if refusal != nil {
		return refuse(refusal)
	}
	defer release()
	if restrictedLane(request.Subject) {
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRestrictedLane})
	}
	holdConn, err := s.finishingPinned()
	if err == nil {
		err = s.refuseContextHold(ctx, holdConn, sid, cid)
	}
	if err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	for {
		conn, err := s.finishingPinned()
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		h, scope, err := s.scopeOn(ctx, conn, sid, cid)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		visible, keep, err := s.subjectVisible(ctx, s.store, scope, &visibilities{}, sid, request.Subject)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if !visible {
			return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalSubjectNotVisible})
		}
		page, _, err := s.readPage(ctx, pageRead{
			stream:   bus.Stream,
			subject:  request.Subject,
			start:    readStart{since: request.Since, streamID: request.StreamID, afterSeq: request.AfterSeq},
			waitEnds: waitEnds,
			max:      int(request.Max),
			keep:     keep,
		})
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		conn, err = s.finishingPinned()
		if err == nil {
			err = s.readFence(ctx, conn, h, readFenceStoredRead)
		}
		switch {
		case err == nil:
			if err := s.sendStoredPage(ctx, req, request, sid, scope, page); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			return listenerwire.CatchupStoredReadAnswer{}, false
		case !errors.Is(err, errHeadMoved):
			if errors.Is(err, context.DeadlineExceeded) && headWriteError(ctx) != nil {
				err = fmt.Errorf("%w: %w", errRequestTimePassed, err)
			}
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
	}
}

// finishingPinned is the pinned client that a stored read writes its fence on (readFence): pinned's
// client, also once Stop has begun, since a read admitted before the stop finishes within the drain
// and Stop leaves that client standing until each read in flight has answered or the drain limit
// has passed.
func (s *Service) finishingPinned() (*bus.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pinnedClient != nil && s.pinnedClient.Connected() {
		return s.pinnedClient, nil
	}
	return nil, refusedWith(listenerwire.CatchupRefusalUnavailable)
}

// serveDaemonRead is a Legion daemon's trusted read, envoy.catchup.v1.read.daemon.<token>, where
// <token> is the daemon's project token, of the one mailbox the request names. A role mailbox
// <project>.<role> is read whole when its project's token (listenerwire.LegionProjectToken) is
// <token>, and refused other_project otherwise. A session mailbox <sid>.<ctx> carries no project in
// its subject, so each copy is decided by its Envoy-Origin-Project header: the page holds the copies
// of the daemon's project, a copy of the daemon's agent-input family among them, and the answer
// counts every other item it read, a copy of another project or of none, as held back. A subject
// whose token is no project token is refused bad_request; a store read that fails is answered
// unavailable. Its bounds hold from the moment it takes the request (readBounds). A read that
// reached the replica while it covers no rate slot is refused unavailable for reason rate
// and reads nothing.
func (s *Service) serveDaemonRead(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDaemonReadRequest) (listenerwire.CatchupDaemonReadAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupDaemonReadAnswer, bool) {
		return listenerwire.CatchupDaemonReadAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	ctx, cancel, waitEnds := readBounds(storedReadCaller(ctx), min(time.Duration(request.WaitMs)*time.Millisecond, cmp.Or(s.hooks.readWaitBound, waitBound)), cmp.Or(s.hooks.readsBound, readsBound))
	defer cancel()
	token := strings.TrimPrefix(req.Subject(), daemonReadPrefix)
	if subject, err := native.DaemonReadSubject(token); err != nil || subject != req.Subject() {
		return refuse(badRequest())
	}
	release, refusal := s.admission.admit(storedReadDaemon, "")
	if refusal != nil {
		return refuse(refusal)
	}
	defer release()
	read := pageRead{
		stream:   native.MailboxStream,
		start:    readStart{since: request.Since, streamID: request.StreamID, afterSeq: request.AfterSeq},
		waitEnds: waitEnds,
		max:      int(request.Max),
	}
	var err error
	if request.Project != "" {
		if projectToken, err := listenerwire.LegionProjectToken(request.Project); err != nil || projectToken != token {
			return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalOtherProject})
		}
		read.subject, err = native.RoleMailboxSubject(request.Project, request.Role)
	} else {
		read.subject, err = native.SessionMailboxSubject(request.SessionID, request.ContextID)
		read.keep = func(msg bus.SubjectMessage) bool {
			projectToken, err := listenerwire.LegionProjectToken(headerValue(msg.Header, native.HeaderOriginProject))
			return err == nil && projectToken == token
		}
	}
	if err != nil {
		return refuse(badRequest())
	}
	page, heldBack, err := s.readPage(ctx, read)
	if err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	if err := s.sendDaemonPage(ctx, req, request, read, page, heldBack); err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	return listenerwire.CatchupDaemonReadAnswer{}, false
}

// errRequestTimePassed is a stored read whose read fence met its request_time deadline
// (headWriteBound): it answers unavailable, and its log names that deadline, not a failed read.
var errRequestTimePassed = errors.New("its read fence reached request_time")

// readRefusal is the refusal a read that failed with err answers: the refusal of a refusedError,
// or unavailable, logged, for a read fence that request_time ended or a read of a store that failed.
func (s *Service) readRefusal(err error, subject, requestID string) *listenerwire.CatchupRefusal {
	var unavailable *unavailableError
	if errors.As(err, &unavailable) {
		return s.unavailableAnswer(err)
	}
	if refused := (*refusedError)(nil); errors.As(err, &refused) {
		return refused.refusal
	}
	if errors.Is(err, errRequestTimePassed) {
		s.logger.Warn("catch-up answered a read unavailable: its read fence reached request_time", "subject", subject, "request_id", requestID, "request_time", s.settings.RequestTime, "error", err)
		return unavailableRefusal()
	}
	s.logger.Warn("catch-up answered a read unavailable: its read of a store failed", "subject", subject, "request_id", requestID, "error", err)
	return unavailableRefusal()
}

// restrictedLane reports whether a stored read of subject is refused to every caller kind: the CI
// lane, Envoy's own families, and the daemon's agent-input family, a malformed subject under its
// prefix included (native.ParseAgentInputSubject).
func restrictedLane(subject string) bool {
	return strings.HasPrefix(subject, ciLanePrefix) || strings.HasPrefix(subject, envoyLanePrefix) ||
		native.ParseAgentInputSubject(subject).Class != native.AgentInputOutside
}

// scopeOf is the scope of context cid of session sid, read from the authority parts of its
// registration in force (inForce, authorityScope) on the replica's pinned connection, and the head
// that registration was classified under, which a reader that acts on the scope fences
// (readFence): a context with no registration in force is refused as inForce refuses it.
func (s *Service) scopeOf(ctx context.Context, sid, cid string) (head, contextScope, error) {
	conn, err := s.pinned()
	if err != nil {
		return head{}, contextScope{}, err
	}
	return s.scopeOn(ctx, conn, sid, cid)
}

func (s *Service) scopeOn(ctx context.Context, conn *bus.Client, sid, cid string) (head, contextScope, error) {
	c, err := s.inForce(ctx, conn, sid, cid)
	if err != nil {
		return head{}, contextScope{}, err
	}
	scope, err := s.authorityScope(ctx, conn, c.head)
	return c.head, scope, err
}

// subjectVisible reports whether a context of session sid under scope may read subject, and which of
// the subject's items its read keeps, nil for every one, reading what the scope decision needs of a
// project's visibility into v (permitted) on conn. A subject that reaches another session's
// private subject (bus.ReachesPrivateStreamSubject, read with no roles) is not visible, nor is one
// that is no notification topic. A GitHub subject is visible when its key's set in force, which the
// replica's applied copy names through the authority index, lists a repository the scope
// sees (visibleRepositories), and its read keeps the copies of those repositories alone
// (repositoryVisible). Every other subject is visible when the scope permits its project
// (contracts.SubjectProject), none for a subject of no project, with that project's visibility.
func (s *Service) subjectVisible(ctx context.Context, conn *bus.Client, scope contextScope, v *visibilities, sid, subject string) (bool, func(bus.SubjectMessage) bool, error) {
	if _, _, _, session, lane := native.ParseMergeStateSubject(subject); lane && session != sid {
		return false, nil, nil
	}
	if bus.ReachesPrivateStreamSubject(sid, subject, nil) {
		return false, nil, nil
	}
	if strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		repositories, err := s.visibleRepositories(ctx, conn, scope, v, subject)
		if err != nil || len(repositories) == 0 {
			return false, nil, err
		}
		return true, func(msg bus.SubjectMessage) bool { return s.repositoryVisible(repositories, msg.Subject, msg.Data) }, nil
	}
	project, _, ok := contracts.SubjectProject(subject)
	if !ok {
		return false, nil, nil
	}
	if project == contracts.NoProject {
		project = ""
	}
	visible, err := s.permitted(ctx, conn, v, scope, project, subject)
	return visible, nil, err
}

// visibleRepositories is each repository, owner/name, that the set in force of a GitHub subject's
// key lists with a project the scope permits, with that project's visibility (permitted), and
// fresh, read at the leader of ENVOY_NOTIFICATIONS on conn. The key is the subject's
// notifications.github.<owner>.<repo> (native.RepositoryAuthoritySubject), and its set in force the
// one that the request's applied copy of the pass record names (authoritySet): the one copy, pinned
// once the request's own read of ENVOY_CONTROL's newest copy has applied it (newestPass), that the
// set, each project's visibility and each project's last read all take, so a copy applied meanwhile
// never lends one of them. R3's condition holds while that copy decides at the time of the read on
// the service's clock, within passFreshness (passView.decides), and a project is fresh when the copy
// names, for it, a successful read whose covered stored time is at most passFreshness before the
// read (lastRead): the copy itself when its read there succeeded, or the earlier pass record its
// failed read names as its last success. A key with no set, or whose set lists no repository, sees
// none, and its subjects are refused alike whether or not a message is stored on them.
func (s *Service) visibleRepositories(ctx context.Context, conn *bus.Client, scope contextScope, v *visibilities, subject string) ([]string, error) {
	key, err := githubKey(subject)
	if err != nil || key == "" {
		return nil, nil
	}
	if _, err := s.newestPass(ctx, conn, v); err != nil {
		return nil, err
	}
	notifications, err := s.newestStored(ctx, conn, v)
	if err != nil {
		return nil, err
	}
	pass, now := *v.view, s.now()
	if decides, _ := pass.decides(notifications.stream.identity, now, passFreshness); !decides {
		return nil, nil
	}
	set, _, err := s.authoritySet(ctx, conn, pass, notifications, key)
	if err != nil {
		return nil, err
	}
	oldest := now.Add(-passFreshness)
	var repositories []string
	for _, repository := range set.Repositories {
		for _, project := range repository.Projects {
			visible, err := s.permitted(ctx, conn, v, scope, project, subject)
			if err != nil {
				return nil, err
			}
			if !visible {
				continue
			}
			read, err := s.lastRead(ctx, conn, v, pass, project)
			if err != nil {
				return nil, err
			}
			if read != nil && !read.at.Before(oldest) {
				repositories = append(repositories, repository.Owner+"/"+repository.Repo)
				break
			}
		}
	}
	return repositories, nil
}

func (s *Service) authoritySet(ctx context.Context, conn *bus.Client, pass passView, notifications notificationsState, key string) (listenerwire.CatchupRepositoryAuthorityRecord, bool, error) {
	var none listenerwire.CatchupRepositoryAuthorityRecord
	if decides, _ := pass.decides(notifications.stream.identity, notifications.newest, visibilityFreshness); !decides {
		return none, false, nil
	}
	at := pass.Record.AuthorityIndexSeq
	msg, err := conn.MessageAt(ctx, bus.Stream, at)
	if err != nil {
		return none, false, fmt.Errorf("read the authority index at %d that the pass record %d names: %w", at, pass.Seq, err)
	}
	if msg.Subject != authorityIndexSubject {
		return none, false, fmt.Errorf("the pass record %d names the authority index at %d, a message on %s", pass.Seq, at, msg.Subject)
	}
	index, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](msg.Data)
	if err != nil {
		return none, false, fmt.Errorf("decode the authority index at %d that the pass record %d names: %w", at, pass.Seq, err)
	}
	i, listed := slices.BinarySearchFunc(index.Keys, strings.TrimPrefix(key, native.AuthorityRecordPrefix), func(entry listenerwire.CatchupAuthorityIndexKey, name string) int {
		return strings.Compare(entry.Key, name)
	})
	if !listed {
		return none, false, nil
	}
	seq := index.Keys[i].Seq
	msg, err = conn.MessageAt(ctx, bus.Stream, seq)
	if err != nil {
		return none, false, fmt.Errorf("read the authority record of %s at %d that the authority index at %d names: %w", key, seq, at, err)
	}
	if msg.Subject != key {
		return none, false, fmt.Errorf("the authority index at %d names %d for %s, a message on %s", at, seq, key, msg.Subject)
	}
	if seq <= notifications.stream.floor {
		return none, true, nil
	}
	set, err := readChained[listenerwire.CatchupRepositoryAuthorityRecord](ctx, s, conn, bus.Stream, notifications.stream.identity, key, msg)
	if err != nil {
		return none, false, err
	}
	switch {
	case set.Seq == 0:
		return none, false, fmt.Errorf("the authority index at %d names %d for %s, which resolves to no authority record", at, seq, key)
	case set.Seq <= notifications.stream.floor:
		return none, true, nil
	}
	return set.Record, false, nil
}

// GitHubWithheldSeries counts the GitHub copies a stored read holds back, by reason.
const GitHubWithheldSeries = "envoy_catchup_github_withheld_total"

// The reasons GitHubWithheldSeries counts a copy under, the edge's words for the same cases
// (envoy_edge_github_withheld_total).
const (
	withheldNotInProject = "not_in_project"
	withheldAmbiguousKey = "ambiguous_key"
	withheldPrototypeKey = "prototype_key"
)

// repositoryVisible reports whether a stored read keeps a GitHub copy stored on subject whose
// stored envelope is data: when repositories, each owner/name, name the repository the event itself
// names (githubevent.Repository, githubevent.Named). A subject writes a dot in a name as an
// underscore, so acme/a.b and acme/a_b publish on one subject under one key, and the event, not its
// subject, decides. A copy it does not keep is counted: not_in_project when the event names no
// repository or one repositories do not name, ambiguous_key or prototype_key when the event names
// its payload or repository under a key readers disagree on.
func (s *Service) repositoryVisible(repositories []string, subject string, data []byte) bool {
	owner, name, named, err := githubevent.Repository(subject, data)
	reason := withheldNotInProject
	switch {
	case errors.Is(err, githubevent.ErrPrototypeKey):
		reason = withheldPrototypeKey
	case err != nil:
		reason = withheldAmbiguousKey
	case named && githubevent.Named(repositories, owner, name):
		return true
	}
	s.githubWithheld.Inc([2]string{"reason", reason})
	return false
}

// readStart is a read's start, of which the request names exactly one: since, a server-stored
// time, or streamID with afterSeq.
type readStart struct {
	since    time.Time
	streamID string
	afterSeq *uint64
}

// readBounds bounds a read from the moment its endpoint takes the request: its wait ends at
// waitEnds, within wait and never past waitBound, and the ctx it answers ends reads after that,
// readsBound or a test's own (SetStoredReadReadsBound), or at a stored read's request_time
// (headWriteBound) where that comes first, so every read the request makes, those that decide its
// scope and visibility among them, ends within the read's service bound, and a stored read still
// reading at its request_time answers unavailable then (R7).
// The start rule on request_time (Values.check) leaves a stored read at least landing_wait past
// its whole wait for the read made as the wait ends and its read fence after it.
func readBounds(ctx context.Context, wait, reads time.Duration) (context.Context, context.CancelFunc, time.Time) {
	waitEnds := time.Now().Add(min(wait, waitBound))
	deadline := waitEnds.Add(reads)
	if requestTime, ok := ctx.Value(headWriteDeadlineKey{}).(time.Time); ok && requestTime.Before(deadline) {
		deadline = requestTime
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	return ctx, cancel, waitEnds
}

// storedReadCallerContext holds, in a stored read's context, the context serve took the request
// under before the stop was joined to it (serviceboot.FromStop), and storedReadCaller reads it
// back: an admitted read keeps its caller's cancellation and deadline, while a stop ends only its
// wait.
type storedReadCallerContext struct{}

func storedReadCaller(ctx context.Context) context.Context {
	if caller, ok := ctx.Value(storedReadCallerContext{}).(context.Context); ok {
		return caller
	}
	return ctx
}

// pageRead is one read of one subject of a stream into a page.
type pageRead struct {
	stream, subject string
	start           readStart
	// waitEnds is when the read's wait for a first item ends (readBounds), and max the most items
	// its page holds.
	waitEnds time.Time
	max      int
	// keep reports whether an item goes on the page, and nil keeps every item; an item it does
	// not keep is held back, and counted.
	keep func(msg bus.SubjectMessage) bool
}

// readPage reads r into a page, under ctx, which readBounds bounds, and returns it with the count
// of items it held back. A read that returns no item, holds none back and reports no gap waits,
// until r.waitEnds, for an item to be stored, and reads the store once more as its wait ends: a
// page that last read finds nothing for says its bound ended. The wait is event-driven: it waits for
// the next publication on r's one subject through the storage client (publicationWait), reads the
// store again once the server holds that wait's subscription, so a publish made while it was being
// set up is not lost, and again at each publication there it hears, each time after it has armed
// the wait for the next one, so a publish made while it reads is not lost either; each of those
// reads that finds nothing is followed by one more readSettle later, so neither a publish made
// through a server that had not yet learnt of the subscription nor a message stored after its
// notification is lost. It ends its wait as it ends. A since start that found nothing waits from the
// cursor it found, under the identity it read. A stop (Service.Stop), which ends ctx as it ends
// every request's context (serve), ends the wait as its bound would: the read answers the page of
// the read the wait follows, which holds nothing, with its bound ended, so its next_seq keeps every
// item after it for the read the library asks for next, which another replica answers. A stop while
// the read waits for one of its reads of the store ends the wait the same way.
func (s *Service) readPage(ctx context.Context, r pageRead) (native.StoredReadPage, uint64, error) {
	waitEnds := r.waitEnds
	s.mu.Lock()
	budget := s.pageBytes
	s.mu.Unlock()
	var wait publicationWait
	defer wait.end()
	// recheck is when the read next reads the store whatever its notifications say, zero while
	// none is due; followsEvent is true when the read just made followed the wait's setup or a
	// notification the read heard; quiet is true once the read has waited with no recheck due;
	// waited is the page of the read the wait follows once the read waits, which a stop answers.
	var recheck time.Time
	followsEvent, quiet := false, false
	var waited *native.StoredReadPage
	for {
		reading := time.Now()
		page, heldBack, err := s.readOnce(ctx, r, budget)
		if err != nil {
			if waited != nil && s.stopped() && ctx.Err() == nil {
				return *waited, 0, nil
			}
			return native.StoredReadPage{}, 0, err
		}
		progressed := len(page.Messages) > 0 || heldBack > 0 || page.Gap != nil
		now := time.Now()
		if s.stopped() {
			waitEnds = now
		}
		if progressed || !now.Before(waitEnds) {
			page.BoundEnded = !progressed
			return page, heldBack, nil
		}
		page.BoundEnded = true
		waited = &page
		cursor := page.NextSeq
		r.start = readStart{streamID: page.StreamID, afterSeq: &cursor}
		switch {
		case !wait.armed():
			s.hooks.readWaiting(ctx, r.subject)
			if err := wait.arm(ctx, s.store, r.subject); err != nil {
				if s.stopped() && ctx.Err() == nil {
					return page, 0, nil
				}
				return native.StoredReadPage{}, 0, err
			}
			followsEvent = true
			continue
		case followsEvent:
			recheck = now.Add(readSettle)
			s.hooks.readRecheckDue(ctx, r.subject)
		case !recheck.IsZero() && !reading.Before(recheck):
			recheck = time.Time{}
		}
		wake := waitEnds
		if recheck.IsZero() {
			if !quiet {
				quiet = true
				s.hooks.readNotifiedOnly(ctx, r.subject)
			}
		} else if recheck.Before(wake) {
			wake = recheck
		}
		followsEvent, err = s.await(ctx, wake, &wait, r.subject)
		if s.stopped() && ctx.Err() == nil {
			return page, 0, nil
		}
		if err != nil {
			return native.StoredReadPage{}, 0, err
		}
		if err := ctx.Err(); err != nil {
			return native.StoredReadPage{}, 0, err
		}
	}
}

// await waits until wake, a publication on subject that the read hears, or the end of ctx,
// whichever comes first, and reports whether a publication ended it. It arms wait again for the
// next publication as soon as it takes one, before the read decides on it, so a publication while
// the read reads the store, or after a notification the read drops, is heard too. A wait that
// ends with its connection, closed or replaced, or at a reconnect of it in place, after which
// nothing published during the outage reaches it, ends as a publication does
// (bus.Client.AwaitPublication): the read arms again, on the connection the storage client holds
// then, and reads the store again rather than waiting until wake. A wait it cannot arm again is its
// error.
func (s *Service) await(ctx context.Context, wake time.Time, wait *publicationWait, subject string) (bool, error) {
	timer := time.NewTimer(time.Until(wake))
	defer timer.Stop()
	for {
		select {
		case <-wait.published:
			if err := wait.arm(ctx, s.store, subject); err != nil {
				return false, err
			}
			if s.hooks.notificationHeard(ctx, subject) {
				return true, nil
			}
		case <-timer.C:
			return false, nil
		case <-s.stop:
			return false, nil
		case <-ctx.Done():
			return false, nil
		}
	}
}

// publicationWait is a waiting read's wait for the next publication on the one subject it reads
// (bus.Client.AwaitPublication): published closes at that publication, or as the wait ends with
// its connection or at a reconnect of it, and arm makes the wait for the one after it.
type publicationWait struct {
	published <-chan struct{}
	stop      func()
}

// armed reports whether the wait holds a subscription the server took.
func (w *publicationWait) armed() bool { return w.stop != nil }

// arm ends the wait w holds and waits again, through client, for the next publication on subject
// after arm returns, which it does once the server holds the new wait's subscription.
func (w *publicationWait) arm(ctx context.Context, client *bus.Client, subject string) error {
	w.end()
	published, stop, err := client.AwaitPublication(ctx, subject)
	if err != nil {
		return fmt.Errorf("wait for a publication on %s for a read's wait: %w", subject, err)
	}
	w.published, w.stop = published, stop
	return nil
}

// end ends the wait w holds, if any.
func (w *publicationWait) end() {
	if w.stop != nil {
		w.stop()
		w.published, w.stop = nil, nil
	}
}

// streamState is a stream's identity, from its metadata, and its first and last sequences, read
// together in one answer of the stream's leader (bus.Client.StreamStatus).
type streamState struct {
	identity    string
	first, last uint64
}

func (s *Service) streamState(ctx context.Context, name string) (streamState, error) {
	status, err := s.store.StreamStatus(ctx, name, "")
	if err != nil {
		return streamState{}, fmt.Errorf("read the stream information of %s: %w", name, err)
	}
	if !native.ValidStreamID(status.ID) {
		return streamState{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", name, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	return streamState{identity: status.ID, first: status.FirstSequence, last: status.LastSequence}, nil
}

// readOnce reads r into a page once: it reads the stream's state, takes the cursor and gap of r's
// start under it (startCursor), and makes the page's first pass (readPass), which reads r's
// subject after the cursor up to the stream's last sequence and stops before the first kept item
// the page would not take. A page of ENVOY_NOTIFICATIONS that the first pass returned items for is
// read again through the first pass's last item (readAgain), unless a test turned the double read
// off (singlePageRead), and its candidate set is the union of its passes. A page of
// ENVOY_MAILBOXES, a daemon read's, makes its one pass under the predecessor check
// (mailboxChain), which discards the start's cursor after stream_replaced and tells a retention
// gap only at the page's first item. The page takes the largest prefix of that set that its bounds
// take (takePage). A gap's first_seq is the page's first item, or the stream's last sequence and
// one when the page holds none.
func (s *Service) readOnce(ctx context.Context, r pageRead, budget int64) (native.StoredReadPage, uint64, error) {
	state, err := s.streamState(ctx, r.stream)
	if err != nil {
		return native.StoredReadPage{}, 0, err
	}
	cursor, gapKind, err := s.startCursor(ctx, r, state)
	if err != nil {
		return native.StoredReadPage{}, 0, err
	}
	var chain *mailboxChain
	if r.stream == native.MailboxStream {
		start := cursor
		if gapKind == native.GapKindStreamReplaced {
			start = 0
		}
		chain = newMailboxChain(state.identity, start, gapKind != "")
	}
	items, _, err := s.readPass(ctx, r, cursor, state.last, budget, nil, chain)
	if err != nil {
		return native.StoredReadPage{}, 0, err
	}
	told := gapKind == "" && len(items) > 0 && items[0].gap
	if told {
		gapKind = native.GapKindRetention
	}
	s.hooks.pagePass(ctx, r.subject, cursor+1, 1, false)
	if r.stream == bus.Stream && len(items) > 0 && !s.singlePageRead.Load() {
		if items, err = s.readAgain(ctx, r, cursor, items); err != nil {
			return native.StoredReadPage{}, 0, err
		}
	}
	page, heldBack, err := takePage(r, items, cursor, budget)
	if err != nil {
		return native.StoredReadPage{}, 0, err
	}
	page.StreamID = state.identity
	if told {
		s.countReadMiss(ReadMissMailbox, ReadMissTold)
	}
	if gapKind != "" {
		first := state.last + 1
		if len(page.Messages) > 0 {
			first = page.Messages[0].Seq
		}
		page.Gap = &native.CatchupGap{Kind: gapKind, FirstSeq: first}
	}
	return page, heldBack, nil
}

// passItem is an item a pass of a page returned: whether the page keeps it (pageRead.keep), an
// item it does not keep being held back, its encoded size on the page
// (native.StoredReadItemBytes), 0 until measured, and whether the predecessor check told a
// retention gap before it, which only a page's first item carries.
type passItem struct {
	item native.StoredReadItem
	kept bool
	size int64
	gap  bool
}

// readPass is one pass of a page: it reads r's subject after cursor through the sequence through,
// one leader read for each item, in sequence order, and reports whether it returned the item at
// through. A first pass, given no known items, decides each item by r.keep, measures each kept one
// and stops before the first the page would not take after those it returned
// (native.StoredReadPageTake, under budget and r.max), so its last item is the page's. A later pass
// reads through and returns only the items that known, those the page's earlier passes returned in
// sequence order, does not hold, so r.keep, which counts each GitHub copy it holds back
// (repositoryVisible), decides each item of the page once. Under chain, each record it reads, one
// past through included, has the predecessor it names checked (chainStep): the records a re-read
// heals come first, a term marker is held back, and the pass stops before a record whose retention
// gap the check told, unless it is the pass's first, so the next page tells that gap.
func (s *Service) readPass(ctx context.Context, r pageRead, cursor, through uint64, budget int64, known []passItem, chain *mailboxChain) ([]passItem, bool, error) {
	var items []passItem
	var sizes []int64
	read := cursor
pass:
	for next := cursor + 1; next <= through && !(known == nil && len(sizes) == r.max); {
		msg, err := s.store.NextBySubject(ctx, r.stream, r.subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		records := []chainRecord{{msg: msg}}
		if chain != nil {
			step, err := s.chainStep(ctx, s.store, chain, msg)
			if err != nil {
				return nil, false, err
			}
			records = step.deliveries(msg)
		}
		for _, record := range records {
			msg := record.msg
			gap := chain != nil && chain.tells(record)
			if msg.Sequence > through || gap && len(items) > 0 {
				break pass
			}
			next, read = msg.Sequence+1, msg.Sequence
			if _, found := slices.BinarySearchFunc(known, msg.Sequence, func(p passItem, seq uint64) int { return cmp.Compare(p.item.Seq, seq) }); found {
				continue
			}
			item := passItem{
				item: native.StoredReadItem{Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Envelope: msg.Data},
				kept: r.keep == nil || r.keep(msg),
				gap:  gap,
			}
			if known == nil && item.kept {
				if item.size, err = native.StoredReadItemBytes(item.item); err != nil {
					return nil, false, fmt.Errorf("measure the item %d of %s: %w", msg.Sequence, r.stream, err)
				}
				taken, err := native.StoredReadPageTake(append(slices.Clip(sizes), item.size), budget, r.max)
				if err != nil {
					return nil, false, err
				}
				if taken <= len(sizes) {
					break pass
				}
				sizes = append(sizes, item.size)
			}
			items = append(items, item)
		}
	}
	return items, read == through, nil
}

// readAgain reads a page of ENVOY_NOTIFICATIONS again from cursor through the last item of first,
// what the page's first pass returned, and answers the union of its passes in sequence order. A
// stored read serves producers' subjects there, whose writes name no predecessor, so no item shows
// that a pass passed over one before it, as a pass does where its server's cached lookup of a
// record fails. A later pass counts only when it returns that last item, a held-back one included,
// which shows that its server applied the whole range; one that does not is short, and is made
// once more. A miss that the second or third pass heals, an item the first passed over or a short
// second pass, counts page healed; a third pass that is short too counts page persisting and
// answers errReadMissPersisting.
func (s *Service) readAgain(ctx context.Context, r pageRead, cursor uint64, first []passItem) ([]passItem, error) {
	last := first[len(first)-1].item.Seq
	items := first
	for pass := 2; pass <= 3; pass++ {
		missed, reached, err := s.readPass(ctx, r, cursor, last, 0, items, nil)
		if err != nil {
			return nil, err
		}
		s.hooks.pagePass(ctx, r.subject, cursor+1, pass, !reached)
		items = unionOf(items, missed)
		if reached {
			if pass > 2 || len(items) > len(first) {
				s.countReadMiss(ReadMissPage, ReadMissHealed)
			}
			return items, nil
		}
	}
	s.countReadMiss(ReadMissPage, ReadMissPersisting)
	return nil, fmt.Errorf("the second and third reads of the page of %s in %s after %d each fell short of %d: %w", r.subject, r.stream, cursor, last, errReadMissPersisting)
}

// unionOf is a and b, each in sequence order with no item in common, merged in sequence order: a
// itself where b is empty.
func unionOf(a, b []passItem) []passItem {
	if len(b) == 0 {
		return a
	}
	union := make([]passItem, 0, len(a)+len(b))
	for len(a) > 0 && len(b) > 0 {
		if a[0].item.Seq < b[0].item.Seq {
			union, a = append(union, a[0]), a[1:]
		} else {
			union, b = append(union, b[0]), b[1:]
		}
	}
	return append(append(union, a...), b...)
}

// takePage is the page of items, a page's candidate set in sequence order after cursor, and the
// count of the items it holds back: each kept item while native.StoredReadPageTake, under budget
// and r.max, takes it, which is the set's largest prefix that fits, and each item r.keep does not
// keep before the first kept item it leaves out. Its next_seq, the last item it took or held back
// and cursor where it holds none, stops before the first kept item it leaves out, so the next page
// returns it.
func takePage(r pageRead, items []passItem, cursor uint64, budget int64) (native.StoredReadPage, uint64, error) {
	sizes := make([]int64, 0, len(items))
	for i := range items {
		if !items[i].kept {
			continue
		}
		if items[i].size == 0 {
			size, err := native.StoredReadItemBytes(items[i].item)
			if err != nil {
				return native.StoredReadPage{}, 0, fmt.Errorf("measure the item %d of %s: %w", items[i].item.Seq, r.stream, err)
			}
			items[i].size = size
		}
		sizes = append(sizes, items[i].size)
	}
	taken, err := native.StoredReadPageTake(sizes, budget, r.max)
	if err != nil {
		return native.StoredReadPage{}, 0, err
	}
	page := native.StoredReadPage{NextSeq: cursor}
	if taken > 0 {
		page.Messages = make([]native.StoredReadItem, 0, taken)
	}
	heldBack := uint64(0)
	for _, read := range items {
		switch {
		case !read.kept:
			heldBack++
		case len(page.Messages) == taken:
			return page, heldBack, nil
		default:
			page.Messages = append(page.Messages, read.item)
		}
		page.NextSeq = read.item.Seq
	}
	return page, heldBack, nil
}

// startCursor is the cursor r's start reads after under state, and the kind of the gap it reports,
// "" for none. A start whose stream_id is not the stream's identity now reads from the stream's
// first message with a stream_replaced gap, before any comparison of numbers. An after_seq below
// the sequence before the stream's first message reads from that first message with a retention
// gap, since what lay between is gone. A since start reads from the first message of r's subject
// stored at or after since (cursorSince), with a retention gap when the stream has lost messages
// and its first message is stored at or after since, since a lost one may have been too.
func (s *Service) startCursor(ctx context.Context, r pageRead, state streamState) (uint64, string, error) {
	before := max(state.first, 1) - 1
	if r.start.afterSeq != nil {
		switch {
		case r.start.streamID != state.identity:
			return before, native.GapKindStreamReplaced, nil
		case *r.start.afterSeq < before:
			return before, native.GapKindRetention, nil
		}
		return *r.start.afterSeq, "", nil
	}
	gapKind := ""
	if before > 0 {
		first, err := s.store.NextBySubject(ctx, r.stream, ">", state.first)
		switch {
		case err != nil:
			return 0, "", err
		case !r.start.since.After(first.Time):
			gapKind = native.GapKindRetention
		}
	}
	cursor, err := s.cursorSince(ctx, r, state)
	return cursor, gapKind, err
}

// cursorSince halves the subject's sequences, since the stream stores messages in stored-time
// order. Its newest item is read as readKey reads a key: "no message" on a subject the leader's
// index then lists no message under starts the read after the stream's last sequence, and one the
// index lists is read once more and answers unavailable while it still misses, so a miss alone
// proves neither the first matching item nor a safe cursor.
func (s *Service) cursorSince(ctx context.Context, r pageRead, state streamState) (uint64, error) {
	newest, read, err := s.readKey(ctx, s.store, r.stream, r.subject, ReadMissPage)
	if err != nil {
		return 0, err
	}
	if read == keyUnlisted {
		return state.last, nil
	}
	if newest.Time.Before(r.start.since) {
		return max(state.last, newest.Sequence), nil
	}
	low, high := max(state.first, 1), newest.Sequence
	for low < high {
		mid := low + (high-low)/2
		msg, err := s.store.NextBySubject(ctx, r.stream, r.subject, mid)
		if err != nil {
			return 0, err
		}
		if msg.Time.Before(r.start.since) {
			low = msg.Sequence + 1
		} else {
			high = mid
		}
	}
	return low - 1, nil
}
