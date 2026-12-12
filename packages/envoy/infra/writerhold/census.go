package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
)

// Census is the writer census's complete reading of the operator's account, $G: every stream
// with its configuration, as STREAM.LIST listed it, and every consumer of each, by stream name, as
// CONSUMER.LIST listed it.
type Census struct {
	Streams   []streamset.Info
	Consumers map[string][]*nats.ConsumerInfo
}

// TakeCensus is the writer census (step 2), on nc, the operator's connection under the held
// grant: no writer inside the server targets what the hold protects. A user with STREAM.UPDATE or
// CONSUMER.CREATE can set up, before the hold, a write the server then makes on its own during it,
// so the census reads every stream of the account with its configuration (STREAM.LIST, paged),
// the stream names (STREAM.NAMES, paged), which must hold the same streams, and every consumer of
// each stream (CONSUMER.LIST.<stream>, paged), each through the streams census's own lists
// (streams.ListStreams, streams.ListConsumers). A list counts only when it is complete: a non-empty
// `missing` or `offline`, a page that adds no entry before offset+len reaches total, or a total
// that changes between pages is UNKNOWN, and so is a stream of present, the protected streams the
// step's own STREAM.INFO reads found, that STREAM.LIST does not hold, so a listing that saw nothing
// cannot read as clean. The one `missing` entry it accepts is a stream of missingAccepted, the
// streams the hold's workflow declares absent (MissingAccepted), while its own STREAM.INFO answers
// that stream absent: a stream assignment the server keeps with no stream running, which a
// restore that died leaves (STREAM.LIST counts it in its total, names it missing, and STREAM.NAMES
// lists it). Such a stream runs no consumer, so the census lists none of it. Any other `missing`
// entry is UNKNOWN.
//
// The protected subjects are $KV.>, every KV bucket's, and the subjects of every protected stream
// as its listed configuration holds them (ENVOY_NOTIFICATIONS' among them); the protected streams
// are ENVOY_NOTIFICATIONS, every KV_ and OBJ_ stream and every other store topology.Declared names
// (isProtectedStream: ENVOY_CI_REVISIONS and ENVOY_MEASURE among them). The census refuses, naming
// the stream or consumer:
// a republish or subject transform whose destination is not a literal subject (a wildcard token,
// a $<digits> token or a {{...}} function builds its output from the source subject's tokens, so
// its spelling does not show what it writes) or is a literal one that overlaps a protected
// subject; a push consumer whose deliver_subject overlaps a protected subject; a protected stream
// with sources or a mirror, but for a row's exact consumer source (streamset.AdmitsSource); a
// protected stream with allow_msg_schedules; and a protected stream with subject_delete_marker_ttl
// (refuseServerWrites).
func TakeCensus(ctx context.Context, nc *nats.Conn, present, missingAccepted []string) (*Census, error) {
	return takeCensus(ctx, nc, StepCensus, present, missingAccepted)
}

// takeCensus is the census in step: StepCensus for the hold's census, StepPostcheck for the
// postcheck's. A listing that is not whole is UNKNOWN in step, naming why; a `missing` entry
// absentAssignments refuses is its own UNKNOWN.
func takeCensus(ctx context.Context, nc *nats.Conn, step string, present, missingAccepted []string) (*Census, error) {
	accept := func(ctx context.Context, missing []string) error {
		return absentAssignments(ctx, nc, step, missing, missingAccepted)
	}
	if _, ok := streamset.Find(streamDeclarations(ctx), streamset.MailboxStream); ok || len(streamset.SourceStreams(streamDeclarations(ctx))) > 0 {
		accept = nil // Every listed configuration is required for route disjointness.
	}
	listed, _, err := streams.ListStreams(ctx, nc, accept)
	var unknown *Unknown
	switch {
	case errors.As(err, &unknown):
		return nil, err
	case err != nil:
		return nil, unknownf(step, err, "the census's listing of the account's streams")
	}
	names := make([]string, 0, len(listed))
	for _, info := range listed {
		names = append(names, info.Config.Name)
	}
	for _, name := range present {
		if !slices.Contains(names, name) {
			return nil, unknownf(step, nil, "STREAM.LIST does not hold %s, which its STREAM.INFO read found present", name)
		}
	}
	census := &Census{Streams: listed, Consumers: make(map[string][]*nats.ConsumerInfo, len(listed))}
	for _, name := range names {
		consumers, err := streams.ListConsumers(ctx, nc, name)
		if err != nil {
			return nil, unknownf(step, err, "the census's listing of %s's consumers", name)
		}
		census.Consumers[name] = consumers
	}
	if err := writersInside(ctx, step, census); err != nil {
		return nil, err
	}
	return census, nil
}

