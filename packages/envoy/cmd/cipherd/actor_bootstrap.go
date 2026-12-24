package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity/actor"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type actorBootstrap struct {
	addr, origin string
	verifier     *actor.Verifier
}

func loadActorBootstrap(getenv func(string) string) (actorBootstrap, error) {
	addr, origin, issuer, keys := getenv("BROKER_BOOTSTRAP_LISTEN_ADDR"), getenv("BROKER_BOOTSTRAP_URL"), getenv("BROKER_BOOTSTRAP_ISSUER"), getenv("BROKER_BOOTSTRAP_JWKS")
	if addr == "" && origin == "" && issuer == "" && keys == "" {
		return actorBootstrap{}, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return actorBootstrap{}, errors.New("BROKER_BOOTSTRAP_LISTEN_ADDR must name a TCP listen address")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#") {
		return actorBootstrap{}, errors.New("BROKER_BOOTSTRAP_URL must name the dedicated HTTPS origin")
	}
	if strings.EqualFold(origin, strings.TrimRight(getenv("BROKER_PUBLIC_URL"), "/")) {
		return actorBootstrap{}, errors.New("BROKER_BOOTSTRAP_URL must not be the ordinary broker API origin")
	}
	v, err := actor.NewVerifier(issuer, oauthwire.ActorBootstrapAudience, []byte(keys))
	if err != nil {
		return actorBootstrap{}, err
	}
	return actorBootstrap{addr: addr, origin: origin, verifier: v}, nil
}

func (b actorBootstrap) listen() func() (net.Listener, error) {
	if b.verifier == nil {
		return nil
	}
	return listenTCP(b.addr)
}

func newBootstrapHandler(verify func(context.Context, string) (string, error), mint func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.EscapedPath() != oauthwire.ActorBootstrapPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		assertions := r.Header.Values(oauthwire.ActorBootstrapHeader)
		if len(assertions) != 1 || r.ContentLength != 0 || len(r.Header.Values("Authorization")) != 0 {
			http.Error(w, "actor assertion required", http.StatusUnauthorized)
			return
		}
		uid, err := verify(r.Context(), assertions[0])
		if err != nil {
			http.Error(w, "actor assertion refused", http.StatusUnauthorized)
			return
		}
		mint(w, r, uid)
	})
}

// Other listeners reject the dedicated assertion header before it can reach a route.
func refuseActorAssertion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(oauthwire.ActorBootstrapHeader)) != 0 {
			http.Error(w, "actor assertion is not accepted on this listener", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
