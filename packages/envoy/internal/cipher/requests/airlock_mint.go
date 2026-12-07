// packages/envoy/internal/cipher/requests/airlock_mint.go
// airlock_mint.go is where an airlock grant's mints happen, and where they do not. A session's
// release of a name behind the airlock hands the session placeholders and no value, so it calls no
// minter to learn which slots the value fills: it reads the name's type and non-secret metadata
// instead (Machine.Metadata, airlockSlots). The proxy mints the value itself, once for each value
// generation of the grant on its pod (AirlockValues, read by proxy's valuesFor). The one mint a
// release still makes is a provider check that metadata cannot answer, and the value it mints is
// handed to the release's own pod as that pod's first generation of the grant (HandedValues), so a
// grant costs one mint for each pod and value generation.
package requests

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// AirlockPod is the airlock proxy of the pod a session's release runs on (proxy.Server), as that
// release reaches it. It is memory of this process alone: a value handed to it reaches no other
// pod, and another pod mints its own value at its own first call of the grant.
type AirlockPod interface {
	// HoldsValues reports whether the proxy holds a value generation of grantID it would still
	// spend: values it read under the live policy version, none of whose minted values is within
	// its margin of expiry, or a hand-off it has not spent yet. A release whose check must mint
	// answers that check from such a generation, with no mint of its own.
	HoldsValues(grantID string) bool
	// HandOff makes handed the next value generation of grantID on this pod, whose grant ends at
	// expires (nil for a grant that lasts until its session ends), and reports whether it did. It
	// does not where the proxy holds a generation of the grant it would still spend, or a
	// hand-off already, or has shut down: the caller then gives handed back (HandedValues.GiveBack).
	HandOff(grantID string, expires *time.Time, handed *HandedValues) bool
}

// HandedValues is the values a session's release minted for a check that must mint
// (secrets.Metadata.CheckMints) and hands its own pod's airlock proxy as the grant's next value
// generation there (AirlockPod.HandOff): the proxy's read of that generation spends them (Read) in
// place of a mint of its own, so the check's token is the token the proxy swaps in, and nothing
// revokes it. They are held in this process's memory alone, by the proxy's entry of the grant,
// which leaves at the grant's end, an hour unused, or a read that finds the grant ended; a
// hand-off that leaves unspent, or that the proxy will not spend, is given back (GiveBack).
type HandedValues struct {
	m       *Machine
	grantID string
	// version is the policy version the release that minted them was checked under, and expires
	// the earliest expiry among them, zero where none names one.
	version string
	expires time.Time

	mu sync.Mutex
	// names is each handed name no read has taken yet, as the release read it: its value, its
	// split and what it was minted from.
	names map[string]releasedName
}

// Version is the policy version the release that minted the values was checked under: the proxy
// spends them only while that version is the live one, as it spends values it read itself.
func (h *HandedValues) Version() string { return h.version }

// Expires is the earliest expiry among the handed values, zero where none names one: the proxy
// spends none within its own margin of it (mintAgainBefore), as it reads its own again.
func (h *HandedValues) Expires() time.Time { return h.expires }

// Read is AirlockValues of the grant the values were minted for, the whole release check and the
// final transaction that writes its grant.used row among it, with each handed name taken from the
// hand-off rather than minted: the read of the value generation the hand-off is. A name it cannot
// take - the policy version moved since the values were minted - is minted as AirlockValues mints
// it, and every handed value the read does not answer is given back.
func (h *HandedValues) Read(ctx context.Context) (map[string]AirlockSecret, string, error) {
	return h.m.airlockValues(ctx, h.grantID, h)
}

// GiveBack gives every handed value no read has taken back to its upstream (Machine.GiveBacks), in
// the background, and holds none after: the proxy calls it for a hand-off it will not spend, and
// for one whose entry leaves the cache unspent, so no check token stays live with nobody holding
// it. A nil HandedValues holds none.
func (h *HandedValues) GiveBack() {
	if h == nil {
		return
	}
	h.mu.Lock()
	rest := slices.Collect(maps.Values(h.names))
	h.names = nil
	h.mu.Unlock()
	h.m.giveBack(context.Background(), rest)
}

