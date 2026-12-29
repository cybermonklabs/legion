package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
)

// CodegraphRegistrationConfig names the regional pairs and the identity of the release gate.
type CodegraphRegistrationConfig struct {
	ProductionBuckets map[string]string
	TestBuckets       map[string]string
	Audience          string
	Subject           string
	TokenVerifier     interface {
		Verify(context.Context, string) (oidc.Claims, error)
	}
}

func (config CodegraphRegistrationConfig) cloned() CodegraphRegistrationConfig {
	config.ProductionBuckets = maps.Clone(config.ProductionBuckets)
	config.TestBuckets = maps.Clone(config.TestBuckets)
	return config
}

type codegraphRegistrationQuery struct {
	Hash string `query:"hash" required:"true"`
	Test bool   `query:"test" required:"true"`
}

type codegraphRegistrationResponse struct {
	Buckets        map[string]string `json:"buckets"`
	Hash           string            `json:"hash"`
	Release        string            `json:"release"`
	SettingsDigest string            `json:"settings_digest"`
	State          string            `json:"state"`
	Test           bool              `json:"test"`
}

var codegraphGateCredential = &model.Credential{}

func (s *server) decideCodegraphRegistrationToken(next http.HandlerFunc) http.HandlerFunc {
	config := s.deps.CodegraphRegistration
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		raw, _ := auth.BearerToken(r)
		if config.TokenVerifier != nil && config.Audience != "" && config.Subject != "" && raw != "" {
			if issuer, err := oidc.UnverifiedIssuer(raw); err == nil && issuer == oidc.GoogleIssuer {
				timed := authTimeOf(r.Context())
				timed.start()
				claims, err := config.TokenVerifier.Verify(r.Context(), raw)
				timed.stop()
				if err == nil && claims.Issuer == oidc.GoogleIssuer && claims.Subject == config.Subject &&
					len(claims.Audience) == 1 && claims.Audience[0] == config.Audience {
					accesslog.Note(r.Context(), accesslog.KindService, claims.Subject)
					caller := resolvedCaller{actor: model.Actor{Service: &claims.Subject, Proven: true, Credential: codegraphGateCredential}}
					r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, caller))
				}
			}
		}
		next(w, r)
	}
}

func (s *server) gateCodegraphRegistration(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	admin := s.carryViewer(s.refusingGate(route, refusesWithoutCodegraphOwnerAdmin, next))
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if caller.Credential == codegraphGateCredential {
			next(w, r)
			return
		}
		admin(w, r)
	}
}

func refusesWithoutCodegraphOwnerAdmin(s *server, r *http.Request, _ model.Actor, _ bool) bool {
	viewer, read := viewerFrom(r.Context())
	owner := s.deps.CodegraphOwnerProject
	return !read || owner == "" || !s.adminReaches(r, viewer, owner)
}

func (s *server) readCodegraphRegistration(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	test, _, validTest := parseQueryBool(query, "test", false, false)
	if err != nil || len(query) != 2 || len(query["hash"]) != 1 || !codegraphDigest.MatchString(query.Get("hash")) || !validTest {
		writeError(w, r, apicode.InvalidQuery, "supply one lowercase 64-hex hash and one test value of true or false")
		return
	}
	hash := query.Get("hash")
	buckets := s.deps.CodegraphRegistration.ProductionBuckets
	if test {
		buckets = s.deps.CodegraphRegistration.TestBuckets
	}
	if len(buckets) != 2 || buckets["us-west1"] == "" || buckets["us-central1"] == "" {
		writeError(w, r, apicode.CodegraphRegistrationUnavailable, "the bucket pair for this CodeGraph scope is not configured")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	registration, err := codegraphsched.ReadEngineRegistration(r.Context(), pool, hash, test)
	if errors.Is(err, codegraphsched.ErrNotFound) {
		writeError(w, r, apicode.NotFound, "no CodeGraph engine is registered for that hash and scope")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	settings, err := json.Marshal(registration.Settings)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	digest := sha256.Sum256(settings)
	WriteJSON(w, http.StatusOK, codegraphRegistrationResponse{
		Buckets: buckets, Hash: hash, Release: registration.Release,
		SettingsDigest: hex.EncodeToString(digest[:]), State: registration.State, Test: test,
	})
}
