package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ParsePrivacyReaders validates the optional whitespace-separated subject=KEY setting. The
// registry is read-only after boot; it is never merged into access accounts or confirmers.
func ParsePrivacyReaders(setting string) (map[string]string, error) {
	entries := strings.Fields(setting)
	if len(entries) == 0 {
		return nil, nil
	}
	readers := make(map[string]string, len(entries))
	for _, entry := range entries {
		subject, key, found := strings.Cut(entry, "=")
		switch {
		case strings.Contains(entry, "*"):
			return nil, fmt.Errorf("DISPATCH_PRIVACY_READERS entry %q holds a wildcard: name one exact subject and project key", entry)
		case !found || !oauthwire.AccountSubject.MatchString(subject) || !projectKeyPattern.MatchString(key):
			return nil, fmt.Errorf("DISPATCH_PRIVACY_READERS entry %q is not <subject>=<KEY>: the subject is system:serviceaccount:<namespace>:<name> and the key is %s", entry, contracts.ProjectKeyRule)
		case strings.HasSuffix(subject, ":default"):
			return nil, fmt.Errorf("DISPATCH_PRIVACY_READERS entry %q names a namespace's default service account; name a dedicated account", entry)
		}
		if _, twice := readers[subject]; twice {
			return nil, fmt.Errorf("DISPATCH_PRIVACY_READERS lists subject %q twice", subject)
		}
		readers[subject] = key
	}
	return readers, nil
}

type privacyReaderAuthorizationKey struct{}

// A verified authorization belongs to this request, never to the shared credential singleton.
type privacyReaderAuthorization struct {
	key string
}

func privacyAuthorization(r *http.Request) (privacyReaderAuthorization, bool) {
	authorization, ok := r.Context().Value(privacyReaderAuthorizationKey{}).(privacyReaderAuthorization)
	return authorization, ok
}

// privacyReadKey recognizes exactly the three permitted paths, before ServeMux canonicalizes
// them. Path is decoded, but an encoded slash cannot turn a segment into an approved path.
func privacyReadKey(r *http.Request) (string, bool) {
	if r.Method != http.MethodGet || strings.Contains(r.URL.RawPath, "%2f") || strings.Contains(r.URL.RawPath, "%2F") {
		return "", false
	}
	for _, path := range []struct{ prefix, suffix string }{
		{"/api/v1/projects/", "/privacy"},
		{"/api/v2/projects/", "/privacy"},
		{"/api/v1/access/projects/", "/admitted-repositories"},
	} {
		if rest, ok := strings.CutPrefix(r.URL.Path, path.prefix); ok {
			if key, ok := strings.CutSuffix(rest, path.suffix); ok && key != "" && key != "." && key != ".." && !strings.Contains(key, "/") {
				return key, true
			}
		}
	}
	return "", false
}

// WithPrivacyReaders holds directly verified mapped subjects to their exact three own-key GETs.
// Install it inside the router's lifecycle/origin/host/address guards, before mux dispatch. A
// service credential is resolved once and cached for the selected handler; all other credential
// kinds retain credentialOf's existing precedence. An unset registry returns next itself.
func WithPrivacyReaders(deps Deps, next http.Handler) http.Handler {
	return (&server{deps: deps}).withPrivacyReaders(next)
}

func (s *server) withPrivacyReaders(next http.Handler) http.Handler {
	if len(s.deps.PrivacyReaders) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, authorized := privacyAuthorization(r); authorized {
			next.ServeHTTP(w, r)
			return
		}
		if presented, _ := s.credentialOf(r); presented != credentialServiceToken {
			next.ServeHTTP(w, r)
			return
		}
		r = s.withResolvedCaller(r)
		actor, _, err := s.optionalActor(r)
		if err != nil {
			// Invalid credentials never become readers. Each handler keeps its existing policy
			// for authentication errors, including the public index and schema.
			next.ServeHTTP(w, r)
			return
		}
		subject, projected := projectedServiceSubject(actor)
		own, mapped := s.deps.PrivacyReaders[subject]
		if !projected || !mapped {
			next.ServeHTTP(w, r)
			return
		}
		key, allowed := privacyReadKey(r)
		if !allowed || key != own {
			accesslog.Refused(w, r, func(w http.ResponseWriter, r *http.Request) {
				accesslog.Note(r.Context(), accesslog.KindService, subject)
				if !allowed {
					writeError(w, r, apicode.PrivacyReaderRoute, "a privacy reader may only GET its project's two privacy answers and admitted repositories")
				} else {
					writeError(w, r, apicode.ProjectNotFound, fmt.Sprintf("project %s not found", key))
				}
			})
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), privacyReaderAuthorizationKey{}, privacyReaderAuthorization{key: own}))
		next.ServeHTTP(w, r)
	})
}

// projectMetadataPool is used only after a handler's metadata-specific caller check. A mapped
// reader's key comes from the verified authorization, not a later path lookup. It never resolves
// the generic public-project viewer.
func (s *server) projectMetadataPool(r *http.Request, key string) (*store.Pool, string, error) {
	if authorization, reader := privacyAuthorization(r); reader {
		if key != authorization.key {
			return nil, "", errorf(apicode.ProjectNotFound, "project %s not found", key)
		}
		key = authorization.key
	}
	system := s.deps.System
	if system == nil || system.Pool == nil {
		return nil, "", errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return system.Pool, key, nil
}

func isProjectMetadataRoute(route *apiRoute) bool {
	return strings.Contains(route.Pattern, "/projects/{key}/privacy") || strings.HasSuffix(route.Pattern, "/admitted-repositories")
}
