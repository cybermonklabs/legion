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
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	errDispatchReachNotFound = errors.New("no session registration found")
	errDispatchReachUnread   = errors.New("session registration scope could not be proved")
	errDispatchRoleReachAuth = errors.New("the role change requires the session's authenticated registration")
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
	} else if !witnessedStop.MatchesMarker(marker) {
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
	grants, err := dispatchReachRoles(ctx, d.registry, sessionID, interest.Topics)
	if err != nil {
		return dispatchReachProof{}, err
	}
	legion, err := readDispatchAffiliation(ctx, d, sessionID)
	if err != nil {
		return dispatchReachProof{}, err
	}
	currentLegion, err := readDispatchAffiliation(ctx, d, sessionID)
	if err != nil || currentLegion != legion {
		return dispatchReachProof{}, errDispatchReachUnread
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
	if legion.RoleToken != "" {
		roles = append(roles, legion.RoleToken)
		slices.Sort(roles)
		roles = slices.Compact(roles)
	}
	identity, err := json.Marshal(struct {
		SessionID     string
		Generation    string
		InterestScope string
		Projects      []string
		Stopped       bool
		Roles         []dispatchReachRole
		LegionRole    string
	}{sessionID, generation, scopeGeneration, projects, stopped, grants, legion.RoleToken})
	if err != nil {
		return dispatchReachProof{}, err
	}
	digest := sha256.Sum256(identity)
	if interest.ScopeOnly() {
		interestRevision = 0
	}
	return dispatchReachProof{
		view: listenerwire.SessionReach{
			SessionID: sessionID, Projects: projects, Roles: roles,
			Revision: hex.EncodeToString(digest[:]), Topics: append([]string{}, interest.Topics...), InterestRevision: interestRevision,
		},
		scopeGeneration: scopeGeneration,
	}, nil
}

func readDispatchAffiliation(ctx context.Context, d *listenerDeps, sessionID string) (legionagents.Affiliation, error) {
	if legionagents.ValidateSessionID(sessionID) != nil {
		return legionagents.Affiliation{}, nil
	}
	if d.legionAgents == nil {
		return legionagents.Affiliation{}, errDispatchReachUnread
	}
	agents := d.legionAgents.store()
	if agents == nil {
		return legionagents.Affiliation{}, errDispatchReachUnread
	}
	affiliation, err := agents.ReadAffiliation(ctx, sessionID)
	if errors.Is(err, legionagents.ErrNotFound) {
		return legionagents.Affiliation{}, nil
	}
	return affiliation, err
}

func beginRegistrationReach(ctx context.Context, d *listenerDeps, sessionID string, brokerToken bool) (string, error) {
	row, _, err := d.registry.FromLeader(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		if brokerToken {
			return d.registry.BeginInterestScope(ctx, sessionID, nil)
		}
		return "", nil
	case errors.Is(err, store.ErrMalformedInterest):
		if brokerToken {
			return d.registry.BeginInterestScope(ctx, sessionID, nil)
		}
		return "", nil
	case err != nil:
		return "", err
	}
	generation, _ := row.ReachScope()
	if generation == "" && !brokerToken {
		if _, err := row.PendingInterestScope(); err != nil {
			return "", err
		}
		return "", nil
	}
	if err := recoverPendingInterestScope(ctx, d, sessionID, nil); err != nil {
		return "", err
	}
	return d.registry.BeginInterestScope(ctx, sessionID, nil)
}

func beginRoleReach(ctx context.Context, d *listenerDeps, sessionID, roleKey string, brokerToken bool, sent bus.Sent) (string, bool, error) {
	row, _, err := d.registry.FromLeader(ctx, sessionID)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return "", false, err
	}
	pending, err := row.PendingInterestScope()
	if err != nil {
		return "", false, err
	}
	generation, ready := row.ReachScope()
	entry, _, _, err := d.sessions.ReadReachRegistration(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	protected := ready || entry.ReachGeneration() != "" ||
		pending.Generation != "" && pending.Kind != store.InterestScopeLegacyRole
	if protected && !brokerToken {
		return "", false, errDispatchRoleReachAuth
	}
	if pending.Generation != "" {
		if err := recoverPendingInterestScope(ctx, d, sessionID, sent); err != nil {
			return "", false, err
		}
	}
	if !protected {
		generation, err := d.registry.BeginLegacyRoleInterestScope(ctx, sessionID, sent)
		return generation, false, err
	}
	if entry.ReachGeneration() == "" || generation == "" || row.ScopeOnly() {
		return "", false, errDispatchReachUnread
	}
	generation, err = d.registry.BeginRoleInterestScope(ctx, sessionID, roleKey, sent)
	return generation, true, err
}

func recoverPendingInterestScope(ctx context.Context, d *listenerDeps, sessionID string, sent bus.Sent) error {
	pending, err := d.registry.PendingInterestScope(ctx, sessionID)
	if err != nil || pending.Generation == "" {
		return err
	}
	if pending.Phase == store.InterestScopeReserved {
		return d.registry.ReclaimUnarmedInterestScope(ctx, sessionID, pending.Generation, sent)
	}
	return settleProvedInterestScope(ctx, d, sessionID, pending, sent)
}

func settleProvedInterestScope(ctx context.Context, d *listenerDeps, sessionID string, pending store.PendingInterestScope, sent bus.Sent) error {
	if pending.Phase != store.InterestScopeArmed || pending.Generation == "" {
		return store.ErrInterestScopeChanged
	}
	if pending.Kind == store.InterestScopeLegion {
		affiliation, err := readDispatchAffiliation(ctx, d, sessionID)
		if err != nil {
			return err
		}
		if affiliation.RoleToken == "" || affiliation.ScopeGeneration != pending.Generation {
			return store.ErrInterestScopeChanged
		}
		return d.registry.SettleInterestScope(ctx, sessionID, pending.Generation, sent)
	}
	entry, _, marker, err := d.sessions.ReadReachRegistration(ctx, sessionID)
	if err != nil {
		return err
	}
	known, _, err := d.known.ReadReachRecord(ctx, sessionID)
	if err != nil {
		return err
	}
	generation, stop := known.ReachWitness()
	switch pending.Kind {
	case store.InterestScopeStop:
		if generation == "" || entry.SessionID != "" || stop.InterestScope != pending.Generation || !stop.MatchesMarker(marker) {
			return store.ErrInterestScopeChanged
		}
	case store.InterestScopeRegistration, store.InterestScopeRole, "":
		if generation == "" || entry.ReachGeneration() != generation || !slices.Equal(known.ScopeProjects(), entry.Projects) {
			return store.ErrInterestScopeChanged
		}
		if pending.Kind == store.InterestScopeRole {
			role := entry.ReachRoleWitness()
			if role.InterestScope != pending.Generation || role.RoleKey == "" || role.RoleKey != pending.RoleKey ||
				role.GrantID == "" || role != known.ReachRoleWitness() {
				return store.ErrInterestScopeChanged
			}
			claim, err := d.registry.RoleClaimFromLeader(ctx, role.RoleKey)
			if err != nil {
				return err
			}
			if claim.HolderSessionID != sessionID || claim.GrantID != role.GrantID || claim.ReachScopeGeneration() != pending.Generation {
				return store.ErrInterestScopeChanged
			}
		} else if entry.ReachRegistration.InterestScope != pending.Generation {
			return store.ErrInterestScopeChanged
		}
	default:
		return store.ErrInterestScopeChanged
	}
	return d.registry.SettleInterestScope(ctx, sessionID, pending.Generation, sent)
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
