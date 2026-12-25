package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	errDispatchReachNotFound = errors.New("no session registration found")
	errDispatchReachUnread   = errors.New("session registration scope could not be proved")
	dispatchReachProject     = regexp.MustCompile(contracts.ProjectKeyPattern)
)

type dispatchReachProof struct {
	view            listenerwire.SessionReach
	scopeGeneration string
}

func writeDispatchReach(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	w.Header().Set("Cache-Control", "no-store")
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a session's registration scope")
		return
	}
	proof, err := readDispatchReach(ctx, d, sessionID)
	switch {
	case errors.Is(err, errDispatchReachNotFound):
		writeJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeDispatchReachNotFound, Error: errDispatchReachNotFound.Error()})
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, errDispatchReachUnread.Error())
	default:
		writeJSON(w, http.StatusOK, proof.view)
	}
}

func readDispatchReach(ctx context.Context, d *listenerDeps, sessionID string) (dispatchReachProof, error) {
	if _, named := bus.SessionConsumerName(sessionID); !named {
		return dispatchReachProof{}, errDispatchReachUnread
	}
	entry, entryRevision, marker, err := d.sessions.ReadReachRegistration(ctx, sessionID)
	if err != nil {
		return dispatchReachProof{}, err
	}
	known, knownRevision, err := d.known.ReadReachRecord(ctx, sessionID)
	if err != nil {
		return dispatchReachProof{}, err
	}
	if known.SessionID == "" && entryRevision == 0 {
		_, revision, _, err := d.sessions.ReadReachRegistration(ctx, sessionID)
		if err != nil || revision != 0 {
			return dispatchReachProof{}, errDispatchReachUnread
		}
		return dispatchReachProof{}, errDispatchReachNotFound
	}
	generation, witnessedStop := known.ReachWitness()
	projects := known.ScopeProjects()
	if generation == "" || slices.ContainsFunc(projects, func(project string) bool { return !dispatchReachProject.MatchString(project) }) {
		return dispatchReachProof{}, errDispatchReachUnread
	}
	stopped := entry.SessionID == "" || d.sessions.EntryState(entry) == session.Gone
	if entry.SessionID != "" {
		if entry.ReachGeneration() != generation || !slices.Equal(entry.Projects, projects) {
			return dispatchReachProof{}, errDispatchReachUnread
		}
	} else if marker.Revision == 0 || marker != witnessedStop {
		return dispatchReachProof{}, errDispatchReachUnread
	}

	interest, interestRevision, err := d.registry.FromLeader(ctx, sessionID)
	if err != nil && (!stopped || !errors.Is(err, nats.ErrKeyNotFound)) {
		return dispatchReachProof{}, err
	}
	scopeGeneration, ready := interest.ReachScope()
	if interest.SessionID != "" && !ready {
		return dispatchReachProof{}, errDispatchReachUnread
	}
	grants := []dispatchReachRole{}
	if !stopped {
		grants, err = dispatchReachRoles(ctx, d.registry, sessionID, interest.Topics)
		if err != nil {
			return dispatchReachProof{}, err
		}
	}
	_, currentInterestRevision, err := d.registry.FromLeader(ctx, sessionID)
	if currentInterestRevision != interestRevision || (err != nil && (!stopped || !errors.Is(err, nats.ErrKeyNotFound))) {
		return dispatchReachProof{}, errDispatchReachUnread
	}
	currentKnown, currentKnownRevision, err := d.known.ReadReachRecord(ctx, sessionID)
	if err != nil || currentKnownRevision != knownRevision || currentKnown.SessionID != sessionID {
		return dispatchReachProof{}, errDispatchReachUnread
	}
	currentEntry, currentEntryRevision, currentMarker, err := d.sessions.ReadReachRegistration(ctx, sessionID)
	if err != nil || currentEntryRevision != entryRevision || currentMarker != marker ||
		(currentEntry.SessionID == "" || d.sessions.EntryState(currentEntry) == session.Gone) != stopped {
		return dispatchReachProof{}, errDispatchReachUnread
	}

	projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	if projects == nil {
		projects = []string{}
	}
	roles := make([]string, 0, len(grants))
	for _, role := range grants {
		roles = append(roles, role.Name)
	}
	identity, err := json.Marshal(struct {
		SessionID     string
		Generation    string
		InterestScope string
		Projects      []string
		Stopped       bool
		Roles         []dispatchReachRole
	}{sessionID, generation, scopeGeneration, projects, stopped, grants})
	if err != nil {
		return dispatchReachProof{}, err
	}
	digest := sha256.Sum256(identity)
	return dispatchReachProof{
		view: listenerwire.SessionReach{
			SessionID: sessionID, Projects: projects, Roles: roles,
			Revision: hex.EncodeToString(digest[:]), Topics: append([]string{}, interest.Topics...), InterestRevision: interestRevision,
		},
		scopeGeneration: scopeGeneration,
	}, nil
}

func beginRegistrationReach(ctx context.Context, d *listenerDeps, sessionID string, brokerToken bool) (string, error) {
	row, _, err := d.registry.FromLeader(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, store.ErrMalformedInterest):
		return "", nil
	case err != nil:
		return "", err
	}
	pending, ready := row.ReachScope()
	if pending == "" && !brokerToken {
		return "", nil
	}
	if pending != "" && !ready {
		entry, _, _, err := d.sessions.ReadReachRegistration(ctx, sessionID)
		if err != nil {
			return "", err
		}
		generation := entry.ReachGeneration()
		if generation == "" || entry.ReachRegistration.InterestScope != pending {
			return "", store.ErrInterestScopeChanged
		}
		known, _, err := d.known.ReadReachRecord(ctx, sessionID)
		if err != nil {
			return "", err
		}
		if knownGeneration, _ := known.ReachWitness(); knownGeneration != generation || !slices.Equal(known.ScopeProjects(), entry.Projects) {
			return "", store.ErrInterestScopeChanged
		}
		if err := d.registry.SettleInterestScope(ctx, sessionID, pending, nil); err != nil {
			return "", err
		}
	}
	return d.registry.BeginInterestScope(ctx, sessionID, nil)
}

type dispatchReachRole struct {
	Name      string
	GrantID   string
	ClaimedAt int64
}

func dispatchReachRoles(ctx context.Context, registry *store.Registry, sessionID string, topics []string) ([]dispatchReachRole, error) {
	candidates, err := registry.RolesHeldBy(sessionID)
	if err != nil {
		return nil, err
	}
	for _, topic := range topics {
		if role, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix); ok && role != "" && !strings.ContainsAny(role, "*>") {
			if key := store.RoleClaimKeyOf(role); key != "" {
				candidates = append(candidates, key)
			}
		}
	}
	slices.Sort(candidates)
	roles := []dispatchReachRole{}
	for _, role := range slices.Compact(candidates) {
		claim, err := registry.RoleClaimFromLeader(ctx, role)
		if err != nil {
			return nil, err
		}
		if claim.HolderSessionID == sessionID {
			grant := dispatchReachRole{Name: role, GrantID: claim.GrantID}
			if grant.GrantID == "" {
				grant.ClaimedAt = claim.ClaimedAt
			}
			roles = append(roles, grant)
		}
	}
	return roles, nil
}
