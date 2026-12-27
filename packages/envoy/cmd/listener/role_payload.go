package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

type listenerRoleMailbox struct {
	client *bus.Client
}

type listenerRoleRequests struct {
	client *bus.Client
}

func (r listenerRoleRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, r.client.Connection(), subject, body)
}

func (r listenerRoleRequests) ConnectedClusterName() string {
	return r.client.Connection().ConnectedClusterName()
}

type listenerPositionRequests struct {
	listenerRoleRequests
	stream string
	at     rolelease.StreamPosition
}

func (r *listenerPositionRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	msg, err := r.listenerRoleRequests.RequestWithContext(ctx, subject, body)
	if err != nil || subject != "$JS.API.STREAM.INFO."+r.stream {
		return msg, err
	}
	var info struct {
		Config struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		return nil, err
	}
	r.at = rolelease.StreamPosition{StreamID: info.Config.Metadata[bus.StreamIDMetadataKey], Sequence: info.State.LastSeq}
	return msg, nil
}

func (m listenerRoleMailbox) subject(ctx context.Context, subject string) (bus.SubjectRead, rolelease.StreamPosition, error) {
	requests := &listenerPositionRequests{listenerRoleRequests: listenerRoleRequests{client: m.client}, stream: bus.Stream}
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: requests}, bus.Stream, subject, "role_turn")
	return read, requests.at, err
}

func (m listenerRoleMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	stored, _, err := m.lastAt(ctx, subject)
	return stored, err
}

func (m listenerRoleMailbox) lastAt(ctx context.Context, subject string) (rolelease.MailboxCopy, rolelease.StreamPosition, error) {
	read, at, err := m.subject(ctx, subject)
	if err != nil {
		return rolelease.MailboxCopy{}, at, err
	}
	if !read.Listed {
		return rolelease.MailboxCopy{}, at, rolelease.ErrNotFound
	}
	stored, err := m.client.NextStoredMessage(ctx, subject, read.Seq)
	if err != nil {
		return rolelease.MailboxCopy{}, at, err
	}
	if stored.Sequence != read.Seq || stored.Subject != subject {
		return rolelease.MailboxCopy{}, at, errors.New("role turn: leader returned another fence or binding sequence")
	}
	return rolelease.MailboxCopy{
		StreamID: at.StreamID,
		Sequence: stored.Sequence,
		StoredAt: stored.Time,
		Subject:  stored.Subject,
		Body:     stored.Data,
	}, at, nil
}

func (m listenerRoleMailbox) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	h := nats.Header(p.Headers.Map())
	if p.ExpectLastSubjectSequence != nil {
		if h == nil {
			h = make(nats.Header, 1)
		}
		h.Set(native.HeaderNatsExpectedLastSubjectSequence, strconv.FormatUint(*p.ExpectLastSubjectSequence, 10))
	}
	ack, err := m.client.PublishRetained(bus.WithPublishHeaders(ctx, h), p.Subject, p.Body, p.MsgID)
	return rolelease.Published{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, err
}

func listenerRoleTurns(client *bus.Client, writer string) *roleturn.Runner {
	return &roleturn.Runner{
		Mailbox:  listenerRoleMailbox{client: client},
		Writer:   writer,
		Duration: max(roleKeepPublishWindow, roleForwardBound(), bus.PublishBound) + time.Second,
		ReadLease: func(ctx context.Context, role string) (rolelease.LeaseRead, error) {
			kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			entry, err := kv.ReadFromLeader(ctx, rolelease.StampKey)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			if entry.Kind == bus.LeaderAbsent {
				return rolelease.LeaseRead{}, roleturn.ErrNoStamp
			}
			if entry.Kind != bus.LeaderPut {
				return rolelease.LeaseRead{}, errors.New("role executor: generation stamp is not a value")
			}
			stamp, err := rolelease.DecodeStamp(rolelease.StampKey, entry.Value)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			if stamp.State == rolelease.GenerationMoving {
				return rolelease.LeaseRead{}, errors.New("role executor: lease generation is moving")
			}
			key, err := rolelease.LeaseKey(stamp.Generation, role)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			entry, err = kv.ReadFromLeader(ctx, key)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			read := rolelease.LeaseRead{Key: key}
			switch entry.Kind {
			case bus.LeaderAbsent:
				req := &listenerPositionRequests{listenerRoleRequests: listenerRoleRequests{client: client}, stream: "KV_" + rolelease.LeaseBucket}
				listed, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: req}, "KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+key, "role_turn")
				if err != nil {
					if errors.Is(err, bus.ErrUnreadableSubject) {
						return rolelease.LeaseRead{}, fmt.Errorf("%w: %w", rolelease.ErrUnreadableSubject, err)
					}
					return rolelease.LeaseRead{}, err
				}
				if listed.Listed {
					return rolelease.LeaseRead{}, rolelease.ErrAbsenceUnconfirmed
				}
				read.Absent = true
				read.UpTo = req.at.Sequence
			case bus.LeaderMarker:
				read.Found = true
				read.Entry = rolelease.Entry{Key: key, Revision: entry.Revision, Deleted: true, UpTo: entry.Revision}
			case bus.LeaderPut:
				read.Found = true
				read.Entry = rolelease.Entry{Key: key, Revision: entry.Revision, Value: entry.Value, UpTo: entry.Revision}
			default:
				return rolelease.LeaseRead{}, fmt.Errorf("role executor: lease %s carries server headers", key)
			}
			return read, nil
		},
		ListBeforeStamp: func(ctx context.Context, role string) (rolelease.Listing, error) {
			return listRoleLeaseKeys(ctx, client.Connection(), rolelease.BeforeStampFilters(role))
		},
	}
}

