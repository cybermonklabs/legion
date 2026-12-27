package api

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

func (s *server) gateBrowserSignIn(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !human {
			writeError(w, r, apicode.BrowserSignInRequired, "sign in to Dispatch in a browser to use this route")
			return
		}
		ctx := context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: true})
		handler(w, r.WithContext(ctx))
	}
}

type pushPublicKeyAnswer struct {
	PublicKey *string `json:"public_key"`
}

func (s *server) getPush(w http.ResponseWriter, _ *http.Request) {
	var key *string
	if s.deps.PushPublicKey != "" {
		key = &s.deps.PushPublicKey
	}
	WriteJSON(w, http.StatusOK, pushPublicKeyAnswer{PublicKey: key})
}

type pushSubscriptionKeys struct {
	P256dh string `json:"p256dh" required:"true"`
	Auth   string `json:"auth" required:"true"`
}

type postPushSubscriptionBody struct {
	Endpoint    string               `json:"endpoint" required:"true"`
	Keys        pushSubscriptionKeys `json:"keys" required:"true"`
	DeviceLabel string               `json:"device_label"`
}

type pushSubscriptionRegistration struct {
	ID string `json:"id"`
}

var pushBase64 = base64.RawURLEncoding.Strict()

func decodePushValue(value string, into []byte) bool {
	if len(value) != pushBase64.EncodedLen(len(into)) {
		return false
	}
	n, err := pushBase64.Decode(into, []byte(value))
	return err == nil && n == len(into)
}

func (s *server) postPushSubscription(w http.ResponseWriter, r *http.Request) {
	if s.deps.PushPublicKey == "" {
		writeError(w, r, apicode.PushOff, "push notifications are off on this deployment")
		return
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		writeError(w, r, apicode.OriginRefused, "a push subscription requires the request's Origin")
		return
	}
	body := v2Body[postPushSubscriptionBody](r)
	if body.Endpoint == "" {
		writeError(w, r, apicode.InvalidBody, "endpoint is required")
		return
	}
	if len(body.Endpoint) > 2048 {
		writeError(w, r, apicode.InvalidBody, "endpoint may contain at most 2048 bytes")
		return
	}
	if err := pushstore.AllowedEndpoint(body.Endpoint, s.deps.PushEndpointOrigins); err != nil {
		writeError(w, r, apicode.PushEndpointRefused, err.Error())
		return
	}
	if utf8.RuneCountInString(body.DeviceLabel) > contracts.PushDeviceLabelMaxRunes {
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("device_label may contain at most %d characters", contracts.PushDeviceLabelMaxRunes))
		return
	}
	var p256dh [65]byte
	if !decodePushValue(body.Keys.P256dh, p256dh[:]) {
		writeError(w, r, apicode.InvalidBody, "keys.p256dh must encode 65 bytes in base64url without padding")
		return
	}
	if _, err := ecdh.P256().NewPublicKey(p256dh[:]); err != nil {
		writeError(w, r, apicode.InvalidBody, "keys.p256dh must be an uncompressed P-256 public key")
		return
	}
	var auth [16]byte
	if !decodePushValue(body.Keys.Auth, auth[:]) {
		writeError(w, r, apicode.InvalidBody, "keys.auth must encode 16 bytes in base64url without padding")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, _, _ := s.optionalActor(r)
	ctx := r.Context()
	generation, found, err := peoplestore.NewPgSessionStore(pool).CurrentSessionGeneration(ctx, actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if cookie, ok := s.deps.Identity.(interface {
		SessionMatchesGeneration(*http.Request, string, int64) bool
	}); ok && (!found || !cookie.SessionMatchesGeneration(r, actor.ID, generation)) {
		writeError(w, r, apicode.NoIdentity, "unauthorized")
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	err = store.AsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(tx pgx.Tx) error {
		return pushstore.Put(ctx, tx, pushstore.Subscription{
			Endpoint: body.Endpoint, Login: actor.ID, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
			Origin: origin, DeviceLabel: body.DeviceLabel, SessionGeneration: generation,
		}, s.deps.pushCanonicalOrigin, s.deps.pushFormerOrigins, pushWaitingIDs)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	digest := sha256.Sum256([]byte(body.Endpoint))
	WriteJSON(w, http.StatusOK, pushSubscriptionRegistration{ID: pushBase64.EncodeToString(digest[:])})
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

func (s *server) deletePushSubscription(w http.ResponseWriter, r *http.Request) {
	actor, _, _ := s.optionalActor(r)
	id := r.PathValue("id")
	var digest [sha256.Size]byte
	if !decodePushValue(id, digest[:]) {
		writeError(w, r, apicode.PushSubscriptionNotFound, "no push subscription with this id")
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var removed bool
	err = store.AsOwner(ctx, tx, store.OwnerManagesPushSubscriptions, func(tx pgx.Tx) error {
		var err error
		removed, err = pushstore.DeleteByID(ctx, tx, actor.ID, digest[:])
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !removed {
		writeError(w, r, apicode.PushSubscriptionNotFound, "no push subscription with this id")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
