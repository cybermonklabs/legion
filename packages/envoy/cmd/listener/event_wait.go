package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
)

const eventWaitDeadline = "no matching event before the deadline"

var (
	errEventWaitSubject = errors.New("at an edge listener a wait names one repository of the caller's projects")
	// errEventWaitUnstored refuses a wait whose start lies before what the stream it reads still holds.
	errEventWaitUnstored = errors.New("the stream no longer holds every event since the wait's start")
)

// eventWaitHandler serves the event wait. Each wait takes its place where its consumer counts: on the notification stream
// among waits, the pool it shares with the check waits, and on the CI copy stream among ciCopyWaits.
func eventWaitHandler(d *listenerDeps, waits, ciCopyWaits *checkWaitLimits, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "the query holds a pair that is no URL encoding")
			return
		}
		wait := listenerwire.EventWaitQuery(values)
		problem := wait.Problem()
		switch {
		case problem != "":
		case bus.CheckFilterSubject(wait.Subject) != nil:
			problem = "subject is no NATS filter subject"
		case wait.Since.Before(time.Now().Add(-listenerwire.EventWaitLookback)):
			problem = "since must lie within the 24h before the request"
		}
		if problem != "" {
			writeJSONError(w, http.StatusBadRequest, problem)
			return
		}
		projects, edge := heldProjects(r)
		access := waitAccess{projects: projects, edge: edge, repositories: d.repositories}
		slot := &openWait{client: d.client, limits: waits, body: "an event wait takes no request body", gone: checkWaitConsumerGone}
		if _, ok := ciCopyFilter(wait.Subject); ok {
			slot.limits, slot.gone = ciCopyWaits, ciCopyWaitConsumerGone
		}
		eventWaitRoute.serve(w, r, d, logger, wait.Timeout, wait.Deadline, slot, func(ctx context.Context) ([]byte, func(), error) {
			if err := access.checkSubject(ctx, wait.Subject); err != nil {
				return nil, nil, err
			}
			return waitForEvent(ctx, d.client, wait, slot.keep, func(subject string, data []byte) (bool, error) {
				if shown, err := access.shows(ctx, subject, data); err != nil || !shown {
					return shown, err
				}
				return true, revalidateCheckWaitCredential(r.WithContext(ctx))
			})
		}, func(err error) int {
			switch {
			case errors.Is(err, errEventWaitSubject), errors.Is(err, errCheckWaitRepository):
				return http.StatusForbidden
			case errors.Is(err, errEventWaitUnstored):
				return http.StatusGone
			}
			return 0
		}, slog.String("subject", wait.Subject))
	}
}

// waitForEvent returns the first envelope stored since the wait's start on its subject that matches it and that release
// shows the caller. A subject whose kind is ci is read from the CI copy stream, where the listener stores each CI delivery's
// copy, and the copy is returned under its subject of GitHub's lane; any other subject is read from the notification stream.
// kept hears of a consumer that the wait could not show removed (waitPull).
func waitForEvent(ctx context.Context, client *bus.Client, wait listenerwire.EventWait, kept func(string, time.Time), release func(subject string, data []byte) (bool, error)) ([]byte, func(), error) {
	config := jetstream.ConsumerConfig{
		FilterSubject:     wait.Subject,
		DeliverPolicy:     jetstream.DeliverByStartTimePolicy,
		OptStartTime:      &wait.Since,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: checkWaitInactive,
	}
	pull, frame := notificationWaitPull(client, "event-wait-", kept, config), notificationFrame(wait.Subject)
	if filter, ok := ciCopyFilter(wait.Subject); ok {
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		if client == nil {
			return nil, nil, errCheckWaitLost
		}
		if err := ciCopiesHoldSince(ctx, client, wait.Since); err != nil {
			return nil, nil, err
		}
		config.FilterSubject = filter
		pull = waitPull{prefix: "event-wait-", config: config, create: client.CreateCICopyPull, remove: client.DeleteCICopyConsumer, kept: kept}
		frame = ciCopyFrame
	}
	return pull.read(ctx, client, func(msg *nats.Msg) ([]byte, error) {
		subject, body, ok := frame(msg)
		if !ok {
			return nil, nil
		}
		envelope, err := listenerwire.DecodeEnvelope(body)
		if err != nil || envelope.Topic != subject || !wait.Matches(envelope) {
			return nil, nil
		}
		shown, err := release(subject, body)
		if err != nil {
			return nil, waitRefusal{err}
		}
		if !shown {
			return nil, nil
		}
		if len(body) > listenerwire.EventWaitMaxPayload {
			return nil, waitRefusal{errors.New("the matching envelope exceeds the response limit")}
		}
		return body, nil
	})
}

// notificationFrame reads a message of the notification stream as it is stored. It skips a kind a subscriber gets only by
// naming it unless pattern names that kind.
func notificationFrame(pattern string) func(*nats.Msg) (string, []byte, bool) {
	namesKind := contracts.NamesGithubNamedOnlyKind(pattern)
	return func(msg *nats.Msg) (string, []byte, bool) {
		if !namesKind && contracts.IsGithubNamedOnlySubject(msg.Subject) {
			return "", nil, false
		}
		return msg.Subject, bytes.TrimSpace(msg.Data), true
	}
}