func listRoleLeaseKeys(ctx context.Context, conn *nats.Conn, filters []string) (rolelease.Listing, error) {
	const prefix = "$KV." + rolelease.LeaseBucket + "."
	listing := rolelease.Listing{Filters: filters}
	for i, filter := range filters {
		body, err := json.Marshal(struct {
			Filter string `json:"subjects_filter"`
		}{Filter: prefix + filter})
		if err != nil {
			return rolelease.Listing{}, err
		}
		reply, err := bus.RequestConfirmedOnConn(ctx, conn, "$JS.API.STREAM.INFO.KV_"+rolelease.LeaseBucket, body)
		if err != nil {
			return rolelease.Listing{}, err
		}
		subjects, last, err := roleLeaseSubjects(reply.Data, conn.ConnectedClusterName())
		if err != nil {
			return rolelease.Listing{}, err
		}
		for _, subject := range subjects {
			listing.Entries = append(listing.Entries, rolelease.Entry{Key: strings.TrimPrefix(subject, prefix)})
		}
		if i == 0 {
			listing.LastSequence = last
		}
		listing.Tail = last
	}
	return listing, nil
}

func roleLeaseSubjects(body []byte, clusterName string) ([]string, uint64, error) {
	var info struct {
		Error *nats.APIError `json:"error"`
		Total int            `json:"total"`
		State *struct {
			LastSeq  uint64            `json:"last_seq"`
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, 0, err
	}
	if info.Error != nil {
		return nil, 0, info.Error
	}
	if info.State == nil {
		return nil, 0, errors.New("role turn: lease stream info holds no state")
	}
	unclustered := clusterName == ""
	if !(info.Cluster == nil && unclustered) && (info.Cluster == nil || info.Cluster.Leader == "" || slices.ContainsFunc(info.Cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == info.Cluster.Leader
	})) {
		return nil, 0, errors.New("role turn: lease stream info did not come from its leader")
	}
	if info.Total > len(info.State.Subjects) {
		return nil, 0, fmt.Errorf("role turn: lease stream info counts %d keys and lists %d", info.Total, len(info.State.Subjects))
	}
	return slices.Sorted(maps.Keys(info.State.Subjects)), info.State.LastSeq, nil
}

type rolePayloadStepKey struct{}

type rolePayloadStep struct {
	role string
	turn *roleturn.Turn
}

var errRoleTurnNotAcquired = errors.New("role turn was not acquired before payload publish")

type turnNotAcquiredError struct{ err error }

func (e turnNotAcquiredError) Error() string { return e.err.Error() }

func (e turnNotAcquiredError) Is(target error) bool {
	return target == errRoleTurnNotAcquired
}

func (e turnNotAcquiredError) Unwrap() error {
	if errors.Is(e.err, bus.ErrUnacknowledged) {
		return nil
	}
	return e.err
}

func withRolePayload(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, step func(context.Context) error) error {
	role = store.RoleClaimKeyOf(role)
	if held, _ := ctx.Value(rolePayloadStepKey{}).(*rolePayloadStep); held != nil && held.role == role {
		return step(ctx)
	}
	if cfg.roleTurns == nil {
		return step(ctx)
	}
	turn, err := cfg.roleTurns.Acquire(ctx, role)
	if err != nil {
		return turnNotAcquiredError{err: err}
	}
	bounded, cancel := context.WithTimeout(ctx, cfg.roleTurns.Duration-time.Second)
	defer cancel()
	bounded = context.WithValue(bounded, rolePayloadStepKey{}, &rolePayloadStep{role: role, turn: turn})
	stepErr := step(bus.WithPublishHeaders(bounded, nats.Header(turn.Headers(nil).Map())))
	releaseErr := turn.Release(ctx)
	if stepErr != nil {
		return stepErr
	}
	if releaseErr != nil && !bus.IsCASConflict(releaseErr) && !errors.Is(releaseErr, rolelease.ErrConditionFailed) && cfg.logger != nil {
		cfg.logger.Warn("listener failed to release role turn after payload write",
			slog.String("role", role),
			slog.Uint64("turn_sequence", turn.Sequence),
			slog.String("error", releaseErr.Error()))
	}
	return nil
}
