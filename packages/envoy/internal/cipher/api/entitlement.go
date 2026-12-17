package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// The entitlement routes' paths, which Register mounts only when the broker keeps what each reads.
const (
	entitlementListPath          = entitlementwire.ListPath
	entitlementMembershipPath    = entitlementwire.MembershipPath
	entitlementNotificationsPath = "/v1/entitlement/notifications"
)

// The entitlement routes' bodies: entitlementwire's types themselves, named here because the
// reference documents a route's body from a type this package declares (handlers_introspect.go).
type (
	entitlementListResponse  = entitlementwire.List
	membershipRequestBody    = entitlementwire.MembershipRequest
	membershipAnswerResponse = entitlementwire.MembershipAnswer
)

// EntitlementCaller is one entry of BROKER_ENTITLEMENT_CALLERS: a service that reads the
// entitlement view, by the account whose identity token it presents. Roster is whether it may read
// the whole list of entitled people (GET /v1/entitlement); Groups are the groups whose membership
// it may ask about (POST /v1/entitlement/membership), and no other.
type EntitlementCaller struct {
	// Name is what the caller calls as, the identity a handler logs.
	Name   string
	Roster bool
	// Groups are lowercase group addresses, sorted.
	Groups []string
	// Issuers is the names, in BROKER_K8S_OIDC_ISSUER, of the issuers a Kubernetes caller's token
	// is taken from, as its entry names them or, where it names none, the first issuer alone;
	// none for a Google caller.
	Issuers []string
}

// MayAsk reports whether the caller's entry lists group.
func (c EntitlementCaller) MayAsk(group string) bool {
	_, found := slices.BinarySearch(c.Groups, group)
	return found
}

// EntitlementView is the broker's entitlement view (entitlement.View) as its routes read it: the
// whole list, the list once it differs from a digest, and the Reports API's push receiver. List
// and Wait answer entitlement.ErrUnavailable while the view cannot tell who is entitled.
type EntitlementView interface {
	List() (entitlementwire.List, error)
	Wait(ctx context.Context, after string) (entitlementwire.List, error)
	Receive(w http.ResponseWriter, r *http.Request)
}

// MembershipReader answers whether a group's last good read lists a login, and whether that read
// is fresh: the second group reader cmd/cipherd builds for membership answers, whose reads go
// stale ten minutes after they are made (groups.Reader, Membership).
type MembershipReader interface {
	Membership(group, login string) (listed, fresh bool)
}

// entitlementCaller authenticates a caller of the entitlement routes: its identity token verified
// as a BROKER_API_ACCOUNTS caller's is (identityAccount), and its account listed in
// BROKER_ENTITLEMENT_CALLERS from an issuer its entry names (issuerNamed), or 403
// ACCOUNT_NOT_LISTED.
func (s *server) entitlementCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	verified, ok := s.identityAccount(w, r)
	if !ok {
		return caller{}, false
	}
	listed, found := s.deps.EntitlementCallers[verified.Account]
	if !found {
		writeError(w, http.StatusForbidden, "ACCOUNT_NOT_LISTED", "this account is not in BROKER_ENTITLEMENT_CALLERS")
		return caller{}, false
	}
	if !issuerNamed(w, verified, listed.Issuers, "ACCOUNT_NOT_LISTED", "BROKER_ENTITLEMENT_CALLERS entry") {
		return caller{}, false
	}
	return caller{entitlement: listed}, true
}

// entitlementList answers GET /v1/entitlement: the whole list of entitled people, to a caller
// whose entry holds the roster right (403 ROSTER_NOT_ALLOWED otherwise). With after, a digest the
// caller holds, and wait, a number of seconds, it answers once the list's digest differs from
// after, at once when it already does, or once the wait ends, with the list as it then stands; a
// wait above entitlementwire.MaxWait waits that long. While the view cannot tell who is entitled it
// answers 503 ENTITLEMENT_UNAVAILABLE, so a caller acts on nothing until it can.
func (s *server) entitlementList(w http.ResponseWriter, r *http.Request, who EntitlementCaller) {
	if !who.Roster {
		writeError(w, http.StatusForbidden, "ROSTER_NOT_ALLOWED", "the caller "+strconv.Quote(who.Name)+" may not read the list of entitled people")
		return
	}
	query := r.URL.Query()
	after := query.Get("after")
	var wait time.Duration
	if raw := query.Get("wait"); raw != "" {
		seconds, err := strconv.Atoi(raw)
		if err != nil || seconds < 0 {
			writeError(w, http.StatusBadRequest, "REQUEST_INVALID", "wait must be a whole number of seconds")
			return
		}
		wait = min(time.Duration(seconds)*time.Second, entitlementwire.MaxWait)
	}
	var list entitlementListResponse
	var err error
	if after != "" && wait > 0 {
		ctx, cancel := s.clock.WithTimeout(r.Context(), wait)
		list, err = s.deps.Entitlement.Wait(ctx, after)
		cancel()
		// A wait that ran its whole span answers the list as it stands, which is the same list.
		if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
			list, err = s.deps.Entitlement.List()
		}
	} else {
		list, err = s.deps.Entitlement.List()
	}
	switch {
	case errors.Is(err, entitlement.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "ENTITLEMENT_UNAVAILABLE", "the broker cannot tell who is entitled now; act on nothing and ask again")
		return
	case err != nil:
		if r.Context().Err() != nil {
			return
		}
		writeInternal(w, "entitlement list", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// entitlementMembership answers POST /v1/entitlement/membership: whether the body's member is a
// member of the body's group, nested groups included, by the membership reader's last read of the
// group, made at most ten minutes ago. A group the caller's entry does not list is 403
// GROUP_NOT_ALLOWED, answered before the reader is asked; a group with no fresh read is 503
// MEMBERSHIP_UNAVAILABLE.
func (s *server) entitlementMembership(w http.ResponseWriter, r *http.Request, who EntitlementCaller) {
	var body membershipRequestBody
	if !readJSON(w, r, &body, "REQUEST_INVALID") {
		return
	}
	group, member := record.CanonicalLogin(body.Group), record.CanonicalLogin(body.Member)
	if group == "" || member == "" {
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID", "the body names a group and a member, each an address")
		return
	}
	if !who.MayAsk(group) {
		writeError(w, http.StatusForbidden, "GROUP_NOT_ALLOWED", "the caller may not ask about the members of this group")
		return
	}
	listed, fresh := s.deps.Membership.Membership(group, member)
	if !fresh {
		slog.Warn("broker: a membership was asked of a group with no fresh read", "caller", who.Name, "group", group)
		writeError(w, http.StatusServiceUnavailable, "MEMBERSHIP_UNAVAILABLE", "the broker holds no read of "+group+" from the last ten minutes; ask again")
		return
	}
	writeJSON(w, http.StatusOK, membershipAnswerResponse{Member: listed})
}

// entitlementNotification answers POST /v1/entitlement/notifications: the Reports API's push of a
// Workspace change, which the view's receiver reads (entitlement.View.Receive).
func (s *server) entitlementNotification(w http.ResponseWriter, r *http.Request) {
	s.deps.Entitlement.Receive(w, r)
}
