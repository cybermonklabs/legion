package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	checkPath        = "/v1/check"
	maxMessage       = 64 << 10
	checkBudget      = 20 * time.Second
	invalidRequest   = "invalid_request"
	inactive         = "BROKER_TOKEN_NOT_ACTIVE"
	notActor         = "not_an_actor_credential"
	invalidProof     = "invalid_proof"
	replayed         = "proof_replayed"
	remoteRefused    = "remote_caller_refused"
	directionRefused = "direction_not_allowed"
	unavailable      = "verification_unavailable"
)

type checkRequest struct {
	Token  string `json:"token"`
	DPoP   string `json:"dpop"`
	Method string `json:"method"`
	URL    string `json:"url"`
}

type identity struct {
	Session           string   `json:"session"`
	Owner             string   `json:"owner"`
	ActorUID          string   `json:"actor_uid"`
	BindingGeneration int64    `json:"binding_generation"`
	Person            string   `json:"person"`
	Projects          []string `json:"projects"`
	MappingIssuer     string   `json:"mapping_issuer"`
}

type refusal struct {
	Code string `json:"code"`
}

type peer struct {
	url           string
	mappingIssuer string
	account       ciphertoken.Account
}

type remoteGate struct {
	audience    string
	callerEmail string
	origins     map[string]struct{}
	verify      func(context.Context, string) (oidc.Claims, error)
}

type service struct {
	verifier      *ciphertoken.Verifier
	mappingIssuer string
	origins       map[string]struct{}
	delegates     map[string]peer
	remote        *remoteGate
	http          *http.Client
}

func noRedirects(client *http.Client) *http.Client { return redirects.Refused(client) }

func newService(c config, replayStore rfc9449.DPoPReplayStorage, client *http.Client) (*service, error) {
	local, _ := originSet(c.LocalOrigins)
	s := &service{origins: local, mappingIssuer: c.MappingIssuer, http: noRedirects(client), delegates: make(map[string]peer, len(c.Delegates))}
	for origin, d := range c.Delegates {
		s.delegates[origin] = peer{url: d.URL, mappingIssuer: d.MappingIssuer, account: ciphertoken.NewGoogleAccount(d.Audience)}
	}
	origins := c.LocalOrigins
	if r := c.Remote; r != nil {
		remote, _ := originSet(r.Origins)
		google := oidc.NewLazyVerifier(oidc.GoogleIssuer, r.Audience)
		s.remote = &remoteGate{origins: remote, audience: r.Audience, callerEmail: r.CallerEmail, verify: google.VerifyGoogleIdentity}
		origins = append(append([]string(nil), origins...), r.Origins...)
	}
	if len(origins) != 0 {
		account := ciphertoken.NewAccountToken("cipher_account_token_file", c.CipherAccountTokenFile)
		if _, err := account.Read(); err != nil {
			return nil, errors.New("cannot read Cipher listener account token")
		}
		verifier, err := ciphertoken.New(ciphertoken.Options{BrokerURL: c.CipherURL, Account: account,
			Origins: origins, Replay: replayStore, HTTP: s.http, Address: sourceAddress})
		if err != nil {
			return nil, errors.New("cannot configure Cipher verifier")
		}
		s.verifier = verifier
	}
	return s, nil
}

func sourceAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *service) handler(remote bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/healthz":
			w.WriteHeader(http.StatusOK)
			return
		case r.URL.EscapedPath() != checkPath:
			http.NotFound(w, r)
			return
		case r.Method != http.MethodPost:
			refuse(w, invalidRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), checkBudget)
		defer cancel()
		if remote {
			if code := s.remote.authRefusal(ctx, r.Header.Values("Authorization")); code != "" {
				refuse(w, code)
				return
			}
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		var in checkRequest
		if err != nil || media != "application/json" || decodeJSON(http.MaxBytesReader(w, r.Body, maxMessage), &in) != nil {
			refuse(w, invalidRequest)
			return
		}
		target, ok := absoluteURL(in.URL)
		if !ok || target.Scheme != "https" || !asciiToken(in.Method, "!#$%&'*+-.^_`|~") || !wireToken(in.Token) {
			refuse(w, invalidRequest)
			return
		}
		origin := "https://" + target.Host
		if remote {
			if _, ok := s.remote.origins[origin]; !ok {
				refuse(w, directionRefused)
				return
			}
		} else if _, local := s.origins[origin]; !local {
			if peer, allowed := s.delegates[origin]; allowed {
				if !wireToken(in.DPoP) {
					refuse(w, invalidProof)
					return
				}
				s.delegate(ctx, w, peer, in)
			} else {
				refuse(w, directionRefused)
			}
			return
		}
		if !wireToken(in.DPoP) {
			refuse(w, invalidProof)
			return
		}
		s.checkLocal(ctx, w, r.RemoteAddr, in, target)
	})
}

