package platform

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchops/pushsubscriptions"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

type pushPublicKeyAnswer struct {
	PublicKey *string `json:"public_key"`
}

func (s *Server) getPush(w http.ResponseWriter, _ *http.Request) {
	var key *string
	if s.Deps.PushPublicKey != "" {
		key = &s.Deps.PushPublicKey
	}
	routing.WriteJSON(w, http.StatusOK, pushPublicKeyAnswer{PublicKey: key})
}

var pushBase64 = base64.RawURLEncoding.Strict()

func decodePushValue(value string, into []byte) bool {
	if len(value) != pushBase64.EncodedLen(len(into)) {
		return false
	}
	n, err := pushBase64.Decode(into, []byte(value))
	return err == nil && n == len(into)
}

func (s *Server) postPushSubscription(ctx context.Context, callers routing.Callers, sent http.Header, body pushsubscriptions.PostPushSubscriptionBody) (pushsubscriptions.PushSubscriptionRegistration, error) {
	none := pushsubscriptions.PushSubscriptionRegistration{}
	if s.Deps.PushPublicKey == "" {
		return none, apicode.Refuse(apicode.PushOff, "push notifications are off on this deployment")
	}
	origin := sent.Get("Origin")
	if origin == "" {
		return none, apicode.Refuse(apicode.OriginRefused, "a push subscription requires the request's Origin")
	}
	if body.Endpoint == "" {
		return none, apicode.Refuse(apicode.InvalidBody, "endpoint is required")
	}
	if len(body.Endpoint) > 2048 {
		return none, apicode.Refuse(apicode.InvalidBody, "endpoint may contain at most 2048 bytes")
	}
	if err := pushstore.AllowedEndpoint(body.Endpoint, s.Deps.PushEndpointOrigins); err != nil {
		return none, apicode.Refuse(apicode.PushEndpointRefused, "%s", err.Error())
	}
	if utf8.RuneCountInString(body.DeviceLabel) > contracts.PushDeviceLabelMaxRunes {
		return none, apicode.Refuse(apicode.InvalidBody, "device_label may contain at most %d characters", contracts.PushDeviceLabelMaxRunes)
	}
	var p256dh [65]byte
	if !decodePushValue(body.Keys.P256dh, p256dh[:]) {
		return none, apicode.Refuse(apicode.InvalidBody, "keys.p256dh must encode 65 bytes in base64url without padding")
	}
	if _, err := ecdh.P256().NewPublicKey(p256dh[:]); err != nil {
		return none, apicode.Refuse(apicode.InvalidBody, "keys.p256dh must be an uncompressed P-256 public key")
	}
	var auth [16]byte
	if !decodePushValue(body.Keys.Auth, auth[:]) {
		return none, apicode.Refuse(apicode.InvalidBody, "keys.auth must encode 16 bytes in base64url without padding")
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return none, err
	}
	caller, _, err := callers.Admitted()
	if err != nil {
		return none, err
	}
	actor := caller.(model.Actor)
	stop := core.AuthTimeOf(ctx).Span()
	generation, found, err := peoplestore.NewPgSessionStore(pool).CurrentSessionGeneration(ctx, actor.ID)
	stop()
	if err != nil {
		return none, err
	}
	if !s.currentBrowserSession(&http.Request{Header: sent}, actor.ID, generation, found) {
		return none, apicode.Refuse(apicode.NoIdentity, "unauthorized")
	}
	err = pushstore.Put(ctx, pool, pushstore.Subscription{
		Endpoint: body.Endpoint, Login: actor.ID, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
		Origin: origin, DeviceLabel: body.DeviceLabel, SessionGeneration: generation,
	}, s.Deps.PushCanonicalOrigin, s.Deps.PushFormerOrigins, pushWaitingIDs)
	if err != nil {
		return none, err
	}
	digest := sha256.Sum256([]byte(body.Endpoint))
	return pushsubscriptions.PushSubscriptionRegistration{ID: pushBase64.EncodeToString(digest[:])}, nil
}

func (s *Server) currentBrowserSession(r *http.Request, login string, generation int64, found bool) bool {
	cookie, ok := s.Deps.Identity.(interface {
		SessionMatchesGeneration(*http.Request, string, int64) bool
	})
	return !ok || found && cookie.SessionMatchesGeneration(r, login, generation)
}

func pushWaitingIDs(ctx context.Context, q store.Queryer, login string, now time.Time) ([]string, error) {
	pairs, err := WaitingPairs(ctx, q, []string{login}, now)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(pairs))
	for i := range pairs {
		ids[i] = pairs[i].AskID
	}
	return ids, nil
}

func (s *Server) deletePushSubscription(ctx context.Context, callers routing.Callers, id string) error {
	caller, _, err := callers.Admitted()
	if err != nil {
		return err
	}
	missing := apicode.Refuse(apicode.PushSubscriptionNotFound, "no push subscription with this id")
	var digest [sha256.Size]byte
	if !decodePushValue(id, digest[:]) {
		return missing
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	removed, err := pushstore.DeleteByID(ctx, tx, caller.(model.Actor).ID, digest[:])
	if err != nil {
		return err
	}
	if !removed {
		return missing
	}
	return tx.Commit(ctx)
}