// absentAssignments accepts missing, the names one STREAM.LIST page answered `missing`, only when
// each is a stream of accepted that no reply to its STREAM.INFO, within the request's window,
// finds (absentOnEveryMember), in step: a name outside accepted is UNKNOWN as any list that is not
// whole, and so is one absentOnEveryMember does not find absent. A dead restore's leftover has no
// stream on any member, so every reply is 10059.
func absentAssignments(ctx context.Context, nc *nats.Conn, step string, missing, accepted []string) error {
	for _, name := range missing {
		if !slices.Contains(accepted, name) {
			return unknownf(step, nil, "%s answered missing %v: the list is not complete", natsserver.JSApiStreamList, missing)
		}
		if err := absentOnEveryMember(ctx, nc, step, name, fmt.Sprintf("%s answered %s missing", natsserver.JSApiStreamList, name)); err != nil {
			return err
		}
	}
	return nil
}

// absentOnEveryMember is nil when every reply to stream name's STREAM.INFO, within the request's
// window (streamInfoReplies), answers it not found (err_code 10059), with at least one reply: the
// census's absence rule for a stream a listing left out, seen, which each error names. Any other
// reading is UNKNOWN in step: a member that answers it present (a leaderless group's members each
// answer, and only the one with a local copy finds it), a reply of any other error, and no reply.
func absentOnEveryMember(ctx context.Context, nc *nats.Conn, step, name, seen string) error {
	replies, err := streamInfoReplies(ctx, nc, name)
	switch {
	case err != nil:
		return unknownf(step, err, "%s, and its STREAM.INFO did not answer", seen)
	case replies.Found > 0:
		return unknownf(step, nil, "%s, and %d of the %d replies to its STREAM.INFO answer it present: the list is not complete",
			seen, replies.Found, replies.Found+replies.NotFound)
	case replies.Other != nil:
		return unknownf(step, replies.Other, "%s, and a reply to its STREAM.INFO is neither the stream nor not found", seen)
	case replies.NotFound == 0:
		return unknownf(step, nil, "%s, and its STREAM.INFO had no reply within %s", seen, streams.RequestWait)
	}
	return nil
}

