package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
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
			writeError(w, r, apicode.BrowserSignInRequired, "sign in to Dispatch in a browser to manage push notifications")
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
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type postPushSubscriptionBody struct {
	Endpoint    string               `json:"endpoint"`
	Keys        pushSubscriptionKeys `json:"keys"`
	DeviceLabel string               `json:"device_label"`
}

type pushSubscriptionRegistration struct {
	ID string `json:"id"`
}

var pushIDEncoding = base64.RawURLEncoding.Strict()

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
	if err := pushstore.AllowedEndpoint(body.Endpoint, s.deps.PushEndpointOrigins); err != nil {
		writeError(w, r, apicode.PushEndpointRefused, err.Error())
		return
	}
	if utf8.RuneCountInString(body.DeviceLabel) > contracts.PushDeviceLabelMaxRunes {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("device_label may contain at most %d characters", contracts.PushDeviceLabelMaxRunes))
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
	err = pushstore.Put(ctx, pool, pushstore.Subscription{
		Endpoint: body.Endpoint, Login: actor.ID, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
		Origin: origin, DeviceLabel: body.DeviceLabel, SessionGeneration: generation,
	}, s.deps.pushCanonicalOrigin, s.deps.pushFormerOrigins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	digest := sha256.Sum256([]byte(body.Endpoint))
	WriteJSON(w, http.StatusOK, pushSubscriptionRegistration{ID: pushIDEncoding.EncodeToString(digest[:])})
}

func (s *server) deletePushSubscription(w http.ResponseWriter, r *http.Request) {
	actor, _, _ := s.optionalActor(r)
	id := r.PathValue("id")
	var digest [sha256.Size]byte
	if len(id) != pushIDEncoding.EncodedLen(len(digest)) {
		writeError(w, r, apicode.PushSubscriptionNotFound, "no push subscription with this id")
		return
	}
	if n, err := pushIDEncoding.Decode(digest[:], []byte(id)); err != nil || n != len(digest) {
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
	removed, err := pushstore.DeleteByID(ctx, tx, actor.ID, digest[:])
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