// take is name's handed value for a read whose checks ran under version, taken out of the
// hand-off, and false where it holds none of name or where the version is not the one its values
// were minted under.
func (h *HandedValues) take(name, version string) (releasedName, bool) {
	if h == nil {
		return releasedName{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	held, ok := h.names[name]
	if !ok || version != h.version {
		return releasedName{}, false
	}
	delete(h.names, name)
	return held, true
}

// handOff hands each value read minted for a check that must mint to this pod's airlock proxy, as
// the grant's next value generation there (AirlockPod.HandOff), once the release that minted it
// is recorded. A broker with no proxy port, and a pod whose proxy will not take it, holds none: such
// a value is given back, since nobody will spend it.
func (m *Machine) handOff(grantID string, checked grantRelease, read []releasedName) {
	names := map[string]releasedName{}
	var expires time.Time
	for _, released := range read {
		if !released.checkMinted {
			continue
		}
		names[released.name] = released
		if !released.expires.IsZero() && (expires.IsZero() || released.expires.Before(expires)) {
			expires = released.expires
		}
	}
	if len(names) == 0 {
		return
	}
	handed := &HandedValues{m: m, grantID: grantID, version: checked.set.Version, expires: expires, names: names}
	if m.AirlockPod == nil || !m.AirlockPod.HandOff(grantID, checked.expires, handed) {
		handed.GiveBack()
	}
}

// airlockSlots is a session's release of g, a granted name behind the airlock whose binding's way
// is way, served as served. For a minted type it answers the slots the type's value would fill and
// the shape the session holds in its place, read from the type's metadata (Machine.Metadata) with
// no minter called, and handled true. A name of no minted type is answered unhandled: its release
// reads the stored value as every release does, and takes the slots from that document's own
// fields (airlockSplitOf). So is a name whose source cannot be read, which that release refuses in
// its own words.
//
// The metadata read makes every refusal the type's minter makes before it asks an upstream for a
// credential, and its failure is answered as a failed mint (typeRefused): a release whose metadata
// GitHub did not answer, or answered in a form it cannot read, writes no placeholder and no
// grant.used row. Where the metadata says the provider check cannot be made without a mint
// (secrets.Metadata.CheckMints), the release mints once, as the proxy would, unless this pod's
// proxy holds a generation of the grant it would still spend (AirlockPod.HoldsValues), which
// answers the check: the value it mints is marked checkMinted, and Values hands it to this pod's
// proxy once the release is recorded (handOff). Such a mint is the minter's whole release, with
// every refusal of its answer (secrets.GitHubApp.Mint's heldBy among them) and its MintMessage
// lines; a value whose split fails is answered with the error, so the caller gives it back.
func (m *Machine) airlockSlots(ctx context.Context, grantID string, checked grantRelease, g requestedSecret, served policy.Secret, way string) (released releasedName, handled bool, err error) {
	secretType, source, minted, err := m.readSource(g, served)
	if err != nil || !minted {
		return releasedName{}, false, nil
	}
	if err := azureApproval(g, secretType); err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, err)
	}
	reader := m.Metadata[secretType]
	if reader == nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name,
			fmt.Errorf("secret %s is a minted type %q, but this broker has no metadata reader for it", g.name, secretType))
	}
	request, scope, version, err := m.typeRequest(ctx, g, served, secretType, source)
	if err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, err)
	}
	metadata, err := reader(ctx, request)
	if err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, m.typeRefused(ctx, g.name, secretType, version, err))
	}
	released = releasedName{name: g.name, secretType: served.Type(), gitHubValue: gitHubValueOf(served)}
	if metadata.CheckMints && (m.AirlockPod == nil || !m.AirlockPod.HoldsValues(grantID)) {
		return m.mintForCheck(ctx, grantID, checked, released, request, scope, version, way)
	}
	released.leftOut = metadata.LeftOut
	if scope != nil {
		m.noteLeftOut(g.name, scope, secrets.Minted{Accounts: metadata.Accounts, LeftOut: metadata.LeftOut})
	}
	if released.split, err = metadataSplit(released.secretType, released.gitHubValue, metadata, placeholderExpiry(checked.expires, time.Now())); err != nil {
		return releasedName{}, true, fmt.Errorf("release %s behind the airlock: %w", g.name, err)
	}
	return released, true, nil
}

// mintForCheck is airlockSlots' one mint: released, a name whose provider check its metadata
// cannot answer, minted from request as the proxy would mint it, split as the proxy's read splits
// it, and marked checkMinted for the hand-off. A split that refuses the value answers the value
// with the error, so the caller holds it for its give-back.
func (m *Machine) mintForCheck(ctx context.Context, grantID string, checked grantRelease, released releasedName, request secrets.MintRequest, scope *secrets.GitHubScope, version, way string) (releasedName, bool, error) {
	mint := m.Minters[request.Type]
	if mint == nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, released.name,
			fmt.Errorf("secret %s is a minted type %q, but this broker has no token minter for it", released.name, request.Type))
	}
	token, err := mint(ctx, request)
	if err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, released.name, m.typeRefused(ctx, released.name, request.Type, version, err))
	}
	if scope != nil {
		m.noteLeftOut(released.name, scope, token)
	}
	released.value, released.expires, released.leftOut = token.Value, token.Expires, token.LeftOut
	released.from, released.checkMinted = mintedFromOf(request.Type, request.Value, scope), true
	if released.split, err = airlockSplitOf(way, released.secretType, released.gitHubValue, token.Value); err != nil {
		return released, true, fmt.Errorf("release %s behind the airlock: %w", released.name, err)
	}
	released.split.identify(released.gitHubValue, token.Installations)
	m.logMinted(grantID, checked.enrollmentID, released.name, cmp.Or(way, proxyrules.WayMint), released)
	return released, true, nil
}

// placeholderDocumentLife is how long a document a session's release built from metadata says
// its placeholders last (its expires_at) for a grant that lasts until its session ends: one hour,
// the life GitHub gives an installation token, which is what a client of the minted document
// reads that field as. Such a client asks again within it, and the release it asks for mints
// nothing.
const placeholderDocumentLife = time.Hour