// writersInside refuses, in step, the first writer inside the server the census finds aimed at a
// protected subject or stream (TakeCensus): a republish's or a subject transform's destination, of
// any stream, that is not a literal subject or overlaps a protected subject; every other setting
// through which the server writes a protected stream with no client (classifyServerWrites:
// sources, a mirror, message schedules, subject delete markers); and a push consumer delivering
// onto a protected subject. The one republish it does not judge as a literal destination is the
// declared mailbox's exact one, whose whole destination language must first be disjoint from every
// protected subject and every subject of every listed stream, the mailbox's own included
// (streamset.MailboxDisjoint). The one source it admits is a row's exact consumer source, judged
// against the listed origin and its listed consumers (streamset.AdmitsSource), whose destination
// languages and deliver subjects must first be disjoint from $KV.> and every other stream's
// subjects (streamset.SourceDisjoint).
func writersInside(ctx context.Context, step string, census *Census) error {
	protected := protectedSubjects(ctx, census.Streams)
	declared := streamDeclarations(ctx)
	if err := streamset.MailboxDisjoint(declared, census.Streams, protected); err != nil {
		return refusef(step, "%v", err)
	}
	if err := streamset.SourceDisjoint(declared, census.Streams); err != nil {
		return refusef(step, "%v", err)
	}
	for _, info := range census.Streams {
		cfg := info.Config
		stream, _ := streamset.Find(declared, cfg.Name)
		if cfg.RePublish != nil && !streamset.AdmitsMailboxRepublish(stream, info) {
			if err := destination(step, protected, fmt.Sprintf("stream %s's republish of %q", cfg.Name, cfg.RePublish.Source), cfg.RePublish.Destination); err != nil {
				return err
			}
		}
		if cfg.SubjectTransform != nil {
			if err := destination(step, protected, fmt.Sprintf("stream %s's subject transform of %q", cfg.Name, cfg.SubjectTransform.Source), cfg.SubjectTransform.Destination); err != nil {
				return err
			}
		}
		if !isProtectedStream(ctx, cfg.Name) {
			continue
		}
		if cfg.Sealed {
			return refusef(step, "the protected stream %s is sealed", cfg.Name)
		}
		if cfg.AllowMsgTTL && !stream.Config.AllowMsgTTL {
			return refusef(step, "the protected stream %s has undeclared allow_msg_ttl", cfg.Name)
		}
		writes := slices.DeleteFunc(classifyServerWrites(info), func(write streamset.ServerWrite) bool {
			return write.Setting == streamset.SettingRePublish || write.Setting == streamset.SettingSubjectTransform
		})
		if stream.Source != nil {
			for _, origin := range census.Streams {
				if origin.Config.Name == stream.Source.Origin && streamset.AdmitsSource(stream, info, census.Consumers[origin.Config.Name], origin.Config.Replicas) {
					writes = slices.DeleteFunc(writes, func(write streamset.ServerWrite) bool { return write.Setting == streamset.SettingSources })
					break
				}
			}
		}
		if err := refuseServerWrites(step, cfg.Name, writes); err != nil {
			return err
		}
	}
	for _, info := range census.Streams {
		for _, consumer := range census.Consumers[info.Config.Name] {
			deliver := consumer.Config.DeliverSubject
			if deliver == "" {
				continue
			}
			if subject, ok := overlapping(deliver, protected); ok {
				return refusef(step, "push consumer %s of stream %s delivers to %q, which overlaps the protected subject %q", consumer.Name, info.Config.Name, deliver, subject)
			}
		}
	}
	return nil
}

// destination refuses, in step, what's destination dest when it is not a literal subject or when
// it overlaps a protected subject.
func destination(step string, protected []string, what, dest string) error {
	if !literalSubject(dest) {
		return refusef(step, "%s writes to %q, which is not a literal subject: a wildcard, a $<digits> token or a {{...}} function builds its output from the source subject's tokens", what, dest)
	}
	if subject, ok := overlapping(dest, protected); ok {
		return refusef(step, "%s writes to %q, which overlaps the protected subject %q", what, dest, subject)
	}
	return nil
}

// protectedSubjects are $KV.> and the subjects of every protected stream of streams, as its listed
// configuration holds them.
func protectedSubjects(ctx context.Context, streams []streamset.Info) []string {
	subjects := []string{kvSubjects}
	for _, info := range streams {
		if isProtectedStream(ctx, info.Config.Name) {
			subjects = append(subjects, info.Config.Subjects...)
		}
	}
	return subjects
}

// overlapping is the first of protected that subject could share a literal subject with, by
// nats-server's own SubjectsCollide.
func overlapping(subject string, protected []string) (string, bool) {
	for _, p := range protected {
		if natsserver.SubjectsCollide(subject, p) {
			return p, true
		}
	}
	return "", false
}

// literalSubject reports whether dest names one subject, whatever subject the server maps to it: a
// valid subject with no wildcard token (nats-server's IsValidPublishSubject), no $<digits> token
// (the legacy transform placeholder, subject_transform.go's indexPlaceHolders) and no {{...}}
// mapping function.
func literalSubject(dest string) bool {
	if !natsserver.IsValidPublishSubject(dest) || strings.Contains(dest, "{{") {
		return false
	}
	for token := range strings.SplitSeq(dest, ".") {
		if len(token) > 1 && token[0] == '$' {
			if _, err := strconv.Atoi(token[1:]); err == nil {
				return false
			}
		}
	}
	return true
}
