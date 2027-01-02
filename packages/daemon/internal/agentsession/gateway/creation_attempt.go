package gateway

import (
	"context"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// attemptCaller is the one caller that may name a creation attempt: Dispatch, which starts one
// workspace-free root for each Rewrite or Define run, under the run's key, from whichever of its
// pods tries first. The attempt stored with the root names the pod whose start won, and Dispatch
// learns it only from session/new's answer.
var attemptCaller = event.Service("dispatch")

// creationAttempt reads session/new's legionacp.KeyCreationAttempt, uuid.Nil where the request
// names none. Only attemptCaller, acting for no one, may send it, as a nonzero UUID beside a
// delivery id, the root's key: a root with no key has no repeat to answer.
func creationAttempt(actor event.Actor, meta acp.Meta, key string) (uuid.UUID, error) {
	if _, sent := meta[legionacp.KeyCreationAttempt]; !sent {
		return uuid.Nil, nil
	}
	if actor != attemptCaller {
		return uuid.Nil, actorRefusal("", legionacp.ErrForbidden, fmt.Sprintf("only %s, acting for no one, may set %s", attemptCaller, legionacp.KeyCreationAttempt))
	}
	var attempt uuid.UUID
	if err := metaValue(meta, legionacp.KeyCreationAttempt, &attempt); err != nil {
		return uuid.Nil, err
	}
	switch {
	case attempt == uuid.Nil:
		return uuid.Nil, invalidParams("%s must be a nonzero UUID", legionacp.KeyCreationAttempt)
	case key == "":
		return uuid.Nil, invalidParams("%s needs %s, the key of the root it creates", legionacp.KeyCreationAttempt, legionacp.KeyDeliveryID)
	}
	return attempt, nil
}

// lookupOnly reads session/new's legionacp.KeyLookupOnly.
func lookupOnly(meta acp.Meta) (bool, error) {
	var lookup bool
	err := metaValue(meta, legionacp.KeyLookupOnly, &lookup)
	return lookup, err
}

// lookupRoot answers the lookup form of session/new: the root that actor created under the
// request's delivery id, with the creation attempt stored with it, as a repeat of that root's
// session/new answers. It creates, stores and streams nothing. With no such root it answers
// session_not_found, naming no session.
func (c *conn) lookupRoot(ctx context.Context, actor event.Actor, meta acp.Meta) (acp.NewSessionResponse, error) {
	var key string
	if err := metaValue(meta, legionacp.KeyDeliveryID, &key); err != nil {
		return acp.NewSessionResponse{}, err
	}
	if key == "" {
		return acp.NewSessionResponse{}, invalidParams("%s needs %s, the key of the root to find", legionacp.KeyLookupOnly, legionacp.KeyDeliveryID)
	}
	root, err := c.g.log.RootByKey(ctx, actor, key)
	if errors.Is(err, sessionlog.ErrNoSession) {
		return acp.NewSessionResponse{}, refusal(codeResourceNotFound, "Resource not found", legionacp.ErrorData{
			Code: legionacp.ErrSessionNotFound, Detail: fmt.Sprintf("%s has no root under %s %q", actor, legionacp.KeyDeliveryID, key),
		})
	}
	if err != nil {
		return acp.NewSessionResponse{}, logError(uuid.Nil, err)
	}
	return rootAnswer(root)
}

// createdAnswer is session/new's answer for the session sid it created or found under key. For
// attemptCaller's root it names the creation attempt stored with the root, which only the first
// session/new under the key wrote, so a repeat names the first request's attempt, not its own.
func (c *conn) createdAnswer(ctx context.Context, actor event.Actor, sid uuid.UUID, key string) (acp.NewSessionResponse, error) {
	if actor != attemptCaller || key == "" {
		return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
	}
	root, err := c.g.log.RootByKey(ctx, actor, key)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	if root.ID != sid {
		return acp.NewSessionResponse{}, internal(fmt.Errorf("the root under %q is %s, not the session created, %s", key, root.ID, sid))
	}
	return rootAnswer(root)
}

func rootAnswer(root sessionlog.Root) (acp.NewSessionResponse, error) {
	resp := acp.NewSessionResponse{SessionId: acp.SessionId(root.ID.String())}
	if root.CreationAttempt == uuid.Nil {
		return resp, nil
	}
	if err := resp.Meta.Set(legionacp.KeyCreationAttempt, root.CreationAttempt.String()); err != nil {
		return acp.NewSessionResponse{}, err
	}
	return resp, nil
}
