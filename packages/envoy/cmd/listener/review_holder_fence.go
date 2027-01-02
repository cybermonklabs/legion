package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type fencedHolder struct {
	fence     bus.HolderFence
	holder    roles.Resolution
	fenceErr  error
	holderErr error
}

func (h fencedHolder) moved() bool {
	return h.fence.Sequence != 0 && h.holder.Holder != h.fence.Next && h.fence.Sequence == 0
}

type reviewHolderMovedRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func (d *listenerDeps) readFencedHolder(ctx context.Context, r *http.Request, role string) fencedHolder {
	fence, err := d.client.ReadHolderFence(ctx, role)
	if err != nil {
		return fencedHolder{fenceErr: err}
	}
	var holder roles.Resolution
	if d.sides.of(role).listener() {
		holder, err = resolveRoleHolderFromLeaders(ctx, d, role)
	} else {
		holder, err = d.lookUpRole(ctx, r, role)
	}
	if err != nil {
		return fencedHolder{holderErr: err}
	}
	return fencedHolder{fence: fence, holder: holder}
}

func (d *listenerDeps) reviewHolderUnderFence(ctx context.Context, r *http.Request, role string) fencedHolder {
	read := d.readFencedHolder(ctx, r, role)
	if read.fenceErr != nil || read.holderErr != nil || !read.moved() {
		return read
	}
	now := d.clk().Now().UnixMilli()
	if now <= read.fence.GiveUpAt {
		return read
	}
	_, err := d.client.WriteHolderMarker(ctx, bus.HolderMove{
		Role:     role,
		Previous: read.fence.Next,
		Next:     read.holder.Holder,
		MovedAt:  now,
		GiveUpAt: now,
	}, read.fence.Sequence)
	if err != nil && !errors.Is(err, bus.ErrHolderMoved) {
		return fencedHolder{fenceErr: err}
	}
	return d.readFencedHolder(ctx, r, role)
}

func refuseReviewHolderMoved(w http.ResponseWriter, record *requestRecord, role string) {
	record.refuseWith(w, http.StatusConflict, outcomeSessionStopped, reviewHolderMovedRefusal{
		Error:  fmt.Sprintf("the holder of role %s changed before the review was stored, so nothing was stored; look up the holder again", role),
		Reason: listenerwire.ReviewSendHolderMoved,
	})
}

func writeHolderMarkerUnwritten(ctx context.Context, w http.ResponseWriter, err error) bool {
	if !errors.Is(err, store.ErrHolderMarkerUnwritten) || errors.Is(err, store.ErrReleasedInPart) {
		return false
	}
	message := err.Error()
	if !storeAnswered(ctx, err) {
		message = busUnansweredPrefix + ": " + message
	}
	writeRoleClaimNotWritten(w, message)
	return true
}