// ciCopyFrame reads a message of the CI copy stream as the copy that GitHub's lane carries: the copy's own envelope, which
// the stream holds under its copy subject, under its subject of GitHub's lane. It skips anything else.
func ciCopyFrame(msg *nats.Msg) (string, []byte, bool) {
	topic, ok := ciCopyLaneSubject(msg.Subject)
	if !ok {
		return "", nil, false
	}
	copied, err := roleframe.DecodeEnvelope(msg.Data)
	if err != nil || copied.Source != "github" || copied.Topic != msg.Subject || copied.DedupeKey != contracts.GithubCICopyDedupeKey(copied.SourceEventID) {
		return "", nil, false
	}
	copied.Topic = topic
	body, err := json.Marshal(copied)
	return topic, body, err == nil
}

// ciCopyFilter is the subject of the CI copy stream for a subject of GitHub's lane whose kind is ci and that can name a
// copy (an event and a further token, or >): its owner, repository and further tokens under cievidence.CopiesSubjectPrefix.
// It reports false for any other subject. listenerwire.EventWait.Problem refuses a subject of the ci kind that names no
// copy, as Envoy's own one-token lanes of the kind (ci.repair, ci.receipt), whose envelopes no wait matches.
func ciCopyFilter(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
	parts := strings.SplitN(rest, ".", 4)
	if !ok || len(parts) != 4 || parts[2] != contracts.GithubCIKind || (parts[3] != ">" && !strings.Contains(parts[3], ".")) {
		return "", false
	}
	return cievidence.CopiesSubjectPrefix + parts[0] + "." + parts[1] + "." + parts[3], true
}

// ciCopyLaneSubject is the subject of GitHub's lane of a copy that the CI copy stream holds on subject.
func ciCopyLaneSubject(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, cievidence.CopiesSubjectPrefix)
	parts := strings.SplitN(rest, ".", 3)
	if !ok || len(parts) != 3 {
		return "", false
	}
	return contracts.GithubTopicPrefix + parts[0] + "." + parts[1] + "." + contracts.GithubCIKind + "." + parts[2], true
}

// ciCopiesHoldSince refuses a wait with errEventWaitUnstored where the CI copy stream is absent, was created after since
// (as one deleted and created again), or has removed a copy that could have been stored at or after since: its oldest copy
// is newer than since, or, where it holds none, its last one was stored at or after since. A stream that removed nothing
// holds every copy. It reads the stream's state with one STREAM.INFO that ends as soon as NATS refuses it, so a grant
// without that call answers as a lost subscription, not at the wait's deadline.
func ciCopiesHoldSince(ctx context.Context, client *bus.Client, since time.Time) error {
	state, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return fmt.Errorf("%w: this Envoy stores no CI copies (%s is absent)", errEventWaitUnstored, cievidence.CopiesStream)
	case err != nil:
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%w: read %s: %w", errCheckWaitLost, cievidence.CopiesStream, err)
	}
	held := state.FirstSeq <= state.LastSeq
	switch created := time.UnixMicro(state.Epoch); {
	case state.Epoch > 0 && since.Before(created):
		return fmt.Errorf("%w: the CI copy stream was created at %s", errEventWaitUnstored, created.UTC().Format(time.RFC3339Nano))
	case state.FirstSeq <= 1:
		return nil
	case !held && !since.After(state.LastTime):
		return fmt.Errorf("%w: every CI copy up to %s was removed", errEventWaitUnstored, state.LastTime.UTC().Format(time.RFC3339Nano))
	case held && since.Before(state.FirstTime):
		return fmt.Errorf("%w: the oldest CI copy it holds was stored at %s", errEventWaitUnstored, state.FirstTime.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// checkSubject refuses, at an edge listener, a subject that names no single repository of the caller's projects.
func (a waitAccess) checkSubject(ctx context.Context, subject string) error {
	if !a.edge {
		return nil
	}
	owner, name, single := copyrules.GithubSubjectRepository(subject)
	if !single {
		return errEventWaitSubject
	}
	return a.requireRepository(ctx, func(repositories []string) bool { return repositoryAmong(repositories, owner, name) })
}

// shows reports whether an edge listener may show the caller an event on subject with data: the repository it names is
// one of the caller's projects.
func (a waitAccess) shows(ctx context.Context, subject string, data []byte) (bool, error) {
	if !a.edge {
		return true, nil
	}
	if contracts.IsGithubCIKindSubject(subject) && a.repositories != nil {
		subject = a.repositories.renames.CanonicalTopic(subject)
	}
	owner, name, named, err := copyrules.EventRepository(subject, data)
	if err != nil || !named {
		return false, nil
	}
	err = a.requireRepository(ctx, func(repositories []string) bool { return repositoryNamed(repositories, owner, name) })
	if errors.Is(err, errCheckWaitRepository) {
		return false, nil
	}
	return err == nil, err
}