// placeholderExpiry is the expires_at a document built from metadata names (metadataSplit): the
// grant's end, when the placeholders in it stop opening anything, or placeholderDocumentLife from
// now for a grant with no end of its own. It is UTC to the whole second, as GitHub writes one.
func placeholderExpiry(grantEnds *time.Time, now time.Time) time.Time {
	if grantEnds != nil {
		return grantEnds.UTC().Truncate(time.Second)
	}
	return now.Add(placeholderDocumentLife).UTC().Truncate(time.Second)
}

// metadataSplit is the split of a minted type's name that a session's release learned from the
// name's type and its metadata alone (airlockSlots): the slots the proxy's own mint fills, each
// holding no value, and the shape the session holds, which is the minted document's with each
// slot's placeholder where the minted value's token would be. It reads the type and the profile's
// value form first, as airlockSplitOf does, so the slots are the ones that split of the minted
// value takes:
//
//   - an App's own JSON Web Token, a GitHub profile's bare token, and a value of every type whose
//     release is one string (google-login, google-service-account, anthropic-federation) are the
//     value slot's placeholder alone; a bare token's slot names the installation the metadata
//     selected;
//   - a GitHub profile of installations is one slot per installation, under its account
//     (GitHubSlot), in the installations document a minter writes: each installation's
//     installation_id, the placeholder as its token, and expires as its expires_at;
//   - an azure-login is the federated token's slot, in the document its minter writes: the
//     tenant and client ids of the stored value, the placeholder as the federated token, and
//     expires as its expires_at.
func metadataSplit(secretType, gitHubValue string, metadata secrets.Metadata, expires time.Time) (airlockSplit, error) {
	switch {
	case policy.ServesGitHubTokens(secretType) && gitHubValue == githubname.ValueToken:
		split := slotSplit(SlotValue)
		split.identify(gitHubValue, metadata.Installations)
		return split, nil
	case policy.ServesGitHubTokens(secretType) && gitHubValue != githubname.ValueApp:
		return installationsSplit(metadata.Installations, expires)
	case secretType == policy.TypeAzureLogin:
		return azureMetadataSplit(metadata.Azure, expires)
	default:
		return slotSplit(SlotValue), nil
	}
}

// slotSplit is the split of a value that is one string, learned from metadata: slot alone, holding
// no value, and its placeholder as the whole of what the session holds.
func slotSplit(slot string) airlockSplit {
	return airlockSplit{
		values: map[string]string{slot: ""},
		fill:   func(bySlot map[string]string) (string, error) { return bySlot[slot], nil },
	}
}

// installationsSplit is metadataSplit's installations document: one slot per installation of
// installations, each under its account lower-cased (GitHubSlot) and refused where two
// installations are of one account, as githubAppSplit refuses the minted document's.
func installationsSplit(installations []secrets.Installation, expires time.Time) (airlockSplit, error) {
	if len(installations) == 0 {
		return airlockSplit{}, fmt.Errorf("%w: its metadata names no installation, which the airlock stands a placeholder in for", ErrAirlockValueShape)
	}
	values := map[string]string{}
	identities := map[string]secrets.Installation{}
	for _, installation := range installations {
		slot := GitHubSlot(installation.Account)
		if other, clash := identities[slot]; clash {
			return airlockSplit{}, fmt.Errorf("%w: its installations %q and %q are the same owner, so one placeholder would stand for both", ErrAirlockValueShape, other.Account, installation.Account)
		}
		values[slot], identities[slot] = "", installation
	}
	return airlockSplit{values: values, installations: identities, fill: func(bySlot map[string]string) (string, error) {
		document := map[string]map[string]any{}
		for slot, installation := range identities {
			document[installation.Account] = map[string]any{"installation_id": installation.ID, "token": bySlot[slot], "expires_at": expires}
		}
		filled, err := json.Marshal(map[string]any{"installations": document})
		return string(filled), err
	}}, nil
}

// azureMetadataSplit is metadataSplit's azure-login document: the federated token's slot, and the
// tenant and client ids the proxy holds every exchange of that token to, refused where either is
// empty, as azureLoginSplit refuses a minted document naming none.
func azureMetadataSplit(identity secrets.AzureLoginValue, expires time.Time) (airlockSplit, error) {
	if identity.TenantID == "" || identity.ClientID == "" {
		return airlockSplit{}, fmt.Errorf("%w: its stored identity names no tenant or no client, which the airlock holds every exchange of its federated token to", ErrAirlockValueShape)
	}
	return airlockSplit{values: map[string]string{SlotAzureFederated: ""}, azure: identity, fill: func(bySlot map[string]string) (string, error) {
		filled, err := json.Marshal(map[string]any{
			"tenant_id":       identity.TenantID,
			"client_id":       identity.ClientID,
			"federated_token": bySlot[SlotAzureFederated],
			"expires_at":      expires,
		})
		return string(filled), err
	}}, nil
}
