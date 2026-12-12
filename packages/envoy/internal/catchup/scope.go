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
	// approveOnly is the token answer's approve-only flag, which every scope of a record reads
	// false (scopeOfRecord): the context id hashes no such flag, and no Envoy verifier accepts an
	// approve-only token as a session's.
	approveOnly bool
	projects    []string
}

func scopeOfRecord(record listenerwire.CatchupContextRecord) contextScope {
	return contextScope{scope: record.Scope, readOnly: record.ReadOnly, projects: record.Projects}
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
	// passRead is true once the newest pass record is read: pass is it, nil when the subject holds
	// none or its record does not decode, and record what it holds.
	passRead bool
	pass     *bus.SubjectMessage
	record   listenerwire.CatchupPassRecord
	// newestRead is true once the newest message is read: newest is when the stream stored it,
	// and newestHeld false when the stream holds no message.
	newestRead, newestHeld bool
	newest                 time.Time
	// reads is each project's last successful read, nil for a project the newest pass record
	// names none of.
	reads map[string]*passRead
}

// passRead is one project's line of a pass record that names its authority read as succeeded: when
// the stream stored that record, and the visibility the line names, unknown where it names none.
type passRead struct {
	at         time.Time
	visibility native.ProjectVisibility
}

// originVisibility is the visibility of originProject that a scope decision of the request v
// belongs to passes to the predicate (contextScope.permits): the visibility that the newest pass
// record naming the project as read names (lastRead), when that record was stored at most
// visibilityFreshness, or a test's window, before the newest message ENVOY_NOTIFICATIONS holds,
// both read at the stream's leader. In every other case it is unknown: a copy of no project, no
// pass record that names the project as read, one whose line names no visibility for it, as where
// fan-out's read of the project's record failed, and one stored longer before the newest message.
// A read that fails is the request's error.
func (s *Service) originVisibility(ctx context.Context, v *visibilities, originProject string) (native.ProjectVisibility, error) {
	if originProject == "" {
		return native.ProjectVisibilityUnknown, nil
	}
	read, err := s.lastRead(ctx, v, originProject)
	if err != nil || read == nil || read.visibility == native.ProjectVisibilityUnknown {
		return native.ProjectVisibilityUnknown, err
	}
	newest, held, err := s.newestStored(ctx, v)
	if err != nil || !held || read.at.Before(newest.Add(-s.visibilityFreshness)) {
		return native.ProjectVisibilityUnknown, err
	}
	return read.visibility, nil
}

// newestPass is the newest pass record on native.AuthorityPassSubject, read at the leader of
// ENVOY_NOTIFICATIONS once for the request v, and what it holds; nil when the subject holds none.
// A record that does not decode names no project's read, and is logged.
func (s *Service) newestPass(ctx context.Context, v *visibilities) (*bus.SubjectMessage, listenerwire.CatchupPassRecord, error) {
	if v.passRead {
		return v.pass, v.record, nil
	}
	pass, err := s.store.LastBySubject(ctx, bus.Stream, native.AuthorityPassSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return nil, listenerwire.CatchupPassRecord{}, err
	default:
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](pass.Data)
		if err != nil {
			s.logger.Warn("catch-up read a pass record that does not decode, and takes it as naming no project's read", "subject", native.AuthorityPassSubject, "seq", pass.Sequence, "error", err)
			break
		}
		v.pass, v.record = &pass, record
	}
	v.passRead = true
	return v.pass, v.record, nil
}

// lastRead is project's last successful authority read as the newest pass record names it, read
// once for the request v, and nil when it names none: the newest pass record's own line when its
// read there succeeded, or, when it failed, the earlier pass record its last_succeeded_seq names,
// read at the stream's leader by its sequence, with that record's own line's visibility. A record
// so named that the stream no longer holds names no read; one that does not decode, or whose line
// for the project is no successful read, gives its stored time with no visibility.
func (s *Service) lastRead(ctx context.Context, v *visibilities, project string) (*passRead, error) {
	if read, ok := v.reads[project]; ok {
		return read, nil
	}
	read, err := s.readLastRead(ctx, v, project)
	if err != nil {
		return nil, err
	}
	if v.reads == nil {
		v.reads = map[string]*passRead{}
	}
	v.reads[project] = read
	return read, nil
}

func (s *Service) readLastRead(ctx context.Context, v *visibilities, project string) (*passRead, error) {
	pass, record, err := s.newestPass(ctx, v)
	if err != nil || pass == nil {
		return nil, err
	}
	line, ok := passLine(record, project)
	if !ok {
		return nil, nil
	}
	if line.Outcome == listenerwire.CatchupPassSucceeded {
		return &passRead{at: pass.Time, visibility: line.Visibility}, nil
	}
	if line.LastSucceededSeq == nil {
		return nil, nil
	}
	named, err := s.store.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, *line.LastSucceededSeq)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the pass record %d: %w", *line.LastSucceededSeq, err)
	}
	if named.Sequence != *line.LastSucceededSeq {
		return nil, nil
	}
	read := &passRead{at: named.Time}
	earlier, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](named.Data)
	if err != nil {
		s.logger.Warn("catch-up read a pass record that does not decode, and takes it as naming no visibility", "subject", native.AuthorityPassSubject, "seq", named.Sequence, "error", err)
		return read, nil
	}
	if line, ok := passLine(earlier, project); ok && line.Outcome == listenerwire.CatchupPassSucceeded {
		read.visibility = line.Visibility
	}
	return read, nil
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
// once for the request v, and false when it holds none. Every subject of the stream is a
// notification topic, so the newest message under bus.NotificationTopicPrefix is the stream's
// newest; a filter, unlike >, reads the newest message the stream still holds, where the server
// reads > as the message at the stream's last sequence, which a removal can have taken.
func (s *Service) newestStored(ctx context.Context, v *visibilities) (time.Time, bool, error) {
	if !v.newestRead {
		newest, err := s.store.LastBySubject(ctx, bus.Stream, bus.NotificationTopicPrefix+">")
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
