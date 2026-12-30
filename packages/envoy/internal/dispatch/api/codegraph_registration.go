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
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/oidc"
)

// CodegraphRegistrationConfig names the regional pairs and the identity of the release gate.
type CodegraphRegistrationConfig = core.CodegraphRegistrationConfig

type codegraphRegistrationQuery struct {
	Hash string `query:"hash" required:"true"`
	Test bool   `query:"test" required:"true"`
}

// codegraphRegistrationResponse is what the release gate reads. Settings holds the row's recorded
// engine settings as NAME=VALUE, sorted by name, and is an empty list, never null, for a row that
// records none. The gate reruns the engine with exactly these settings and compares hashes,
// so no reader keeps its own spelling or defaults of a setting.
type codegraphRegistrationResponse struct {
	Buckets        map[string]string `json:"buckets"`
	Hash           string            `json:"hash"`
	Release        string            `json:"release"`
	Settings       []string          `json:"settings" nullable:"false"`
	SettingsDigest string            `json:"settings_digest"`
	State          string            `json:"state"`
	Test           bool              `json:"test"`
}

func (s *server) decideCodegraphRegistrationToken(next http.HandlerFunc) http.HandlerFunc {
	config := s.Deps.CodegraphRegistration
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
				timed := core.AuthTimeOf(r.Context())
				timed.Start()
				claims, err := config.TokenVerifier.Verify(r.Context(), raw)
				timed.Stop()
				if err == nil && claims.Issuer == oidc.GoogleIssuer && claims.Subject == config.Subject &&
					len(claims.Audience) == 1 && claims.Audience[0] == config.Audience {
					accesslog.Note(r.Context(), accesslog.KindService, claims.Subject)
					caller := core.ResolvedCaller{Actor: model.Actor{Service: &claims.Subject, Proven: true, Credential: core.CodegraphGateCredential}}
					r = r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, caller))
				}
			}
		}
		next(w, r)
	}
}

func (s *server) readCodegraphRegistration(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	test, _, validTest := apiform.QueryBool(query, "test", false, false)
	if err != nil || len(query) != 2 || len(query["hash"]) != 1 || !codegraphDigest.MatchString(query.Get("hash")) || !validTest {
		core.WriteError(w, r, apicode.InvalidQuery, "supply one lowercase 64-hex hash and one test value of true or false")
		return
	}
	hash := query.Get("hash")
	buckets := s.Deps.CodegraphRegistration.ProductionBuckets
	if test {
		buckets = s.Deps.CodegraphRegistration.TestBuckets
	}
	if len(buckets) != 2 || buckets["us-west1"] == "" || buckets["us-central1"] == "" {
		core.WriteError(w, r, apicode.CodegraphRegistrationUnavailable, "the bucket pair for this CodeGraph scope is not configured")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	registration, err := codegraphsched.ReadEngineRegistration(r.Context(), pool, hash, test)
	if errors.Is(err, codegraphsched.ErrNotFound) {
		core.WriteError(w, r, apicode.NotFound, "no CodeGraph engine is registered for that hash and scope")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	settings, err := json.Marshal(registration.Settings)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	digest := sha256.Sum256(settings)
	pairs := make([]string, 0, len(registration.Settings))
	for _, name := range slices.Sorted(maps.Keys(registration.Settings)) {
		pairs = append(pairs, name+"="+registration.Settings[name])
	}
	core.WriteJSON(w, http.StatusOK, codegraphRegistrationResponse{
		Buckets: buckets, Hash: hash, Release: registration.Release, Settings: pairs,
		SettingsDigest: hex.EncodeToString(digest[:]), State: registration.State, Test: test,
	})
}
