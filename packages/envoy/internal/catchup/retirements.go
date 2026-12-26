package catchup

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// consumeRetirements starts the pull of catchup-retirements on the storage client, which takes
// each owner retirement in order (ownerRetirementDelivery). Its bind is a read of the durable,
// made again as a store's read is while it fails (awaitStore). The consumption runs until the
// replica stops serving (dropWork) or Stop stops it.
func (s *Service) consumeRetirements(ctx context.Context) error {
	return s.awaitStore(ctx, storeRead{"durable " + topology.CatchupRetirementsDurable + " of stream " + bus.Stream, func(ctx context.Context) error {
		consumption, err := s.store.Consume(ctx, bus.Stream, topology.CatchupRetirementsDurable, s.ownerRetirementDelivery)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.retirements = consumption
		s.mu.Unlock()
		return nil
	}})
}

// ownerRetirementDelivery runs one owner retirement the durable delivered, and hands it back at
// once, unrun, while the replica serves nothing or its hub check refuses (mayWork).
func (s *Service) ownerRetirementDelivery(ctx context.Context, delivery bus.Delivery) bus.Outcome {
	if !s.mayWork(ctx) {
		return bus.Retry(0)
	}
	request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](delivery.Message.Data)
	if err != nil {
		s.undecodableRetirements.Inc()
		s.logger.Error("catch-up terminates an undecodable owner retirement", "sequence", delivery.Message.Sequence, "error", err)
		return bus.Poison("invalid owner retirement")
	}
	if err := s.ownerRetirement(ctx, request, delivery.Message.Time); err != nil {
		s.logger.Warn("catch-up retries an owner retirement", "session", request.SessionID, "context", request.ContextID, "error", err)
		return bus.Retry(time.Second)
	}
	return bus.Done()
}

// ownerRetirementDomain separates an owner retirement's change id from every other hash of the
// same values.
const ownerRetirementDomain = "envoy.catchup.owner-retirement.v1"

// ownerRetirementChange is the change id of an owner's retirement: the first 16 bytes of SHA-256
// over the domain, a zero byte, sid and ctx each after its u32 big-endian length, then term and
// revision as u64 big-endian. Every replica derives it from the decoded values, so a delivery seen
// again after a crash, in any serialization, finds the retirement it already committed.
func ownerRetirementChange(request listenerwire.CatchupOwnerRetirementRequest) string {
	h := sha256.New()
	h.Write([]byte(ownerRetirementDomain))
	h.Write([]byte{0})
	for _, field := range []string{request.SessionID, request.ContextID} {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(field))))
		h.Write([]byte(field))
	}
	h.Write(binary.BigEndian.AppendUint64(nil, request.Term))
	h.Write(binary.BigEndian.AppendUint64(nil, request.Revision))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// ownerRetirement commits an owner's retirement of the context request names, on the head revision
// it names, while that revision holds a registration: one that carries lost too, whose retirement
// keeps lost and confirms nothing, since no reader confirms a lost head's registration. The request
// is void on a head revision above the named one, a later write, or on the named one holding no
// registration. A read below it, "no message" included, is retried unless a visible bucket restore
// started after the request was stored and restored through a lower revision than it names.
// Each turn of its loop is an attempt on the pinned connection standing at the turn's start,
// while the delivery's pull and acknowledgement stay on the storage client.
func (s *Service) ownerRetirement(ctx context.Context, request listenerwire.CatchupOwnerRetirementRequest, storedAt time.Time) error {
	change := ownerRetirementChange(request)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		conn, err := s.pinned()
		if err != nil {
			return err
		}
		h, err := s.readHead(ctx, conn, request.SessionID, request.ContextID)
		if err != nil {
			return err
		}
		if h.change() == change && h.value.Retirement != nil &&
			h.value.Retirement.Term == request.Term && h.value.Retirement.Revision == request.Revision {
			landed, err := s.awaitLanding(ctx, conn, h, landingRetirement)
			if err != nil {
				return err
			}
			if landed.stale {
				continue
			}
			return nil
		}
		switch {
		case h.revision < request.Revision:
			status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
			if err != nil {
				return fmt.Errorf("read the bucket recovery records for an owner retirement: %w", err)
			}
			history, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, status.ID, status.Metadata)
			if err != nil {
				return err
			}
			for _, restore := range history.Links() {
				if !storedAt.IsZero() && restore.StartedAt.After(storedAt) && restore.RestoredThrough < request.Revision {
					return nil
				}
			}
			return fmt.Errorf("the head key of %s.%s reads revision %d, below the revision %d the request names", request.SessionID, request.ContextID, h.revision, request.Revision)
		case h.revision > request.Revision || h.value == nil || h.value.Status != listenerwire.CatchupStatusRegistered:
			return nil
		}
		landed, err := s.awaitLanding(ctx, conn, h, landingRetirement)
		if err != nil {
			return err
		}
		if landed.stale {
			continue
		}
		if h.registered() && !h.confirmed() {
			confirmed, err := s.confirm(ctx, conn, h, landed)
			if errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return err
			}
			h = confirmed
			if _, err := s.awaitLanding(ctx, conn, h, landingRetirement); err != nil {
				return err
			}
		}
		value := h.kept()
		value.StatusBefore, value.Status = value.Status, listenerwire.CatchupStatusRetired
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: landed.origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		value.Collect = nil
		value.Retirement = &listenerwire.CatchupHeadRetirement{Term: request.Term, Revision: request.Revision}
		_, subject, err := headSubjects(h.sid, h.cid)
		if err != nil {
			return err
		}
		s.hooks.recordWrites(ctx, subject)
		revision, err := s.writeHead(ctx, conn, h, value, writeSettling)
		if errors.Is(err, errHeadMoved) || errors.Is(err, bus.ErrUnacknowledged) {
			continue
		}
		if err != nil {
			return fmt.Errorf("commit owner retirement: %w", err)
		}
		h.value, h.revision = &value, revision
		landed, err = s.awaitLanding(ctx, conn, h, landingRetirement)
		if err != nil {
			return err
		}
		if landed.stale {
			continue
		}
		return nil
	}
}
