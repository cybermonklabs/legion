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

// visibilityFreshness is how long before the newest message ENVOY_NOTIFICATIONS holds the pass
// record that names a project's visibility may have been stored for that visibility to decide a
// scope. Both times are the stream's own stored times, so the service's clock enters neither.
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
// for the request, however many copies or projects ask: the newest pass record, the newest message
// of ENVOY_NOTIFICATIONS, and each project's last successful authority read. The zero value has read
// nothing yet.
type visibilities struct {
	// passRead is true once the newest message of the pass subject is read: pass is the pass
	// record it resolves to (newestPass), whose Seq is 0 where it resolves to none.
	passRead bool
	pass     chainLink[listenerwire.CatchupPassRecord]
	// newestRead is true once the newest message is read: newest is when the stream stored it,
	// and newestHeld false when the stream holds no message.
	newestRead, newestHeld bool
	newest                 time.Time
	// reads is each project's last successful read, nil for a project the newest pass record
	// names none of.
	reads map[string]*passRead
}

// passRead is a project's last successful authority read: when the stream stored the pass record
// that names it.
type passRead struct {
	at time.Time
}

// originVisibility is the visibility of originProject that a scope decision of the request v
// belongs to passes to the predicate (contextScope.permits): the visibility that the newest pass
// record's line names for the project, Dispatch's read of it, whatever that pass's Cipher read of
// the project gave, when the record was stored at most visibilityFreshness, or a test's window,
// before the newest message ENVOY_NOTIFICATIONS holds, both read at the stream's leader on conn. In
// every other case it is unknown: a copy of no project, no pass record, one that names no line for
// the project, a line that names no visibility, as where fan-out's read of the project's record
// failed, and one stored longer before the newest message. Only the newest pass record decides, as
// the catch-up spec's R1 rules: an older one never stands in for it. A read that fails is the
// request's error.
func (s *Service) originVisibility(ctx context.Context, conn *bus.Client, v *visibilities, originProject string) (native.ProjectVisibility, error) {
	if originProject == "" {
		return native.ProjectVisibilityUnknown, nil
	}
	pass, err := s.newestPass(ctx, conn, v)
	if err != nil || pass.Seq == 0 {
		return native.ProjectVisibilityUnknown, err
	}
	line, ok := passLine(pass.Record, originProject)
	if !ok || line.Visibility == native.ProjectVisibilityUnknown {
		return native.ProjectVisibilityUnknown, nil
	}
	newest, held, err := s.newestStored(ctx, conn, v)
	if err != nil || !held || pass.Time.Before(newest.Add(-s.visibilityFreshness)) {
		return native.ProjectVisibilityUnknown, err
	}
	return line.Visibility, nil
}

// newestPass is the newest message on native.AuthorityPassSubject, read at the leader of
// ENVOY_NOTIFICATIONS on conn once for the request v, as it resolves to a pass record
// (readChained): a validation record that is the newest message passes over to the record it
// names. Its Seq is 0 where the subject holds none, or where the newest message names none or does
// not decode, which names no project's read and is logged.
func (s *Service) newestPass(ctx context.Context, conn *bus.Client, v *visibilities) (chainLink[listenerwire.CatchupPassRecord], error) {
	if v.passRead {
		return v.pass, nil
	}
	newest, err := conn.LastBySubject(ctx, bus.Stream, native.AuthorityPassSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	default:
		pass, err := readChained[listenerwire.CatchupPassRecord](ctx, s, conn, native.AuthorityPassSubject, newest)
		if err != nil {
			return chainLink[listenerwire.CatchupPassRecord]{}, err
		}
		v.pass = pass
	}
	v.passRead = true
	return v.pass, nil
}

// lastRead is project's last successful authority read as the newest pass record names it, read
// once for the request v, and nil when it names none: the newest pass record's own line when its
// read there succeeded, or, when it failed, the earlier pass record its last_succeeded_seq names,
// read at the stream's leader by its sequence. A record so named that the stream no longer holds,
// and a validation record there, which is no pass, name no read. The stored read's repository
// authority takes a project's last read from it; a project's visibility never does
// (originVisibility).
func (s *Service) lastRead(ctx context.Context, conn *bus.Client, v *visibilities, project string) (*passRead, error) {
	if read, ok := v.reads[project]; ok {
		return read, nil
	}
	read, err := s.readLastRead(ctx, conn, v, project)
	if err != nil {
		return nil, err
	}
	if v.reads == nil {
		v.reads = map[string]*passRead{}
	}
	v.reads[project] = read
	return read, nil
}

func (s *Service) readLastRead(ctx context.Context, conn *bus.Client, v *visibilities, project string) (*passRead, error) {
	pass, err := s.newestPass(ctx, conn, v)
	if err != nil || pass.Seq == 0 {
		return nil, err
	}
	line, ok := passLine(pass.Record, project)
	if !ok {
		return nil, nil
	}
	if line.Outcome == listenerwire.CatchupPassSucceeded {
		return &passRead{at: pass.Time}, nil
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
	if link.Validation {
		return nil, nil
	}
	return &passRead{at: named.Time}, nil
}

// passLine is record's line for project, and false when the record names none.
func passLine(record listenerwire.CatchupPassRecord, project string) (listenerwire.CatchupPassProject, bool) {
	at := slices.IndexFunc(record.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == project })
	if at < 0 {
		return listenerwire.CatchupPassProject{}, false
	}
	return record.Projects[at], true
}

// newestStored is when ENVOY_NOTIFICATIONS stored the newest message it holds, read at its leader
// on conn once for the request v, and false when it holds none. Every subject of the stream is a
// notification topic, so the newest message under bus.NotificationTopicPrefix is the stream's
// newest; a filter, unlike >, reads the newest message the stream still holds, where the server
// reads > as the message at the stream's last sequence, which a removal can have taken.
func (s *Service) newestStored(ctx context.Context, conn *bus.Client, v *visibilities) (time.Time, bool, error) {
	if !v.newestRead {
		newest, err := conn.LastBySubject(ctx, bus.Stream, bus.NotificationTopicPrefix+">")
		switch {
		case errors.Is(err, bus.ErrNoMessage):
		case err != nil:
			return time.Time{}, false, fmt.Errorf("read the newest message of %s: %w", bus.Stream, err)
		default:
			v.newest, v.newestHeld = newest.Time, true
		}
		v.newestRead = true
	}
	return v.newest, v.newestHeld, nil
}
