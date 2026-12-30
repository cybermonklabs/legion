package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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

var errNoGenerationStamp = errors.New("role executor: lease bucket has no serving generation stamp")

type listenerSubjectRequests struct {
	client  *bus.Client
	lastSeq uint64
}

func (r *listenerSubjectRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	msg, err := bus.RequestConfirmedOnConn(ctx, r.client.Connection(), subject, body)
	if err != nil {
		return nil, err
	}
	if subject == "$JS.API.STREAM.INFO.KV_"+rolelease.LeaseBucket {
		var info struct {
			Error *nats.APIError `json:"error"`
			State *struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		}
		if err := json.Unmarshal(msg.Data, &info); err != nil {
			return nil, err
		}
		if info.Error == nil && info.State != nil {
			r.lastSeq = info.State.LastSeq
		}
	}
	return msg, nil
}

func (r *listenerSubjectRequests) ConnectedClusterName() string {
	return r.client.Connection().ConnectedClusterName()
}

func (m listenerRoleMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: listenerRoleRequests{client: m.client}}, bus.Stream, subject, "role_turn")
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if !read.Listed {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	stored, err := m.client.NextStoredMessage(ctx, subject, read.Seq)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if stored.Sequence != read.Seq || stored.Subject != subject {
		return rolelease.MailboxCopy{}, errors.New("role turn: leader returned another fence or binding sequence")
	}
	return rolelease.MailboxCopy{
		Sequence: stored.Sequence,
		StoredAt: stored.Time,
		Subject:  stored.Subject,
		Body:     stored.Data,
	}, nil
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
				api := bus.JetStreamAPI{Requests: listenerRoleRequests{client: client}}
				stampRead, err := bus.ReadSubject(ctx, api, "KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+rolelease.StampKey, "role_turn")
				if err != nil {
					return rolelease.LeaseRead{}, err
				}
				if stampRead.Listed {
					return rolelease.LeaseRead{}, rolelease.ErrAbsenceUnconfirmed
				}
				absent, lastSeq, err := noRetainedRoleLease(ctx, client, role)
				if err != nil {
					return rolelease.LeaseRead{}, err
				}
				if absent {
					return rolelease.LeaseRead{}, fmt.Errorf("%w: leader confirmed stamp and lease.*.%s absent through sequence %d", errNoGenerationStamp, role, lastSeq)
				}
				return rolelease.LeaseRead{}, errors.New("role executor: absent generation stamp with retained role lease keys")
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
				req := &listenerSubjectRequests{client: client}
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
				read.UpTo = req.lastSeq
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
	}
}

func noRetainedRoleLease(ctx context.Context, client *bus.Client, role string) (bool, uint64, error) {
	body, err := json.Marshal(struct {
		Filter string `json:"subjects_filter"`
	}{Filter: "$KV." + rolelease.LeaseBucket + ".lease.*." + role})
	if err != nil {
		return false, 0, err
	}
	conn := client.Connection()
	reply, err := bus.RequestConfirmedOnConn(ctx, conn, "$JS.API.STREAM.INFO.KV_"+rolelease.LeaseBucket, body)
	if err != nil {
		return false, 0, err
	}
	return roleLeaseSubjectsAbsent(reply.Data, conn.ConnectedClusterName())
}

func roleLeaseSubjectsAbsent(body []byte, clusterName string) (bool, uint64, error) {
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
		return false, 0, err
	}
	if info.Error != nil {
		return false, 0, info.Error
	}
	if info.State == nil {
		return false, 0, errors.New("role turn: lease stream info holds no state")
	}
	unclustered := clusterName == ""
	if !(info.Cluster == nil && unclustered) && (info.Cluster == nil || info.Cluster.Leader == "" || slices.ContainsFunc(info.Cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == info.Cluster.Leader
	})) {
		return false, 0, errors.New("role turn: lease stream info did not come from its leader")
	}
	return info.Total == 0 && len(info.State.Subjects) == 0, info.State.LastSeq, nil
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

var errRoleWritesRetired = errors.New("after the role cutover only the role service's executor writes a role message")

func (cfg listenerDeliveryHandlerConfig) roleWritesRetired() bool {
	return cfg.roleControlCutover && cfg.roleTurns == nil && cfg.edge == nil
}

func withRolePayload(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, step func(context.Context) error) error {
	role = store.RoleClaimKeyOf(role)
	if held, _ := ctx.Value(rolePayloadStepKey{}).(*rolePayloadStep); held != nil && held.role == role {
		return step(ctx)
	}
	if cfg.roleWritesRetired() {
		return turnNotAcquiredError{err: errRoleWritesRetired}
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
