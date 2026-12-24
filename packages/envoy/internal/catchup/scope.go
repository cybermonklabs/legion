package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// visibilityFreshness is how long before the newest message ENVOY_NOTIFICATIONS holds a copy's
// covered stored time may be for the copy to decide a project's visibility, or the set read through
// the authority index. Both times are the stream's own stored times, so neither the service's clock
// nor when the copy landed enters.
const visibilityFreshness = 60 * time.Second

// contextScope is a context's scope as each of its records holds it: the token answer's scope,
// read_only and projects, which the context id hashes, so every record of one context names the
// same.
type contextScope struct {
	scope    string
	readOnly bool
	// approveOnly is the token answer's approve-only flag, which every scope of a context reads
	// false: the context id hashes no such flag, and no Envoy verifier accepts an approve-only
	// token as a session's.
	approveOnly bool
	projects    []string
}

// permits reports whether the context may see a copy or a stored subject of originProject ("" for
// none) on originSubject, whose project's visibility is originVisibility (Service.originVisibility):
// the contracts' one scope predicate (native.ScopePermits), which fan-out and the libraries call
// too, so the merged view, the stored read and the oldest-owed age keep no rule of their own.
func (c contextScope) permits(originProject, originSubject string, originVisibility native.ProjectVisibility) bool {
	return native.ScopePermits(c.scope, c.readOnly, c.approveOnly, c.projects, originProject, originSubject, originVisibility)
}

// visibilities is what one request reads of its origin projects' visibility, each at most once
// for the request, however many copies or projects ask: the replica's applied copy that each of its
// decisions takes, what it reads of ENVOY_NOTIFICATIONS, and each project's last successful
// authority read. The zero value has read nothing yet.
type visibilities struct {
	// view is the applied copy that every decision of the request takes, a repository's set, a
	// project's visibility and its last read alike: the caller's, or the one the request's own read
	// of the copies left (newestPass), and pass the newest copy that read found, whose Seq is 0 where
	// it found none or the caller gave the view.
	view *passView
	pass chainLink[listenerwire.CatchupPassRecord]
	// notificationsRead is true once ENVOY_NOTIFICATIONS is read (newestStored).
	notificationsRead bool
	notifications     notificationsState
	// reads is each project's last successful read, nil for a project the applied copy names none
	// of.
	reads map[string]*passRead
}

// notificationsState is what a request reads of ENVOY_NOTIFICATIONS at its leader: when it stored
// the newest message it holds, the zero time where it holds none, and then the stream's identity
// and its floor, the restored_through of its newest recovery record.
type notificationsState struct {
	newest time.Time
	stream passStream
}

// passRead is a project's last successful authority read: the covered stored time of the copy, or
// of the pass record, that names it.
type passRead struct {
	at time.Time
}

func (s *Service) permitted(ctx context.Context, conn *bus.Client, v *visibilities, scope contextScope, project, subject string) (bool, error) {
	public := scope.permits(project, subject, native.ProjectVisibilityPublic)
	if public == scope.permits(project, subject, native.ProjectVisibilityUnknown) {
		return public, nil
	}
	visibility, verdict, cause, err := s.originVisibility(ctx, conn, v, project)
	switch {
	case err != nil:
		return false, fmt.Errorf("read the visibility of project %s: %w", project, err)
	case verdict == passStale:
		return false, &copyWaitError{cause: cause, project: project, needs: []string{project}}
	}
	return scope.permits(project, subject, visibility), nil
}

// originVisibility is the visibility of originProject that a scope decision of the request v
// belongs to passes to the predicate (contextScope.permits), with what the request's applied copy
// (newestPass) decides of the project and the cause of a verdict other than decided. The request
// reads ENVOY_NOTIFICATIONS's newest message and identity (newestStored); the copy decides
// (passView.decide) while the request's read of the copies, or a newer one, found it, both
// identities it names are current and its covered stored time is at most visibilityFreshness before
// that message, never by when it landed, and no older copy stands in for it. A read that finds no
// copy leaves the visibility unknown under cause control_empty, as does a copy of no project with
// no cause. A project the copy names no line for is decided, and not public. A read that fails is
// the request's error.
func (s *Service) originVisibility(ctx context.Context, conn *bus.Client, v *visibilities, originProject string) (native.ProjectVisibility, passVerdict, waitCause, error) {
	if originProject == "" {
		return native.ProjectVisibilityUnknown, passUnknown, "", nil
	}
	if _, err := s.newestPass(ctx, conn, v); err != nil {
		return native.ProjectVisibilityUnknown, passUnknown, "", err
	}
	notifications, err := s.newestStored(ctx, conn, v)
	if err != nil {
		return native.ProjectVisibilityUnknown, passUnknown, "", err
	}
	visibility, verdict, cause := v.view.decide(originProject, notifications.stream.identity, notifications.newest, visibilityFreshness)
	return visibility, verdict, cause, nil
}