func (g *remoteGate) authRefusal(ctx context.Context, auth []string) string {
	if len(auth) != 1 {
		return remoteRefused
	}
	scheme, token, ok := strings.Cut(auth[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !wireToken(token) || strings.Count(token, ".") != 2 {
		return remoteRefused
	}
	claims, err := g.verify(ctx, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, oidc.ErrCancelled) {
		return unavailable
	}
	if err != nil || oidc.CanonicalIssuer(claims.Issuer) != oidc.GoogleIssuer ||
		!claims.EmailVerified || claims.Email != g.callerEmail || len(claims.Audience) != 1 || claims.Audience[0] != g.audience {
		return remoteRefused
	}
	return ""
}

func wireToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] <= ' ' || s[i] >= 127 || s[i] == ',' {
			return false
		}
	}
	return true
}

func (s *service) checkLocal(ctx context.Context, w http.ResponseWriter, addr string, in checkRequest, target *url.URL) {
	// A synthetic request carries only the original target and credentials;
	// verifier-hop headers cannot change the expected proof target.
	r := &http.Request{Method: in.Method, URL: target, RemoteAddr: addr, Header: make(http.Header, 2)}
	r.Header.Set("Authorization", "DPoP "+in.Token)
	r.Header.Set("DPoP", in.DPoP)
	actor, err := s.verifier.VerifyActor(ctx, r)
	switch {
	case err == nil:
		if actor.Projects == nil {
			actor.Projects = []string{}
		}
		writeJSON(w, http.StatusOK, identity{
			Session: actor.Session, Owner: actor.Owner, ActorUID: actor.ActorUID,
			BindingGeneration: actor.BindingGeneration, Person: actor.Person, Projects: actor.Projects,
			MappingIssuer: s.mappingIssuer,
		})
	case errors.Is(err, ciphertoken.ErrNotActive):
		refuse(w, inactive)
	case errors.Is(err, ciphertoken.ErrNotASession), errors.Is(err, ciphertoken.ErrNotPresented):
		refuse(w, notActor)
	case errors.Is(err, ciphertoken.ErrProofReplayed):
		refuse(w, replayed)
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrKeyMismatch):
		refuse(w, invalidProof)
	default:
		refuse(w, unavailable)
	}
}

func (s *service) delegate(ctx context.Context, w http.ResponseWriter, peer peer, in checkRequest) {
	token, err := peer.account.Read()
	if err != nil || !wireToken(token) {
		refuse(w, unavailable)
		return
	}
	data, err := json.Marshal(in)
	if err != nil {
		refuse(w, unavailable)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, peer.url, bytes.NewReader(data))
	if err != nil {
		refuse(w, unavailable)
		return
	}
	// A peer may have read the proof even when HTTP/2 reports an unprocessed stream.
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		refuse(w, unavailable)
		return
	}
	defer resp.Body.Close()
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		refuse(w, unavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMessage+1))
	if err != nil || len(body) > maxMessage {
		refuse(w, unavailable)
		return
	}
	if resp.StatusCode == http.StatusOK {
		var remote struct {
			identity
			Person *string `json:"person"`
		}
		if decodeJSON(bytes.NewReader(body), &remote) != nil || remote.Session == "" || remote.Owner == "" || remote.ActorUID == "" ||
			remote.BindingGeneration <= 0 || remote.Person == nil || remote.Projects == nil ||
			slices.Contains(remote.Projects, "") || remote.MappingIssuer == "" {
			refuse(w, unavailable)
			return
		}
		remote.identity.Person = *remote.Person
		remote.MappingIssuer = peer.mappingIssuer
		writeJSON(w, http.StatusOK, remote.identity)
		return
	}
	var refused refusal
	if decodeJSON(bytes.NewReader(body), &refused) != nil || statusFor(refused.Code) != resp.StatusCode {
		refuse(w, unavailable)
		return
	}
	refuse(w, refused.Code)
}

func statusFor(code string) int {
	switch code {
	case invalidRequest:
		return http.StatusBadRequest
	case inactive, notActor, invalidProof, replayed, remoteRefused:
		return http.StatusUnauthorized
	case directionRefused:
		return http.StatusForbidden
	case unavailable:
		return http.StatusServiceUnavailable
	default:
		return 0
	}
}

func refuse(w http.ResponseWriter, code string) { writeJSON(w, statusFor(code), refusal{code}) }

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
