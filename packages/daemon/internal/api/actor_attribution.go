package api

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"google.golang.org/api/idtoken"
)

const actorAttributionPattern = "POST /v1/actor-attribution"
const actorAttributionFreshness = 5 * time.Second

// ActorAttributionRecord describes the live actor's owner. The zero value means
// there is no unique live record. All roles inside an issue actor share its priority.
type ActorAttributionRecord struct {
	Issue      string
	High       bool
	Controller bool
}

type ActorAttributionOptions struct {
	Project          string
	Audience         string
	GatewayPrincipal string
	RelayPrincipal   string
	Lookup           func(context.Context, string) (ActorAttributionRecord, error)
}

func NewActorAttribution(opts ActorAttributionOptions) http.Handler {
	return newActorAttribution(opts, idtoken.Validate, time.Now)
}

func newActorAttribution(opts ActorAttributionOptions, verify func(context.Context, string, string) (*idtoken.Payload, error), now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil {
			http.NotFound(w, r)
			return
		}
		if opts.Project == "" || opts.Audience == "" || opts.GatewayPrincipal == "" || opts.RelayPrincipal == "" || opts.Lookup == nil {
			http.Error(w, "attribution unavailable", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), actorAttributionFreshness)
		defer cancel()
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 {
			refuseAttributionToken(w)
			return
		}
		scheme, token, ok := strings.Cut(authorization[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t,") {
			refuseAttributionToken(w)
			return
		}
		identity, err := verify(ctx, token, opts.Audience)
		if ctx.Err() != nil {
			http.Error(w, "attribution unavailable", http.StatusServiceUnavailable)
			return
		}
		if err != nil || identity == nil || (identity.Issuer != "https://accounts.google.com" && identity.Issuer != "accounts.google.com") {
			refuseAttributionToken(w)
			return
		}
		principal, _ := identity.Claims["email"].(string)
		verified, _ := identity.Claims["email_verified"].(bool)
		if !verified || principal == "" {
			refuseAttributionToken(w)
			return
		}
		if principal != opts.GatewayPrincipal && principal != opts.RelayPrincipal {
			http.Error(w, "attribution grant required", http.StatusForbidden)
			return
		}
		uid := readAttributionUID(w, r)
		if uid == "" {
			http.Error(w, "expected JSON with one actor_uid", http.StatusBadRequest)
			return
		}
		// The oldest fact read for the answer is no earlier than the start of
		// this lookup. Do not timestamp a slow lookup after it returns.
		observed := now()
		record, err := opts.Lookup(ctx, uid)
		if age := now().Sub(observed); err != nil || ctx.Err() != nil || age < 0 || age > actorAttributionFreshness {
			http.Error(w, "attribution unavailable", http.StatusServiceUnavailable)
			return
		}
		if record.Controller == (record.Issue != "") {
			http.NotFound(w, r)
			return
		}
		var issue *string
		if !record.Controller {
			issue = &record.Issue
		}
		priority := "normal"
		if record.Controller || record.High {
			priority = "high"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Project    string    `json:"project"`
			Issue      *string   `json:"issue"`
			Priority   string    `json:"priority"`
			ObservedAt time.Time `json:"observed_at"`
		}{opts.Project, issue, priority, observed.UTC()})
	})
}

func refuseAttributionToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, "valid Google identity token required", http.StatusUnauthorized)
}

func readAttributionUID(w http.ResponseWriter, r *http.Request) string {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return ""
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	if opener, err := decoder.Token(); err != nil || opener != json.Delim('{') {
		return ""
	}
	if key, err := decoder.Token(); err != nil || key != "actor_uid" {
		return ""
	}
	var uid string
	if err := decoder.Decode(&uid); err != nil || uid == "" || strings.TrimSpace(uid) != uid {
		return ""
	}
	if closer, err := decoder.Token(); err != nil || closer != json.Delim('}') {
		return ""
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ""
	}
	return uid
}