// newestPass reads, once for the request v that has no view yet, the newest copy on ENVOY_CONTROL's
// pass subject at the stream's leader on conn, which the replica applies as its follower does
// (learnPass), and then pins the replica's applied copy as v's view, which every later decision of
// the request takes, so a copy applied meanwhile never mixes with it. A validation record that is
// the newest message passes over to the copy it names. It answers the newest copy that read found,
// whose Seq is 0 where the subject holds none, or where the newest message names none or does not
// decode, which names no project's read and is logged, and where v was given its view.
func (s *Service) newestPass(ctx context.Context, conn *bus.Client, v *visibilities) (chainLink[listenerwire.CatchupPassRecord], error) {
	if v.view != nil {
		return v.pass, nil
	}
	walk, err := s.learnPass(ctx, conn)
	if err != nil {
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	}
	view := s.applied()
	v.view, v.pass = &view, walk.newest
	return v.pass, nil
}

// lastRead is project's last successful authority read as pass, the request's applied copy, names
// it, read once for the request v, and nil when it names none: the copy's covered stored time when
// its read there succeeded, or, when it failed, the covered stored time of the earlier pass record
// of ENVOY_NOTIFICATIONS its last_succeeded_seq names, read at that stream's leader by its sequence,
// a decided field that its copy names too (readLastRead). The stored read's repository authority
// takes a project's last read from it; a project's visibility never does (originVisibility).
func (s *Service) lastRead(ctx context.Context, conn *bus.Client, v *visibilities, pass passView, project string) (*passRead, error) {
	if read, ok := v.reads[project]; ok {
		return read, nil
	}
	notifications, err := s.newestStored(ctx, conn, v)
	if err != nil {
		return nil, err
	}
	read, err := s.readLastRead(ctx, conn, notifications.stream.identity, pass, project)
	if err != nil {
		return nil, err
	}
	if v.reads == nil {
		v.reads = map[string]*passRead{}
	}
	v.reads[project] = read
	return read, nil
}

// readLastRead is project's last successful read as pass names it, reading the pass record its
// failed line names, under ENVOY_NOTIFICATIONS's identity identity, read before that record. The
// record's claim is settled (settleClaim), as every record's a reader meets: a race write decides
// nothing, so it names no read, nor does a validation record there, which is no pass, nor a record
// the stream no longer holds. A claim that cannot be settled is the request's error.
func (s *Service) readLastRead(ctx context.Context, conn *bus.Client, identity string, pass passView, project string) (*passRead, error) {
	if pass.Seq == 0 {
		return nil, nil
	}
	line, ok := passLine(pass.Record, project)
	if !ok {
		return nil, nil
	}
	if line.Outcome == listenerwire.CatchupPassSucceeded {
		return &passRead{at: pass.Record.CoveredAt}, nil
	}
	if line.LastSucceededSeq == nil {
		return nil, nil
	}
	named, err := conn.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, *line.LastSucceededSeq)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the pass record %d: %w", *line.LastSucceededSeq, err)
	}
	if named.Sequence != *line.LastSucceededSeq {
		return nil, nil
	}
	link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](named.Sequence, named.Header[listenerwire.CatchupAuthorityValidationHeader], named.Data)
	if err != nil {
		s.logger.Warn("catch-up read a last successful pass that does not decode, and takes it as no read", "subject", native.AuthorityPassSubject, "seq", named.Sequence, "error", err)
		return nil, nil
	}
	claim, err := s.settleClaim(ctx, conn, bus.Stream, identity, native.AuthorityPassSubject, named.Sequence, link.Names)
	if err != nil {
		return nil, fmt.Errorf("settle the claim of the pass record %d: %w", named.Sequence, err)
	}
	if !claim.Holds || link.Validation {
		return nil, nil
	}
	return &passRead{at: link.Record.CoveredAt}, nil
}

// passLine is record's line for project, and false when the record names none.
func passLine(record listenerwire.CatchupPassRecord, project string) (listenerwire.CatchupPassProject, bool) {
	at := slices.IndexFunc(record.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == project })
	if at < 0 {
		return listenerwire.CatchupPassProject{}, false
	}
	return record.Projects[at], true
}

// newestStored is what ENVOY_NOTIFICATIONS holds at its leader on conn, read once for the request v:
// the stored time of its newest message, then its identity and floor (readPassStream), so a restore
// between the two reads leaves the identity of the restored stream, which no copy computed before it
// names. Every subject of the stream is a notification topic, so the newest message under
// bus.NotificationTopicPrefix is the stream's newest; a filter, unlike >, reads the newest message
// the stream still holds, where the server reads > as the message at the stream's last sequence,
// which a removal can have taken.
func (s *Service) newestStored(ctx context.Context, conn *bus.Client, v *visibilities) (notificationsState, error) {
	if v.notificationsRead {
		return v.notifications, nil
	}
	var read notificationsState
	newest, err := conn.LastBySubject(ctx, bus.Stream, bus.NotificationTopicPrefix+">")
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return notificationsState{}, fmt.Errorf("read the newest message of %s: %w", bus.Stream, err)
	default:
		read.newest = newest.Time
	}
	if read.stream, err = s.readPassStream(ctx, conn, bus.Stream); err != nil {
		return notificationsState{}, err
	}
	v.notifications, v.notificationsRead = read, true
	return read, nil
}
