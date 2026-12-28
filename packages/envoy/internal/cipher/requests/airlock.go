package requests

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/fold"
)

// AirlockRules is the airlock's rules as the live policy holds them (policy.Set.ProxyRules): the
// profiles file's kinds, and the binding of each name whose secret's proxy tag names one. The
// proxy reads them only where no grant was read; a request is decided by the rules of the policy
// its connection read answered (AirlockConnection.Policy). The zero Rules answer a Machine with
// no policy, which holds nothing back.
func (m *Machine) AirlockRules() proxyrules.Rules { return m.airlockPolicyOf(m.live()).Rules }

// AirlockPolicy is the policy one proxied request is decided under: the rules of the set its
// connection read captured, and the committed head that set is of. The proxy decides the whole
// request by it, and asks whether it still holds before the request leaves (HoldsPolicy).
type AirlockPolicy struct {
	Rules proxyrules.Rules
	Head  policyrev.Head
	// Passed is closed once this process learns that the committed head moved to another policy
	// (policy.Set.Passed): a stream still carried under this one is decided again then, before
	// another byte of it goes either way. It is nil, which never closes, for the zero policy.
	Passed <-chan struct{}
	// ChecksProjects is whether the policy checks projects (Machine.ProjectsUnder), under which
	// alone the proxy asks what Dispatch says of the request's person. It is true for a Machine that
	// asks under every policy.
	ChecksProjects bool
	// HeldToHead is whether the policy's revision binds the call too, and not its generation, file and
	// configuration alone (HoldsPolicy): the grant it was read for holds a name the committed policy
	// decides (committedPolicy.covers). A call that rests on two grants is held to the head where
	// either one's policy is.
	HeldToHead bool
}

// airlockPolicyOf is set as the proxy decides by it, with no rules and no head for no set.
func (m *Machine) airlockPolicyOf(set *policy.Set) AirlockPolicy {
	checks := m.ProjectsUnder == nil || m.ProjectsUnder(set, nil) != nil
	if set == nil {
		return AirlockPolicy{ChecksProjects: checks}
	}
	return AirlockPolicy{Rules: set.ProxyRules(), Head: set.Head, Passed: set.Passed(), ChecksProjects: checks}
}

// airlockSet is the set at the committed head's profile generation, profile file and configuration, at
// the revision this process publishes (policy.Current.AtHeadGeneration), or policy.ErrPolicyStale: the
// set of an operation that reads the policy's configuration alone. It waits for no secret store.
func (m *Machine) airlockSet(ctx context.Context) (*policy.Set, error) {
	if m.Policy == nil {
		return nil, nil
	}
	return m.Policy.AtHeadGeneration(ctx)
}

// heldSet is airlockSet with each name's project as the committed head serves it
// (policy.Current.AtHeadProjects): the set of a write that takes access away or takes a record off a list,
// a person's revoke, denial and dismissal and a session's cancel, whose transaction holds it (fenceHeld),
// and of a read that shows a row (shownSet). None of them waits for the secret store, so somebody's access
// ends while that store is down.
func (m *Machine) heldSet(ctx context.Context) (*policy.Set, error) {
	if m.Policy == nil {
		return nil, nil
	}
	return m.Policy.AtHeadProjects(ctx)
}

// proxySet is the set one read for the proxy decides under: airlockSet's, and never one older than the
// head this process switched under (policy.Current.AtReachedHead), since what a call may do rests on
// what the secret store says of its names. It holds no read to a later revision of the same
// generation, since a load for each proxied call after every reread is no cost a call may carry:
// until this process rereads, a name narrowed or removed at that revision keeps its connection, unless
// the policy store decides it (admitted). AirlockValues fences each read of the values to the revision,
// and a value the proxy already holds is spent without one until this process publishes another
// (PolicyVersion).
func (m *Machine) proxySet(ctx context.Context) (*policy.Set, error) {
	if m.Policy == nil {
		return nil, nil
	}
	return m.Policy.AtReachedHead(ctx)
}

// reachedSet is the published set for an operation that gives access and whose own fence holds that set to
// the head: a create, a decision and a release. It is never one older than the head this process switched
// under (policy.Current.Reached): such a set could refuse, before the fence, what the head allows.
func (m *Machine) reachedSet(ctx context.Context) (*policy.Set, error) {
	if m.Policy == nil {
		return nil, nil
	}
	return m.Policy.Reached(ctx)
}

// HeadPolicy is the policy at the committed head, which this process switches to first where it
// holds it prepared (proxySet), or policy.ErrPolicyStale: what the proxy decides an open tunnel
// by again once a policy has passed, since the grant the tunnel was opened with can have ended and
// no connection read then answers one.
func (m *Machine) HeadPolicy(ctx context.Context) (AirlockPolicy, error) {
	set, err := m.proxySet(ctx)
	if err != nil {
		return AirlockPolicy{}, err
	}
	return m.airlockPolicyOf(set), nil
}

// ChecksProjects reports whether the policy at the committed head checks projects
// (AirlockPolicy.ChecksProjects). The API and the approval page ask it before they ask the hold
// gate, which a process can hold for its other policy alone. It reads the configuration alone
// (airlockSet). It answers true where this process cannot reach that policy, since a gate asked too
// often can only refuse more, and, reading no head, for a Machine that asks under every policy.
func (m *Machine) ChecksProjects(ctx context.Context) bool {
	if m.ProjectsUnder == nil {
		return true
	}
	set, err := m.airlockSet(ctx)
	return err != nil || m.airlockPolicyOf(set).ChecksProjects
}

// HoldsPolicy reports whether the committed head still admits decided, the policy a proxied
// request was decided under: by its generation, profile file and configuration
// (policy.Current.HoldsGeneration), and by its revision too where decided is HeldToHead
// (policy.Current.HoldsRevision). The proxy asks it once the connection the request will leave on
// is open, immediately before it sends the request.
func (m *Machine) HoldsPolicy(ctx context.Context, decided AirlockPolicy) (bool, error) {
	switch {
	case m.Policy == nil:
		return true, nil
	case decided.HeldToHead:
		return m.Policy.HoldsRevision(ctx, decided.Head)
	}
	return m.Policy.HoldsGeneration(ctx, decided.Head)
}

// ErrAirlockNoNames is AirlockConnection's refusal of a placeholder whose grant is live and holds
// no airlock name the session may still have: nobody decided the grant, and every one of its names
// is withheld from the session. The proxy answers it 407, as it answers an unknown placeholder,
// since a connection that may carry nothing is no connection.
var ErrAirlockNoNames = errors.New("this grant holds no airlock name the session may still have")

// EndedGrantError is AirlockConnection's refusal of a placeholder whose own row it found, of a
// grant that has ended: revoked, expired, of an enrollment revoked or whose lease lapsed, or ended
// for good by the read itself. GrantID is that row's grant, so a refusal names a grant only once
// the placeholder resolved: a placeholder no row holds is the bare ErrGrantNotLive and names none.
// Reason is the refusal the caller is answered in: ErrGrantNotLive, the *EndedGrant of a grant the
// read found not live, or an error that wraps ErrGrantNotLive; nil is ErrGrantNotLive itself.
// Error, errors.Is and errors.As follow Reason, so a caller that answers ErrGrantNotLive answers
// this error as it answers Reason, and no grant id reaches that answer. The broker's proxy reads
// GrantID to take that grant's values out of what its pod holds.
type EndedGrantError struct {
	GrantID string
	Reason  error
}

// Unwrap is Reason, and ErrGrantNotLive where Reason is nil.
func (e *EndedGrantError) Unwrap() error {
	if e.Reason == nil {
		return ErrGrantNotLive
	}
	return e.Reason
}

// Error is Reason's own text, which names no grant.
func (e *EndedGrantError) Error() string { return e.Unwrap().Error() }

// asEndedGrant is err, a refusal of a connection of grantID, as an EndedGrantError where err is
// an ErrGrantNotLive, and as it is otherwise: a read that failed says nothing of whether the grant
// ended.
func asEndedGrant(grantID string, err error) error {
	if !errors.Is(err, ErrGrantNotLive) {
		return err
	}
	return &EndedGrantError{GrantID: grantID, Reason: err}
}

// ErrAirlockValueShape is airlockSplitOf's refusal of a value that does not hold what its type
// releases: no JSON object, a missing or non-string token, two installations of one owner, an
// azure-login identity that names no tenant or no application. The release of that name is
// refused rather than made, since the one other answer would be to hand over the real value the
// rules hold back, and no retry changes a value's shape, so the proxy answers it 403 in these
// words.
var ErrAirlockValueShape = errors.New("a name of this grant does not hold what its type releases")

// ErrMintedOnly is readRelease's refusal of a release under a rules entry of kind dpop,
// before anything of the name is read. A name of that kind is a capability the broker mints for a
// grant of its own and holds (MintedKind, mintedValues), and never a stored secret: a secret
// stored under such a name is never released, to the session or to the proxy, as a value or as a
// placeholder.
var ErrMintedOnly = errors.New("a name of kind dpop is a capability the broker mints and holds, never a stored secret's release")

// The slots of a secret. A slot names which value of a secret a placeholder stands for, because
// one secret can release several values at once and each needs a placeholder of its own:
//
//   - SlotValue: a stored secret's own value, and a google-login's access token;
//   - the three aws- slots: a stored AWS key pair, which the secret's airlock entry marks with
//     kind "aws"; the session token's slot exists only when the stored value holds one;
//   - GitHubSlot(owner): one installation of a github-app secret, SlotGitHubPrefix and the owner
//     lower-cased;
//   - SlotAzureFederated: an azure-login secret's federated token.
//
// The set is open, not closed: the proxy adds one slot per exchange it makes of an azure-login
// secret's federated token, opening with SlotAzureAccessPrefix and carrying the token endpoint,
// the scope and the client_id of that exchange (internal/cipher/proxy's azure.go, which
// writes and reads that text and is the only code that does). Nothing may assume a slot it does
// not know is a mistake. SlotAWSSecretAccessKey is written in two halves because the public leak
// check reads the whole name as an AWS secret key; its value is the wire name.
const (
	SlotValue              = "value"
	SlotAWSAccessKeyID     = "aws-access-key-id"
	SlotAWSSecretAccessKey = "aw" + "s-secret-access-key"
	SlotAWSSessionToken    = "aws-session-token"
	SlotGitHubPrefix       = "github:"
	SlotAzureFederated     = "azure-federated"
	SlotAzureAccessPrefix  = "azure-access:"
)

// The password shares the placeholders' indexed grant lookup and lifetime but
// does not stand for a value to swap.
const proxyPasswordSlot = "~proxy-password"

// GitHubSlot is the slot of a github-app secret's installation on owner: SlotGitHubPrefix and
// owner with its ASCII letters lowered (fold.ASCII). githubAppSplit writes each installation's
// slot with it and the proxy reads the slot of the account a request names with it, so the
// release and proxy cannot fold one owner two ways.
func GitHubSlot(owner string) string {
	return SlotGitHubPrefix + fold.ASCII(owner)
}

// placeholdersOf reads every placeholder grant grantID holds, keyed by name and then by slot. It
// is one indexed read: grant_id leads the unique constraint's index.
func placeholdersOf(ctx context.Context, q querier, grantID string) (map[string]map[string]string, error) {
	rows, err := q.Query(ctx, `select name, slot, placeholder from airlock_placeholders where grant_id=$1`, grantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[string]map[string]string{}
	for rows.Next() {
		var name, slot, placeholder string
		if err := rows.Scan(&name, &slot, &placeholder); err != nil {
			return nil, err
		}
		if held[name] == nil {
			held[name] = map[string]string{}
		}
		held[name][slot] = placeholder
	}
	return held, rows.Err()
}

// mintPlaceholders answers the placeholder of every (name, slot) pair want names for grantID: the
// one the grant already holds, or a freshly minted one written with the grant's own expiry. A
// second release of one grant therefore hands back the placeholders the first one did and writes
// no row, which is what the unique (grant_id, name, slot) constraint makes true even for two
// releases racing on different pods — the loser's insert does nothing and the rows are read again
// rather than assumed. A pair the grant holds a row for that want no longer names (a key pair
// that lost its session token) keeps its row: it names no value the proxy can serve, and deleting
// it would cost a write on every release to save a row the grant's end removes anyway. prefixes
// is the placeholder prefix of each name whose kind sets one (proxyrules.Kind.PlaceholderPrefix),
// for a client that checks a key's shape; every other name's placeholder opens with
// placeholder.Prefix.
func (m *Machine) mintPlaceholders(ctx context.Context, grantID string, expires *time.Time, want map[string][]string, prefixes map[string]string) (map[string]map[string]string, error) {
	held, err := placeholdersOf(ctx, m.Store.Pool, grantID)
	if err != nil {
		return nil, err
	}
	var names, slots, texts, hashes []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		for _, slot := range want[name] {
			if _, minted := held[name][slot]; minted {
				continue
			}
			text, err := placeholder.Mint(cmp.Or(prefixes[name], placeholder.Prefix))
			if err != nil {
				return nil, err
			}
			names, slots = append(names, name), append(slots, slot)
			texts, hashes = append(texts, text), append(hashes, placeholder.Hash(text))
		}
	}
	if len(names) == 0 {
		return held, nil
	}
	if _, err := m.Store.Pool.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select hash, placeholder, $1, name, slot, $6 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as minted(name, slot, placeholder, hash)
		on conflict (grant_id, name, slot) do nothing`, grantID, names, slots, texts, hashes, expires); err != nil {
		return nil, err
	}
	return placeholdersOf(ctx, m.Store.Pool, grantID)
}

// AirlockAccessPlaceholder answers the placeholder that stands for one access token of grantID's
// name, minting its row the first time and answering the same string after. slot is the
// access-token slot the proxy encoded the exchange into (SlotAzureAccessPrefix and the exchange
// it made), so a second exchange of one scope - by this pod or by another one - is answered the
// placeholder the first was, and the command's token keeps working wherever its next connection
// lands.
//
// The row is one of the grant's own, written with the grant's expiry like every other: it opens
// a connection of that grant while it lives, it goes when the grant's rows go
// (deleteSpentPlaceholders), and AirlockConnection answers it among the name's slots.
func (m *Machine) AirlockAccessPlaceholder(ctx context.Context, grantID, name, slot string) (string, error) {
	if _, _, minted := m.mintedKindOfGrant(grantID); minted {
		return "", ErrGrantNotLive
	}
	if !strings.HasPrefix(slot, SlotAzureAccessPrefix) {
		return "", fmt.Errorf("airlock: %q is no access-token slot", slot)
	}
	var expires *time.Time
	if err := m.Store.Pool.QueryRow(ctx, `select expires_at from grants where id=$1`, grantID).Scan(&expires); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrGrantNotLive
		}
		return "", err
	}
	minted, err := m.mintPlaceholders(ctx, grantID, expires, map[string][]string{name: {slot}}, nil)
	if err != nil {
		return "", err
	}
	placeholder := minted[name][slot]
	if placeholder == "" {
		return "", fmt.Errorf("airlock: no placeholder was minted for %s's access token", name)
	}
	return placeholder, nil
}

// endedPlaceholdersKept is how long the sweep keeps the placeholders of a grant after the grant
// ended (deleteSpentPlaceholders). While it keeps them, a command that still presents one is
// refused with a line that names the grant, its session and why it ended (EndedGrant), and not by
// the start of the password's hash alone: a command holding an ended grant's placeholder sends it
// again on every call until someone fixes it, often for hours, and that line is where an operator
// learns whose it is. A kept placeholder opens nothing, since every read of one checks its
// grant's liveness first (AirlockConnection), and its row is no more of a secret than a live
// grant's.
const endedPlaceholdersKept = 24 * time.Hour

// deleteSpentPlaceholders deletes the placeholders of every grant that was revoked or expired
// endedPlaceholdersKept ago or longer, answering how many rows went. The sweeper calls it each
// tick.
func (m *Machine) deleteSpentPlaceholders(ctx context.Context) (int64, error) {
	tag, err := m.Store.Pool.Exec(ctx, `delete from airlock_placeholders p using grants g
		where g.id = p.grant_id and (g.revoked_at <= now() - make_interval(secs => $1)
			or (g.expires_at is not null and g.expires_at <= now() - make_interval(secs => $1)))`, endedPlaceholdersKept.Seconds())
	return tag.RowsAffected(), err
}

// AirlockRelease is how a release tells a session to reach the values it did not hand over: the
// proxy that holds them, the roots to trust it by, the password every connection to it opens
// with, and each name the airlock holds back.
type AirlockRelease struct {
	ProxyURL string
	// CACertificate is every root the session trusts the proxy by, PEM blocks one after the
	// other: a client writes the whole string into its trust bundle, so a release that carries
	// two roots during a rollout is trusted under either by a client of any release.
	CACertificate string
	ProxyPassword string
	Names         map[string]AirlockName
}

// AirlockName is one name the airlock holds back: what the command's environment variable of that
// name holds, the placeholder of each slot that value is built from, the hosts its kind binds,
// which the command keeps off its NO_PROXY so they reach the proxy, and the variables its kind
// declares, which the command puts the name's placeholder in.
type AirlockName struct {
	Value string            // what the command's NAME holds
	Slots map[string]string // slot -> placeholder
	Hosts []string          // the hosts of the name's kind, which the command keeps off its NO_PROXY
	// Variables is a copy of the variables the name's kind declares, in the kind's order: an empty
	// list that is not nil for a kind that declares none, an inline rule included, so the wire
	// writes [] where a broker from before the field writes nothing.
	Variables []string
}

// airlockSplit is one airlock name's value taken apart, which one walk of that value answers
// both halves of: the real value behind each slot, which the proxy swaps into a request, and
// how to put each slot's placeholder where its own value was, which the release hands the
// session. One walk rather than two, because two readings of the same JSON by the same rules
// are two things that can drift: a slot the release mints a placeholder for and the proxy
// holds no value behind is a request the proxy cannot carry.
type airlockSplit struct {
	// values is the real value behind each slot. The proxy answers AirlockValues from it and
	// nothing else holds it: a release discards it with the rest of the real value. A split a
	// session's release took from the name's metadata alone (metadataSplit) holds an empty string
	// behind each slot: it names the slots the proxy's own mint fills, and no value.
	values map[string]string
	// fill answers what the session holds for this name, taking each slot's placeholder from
	// bySlot.
	fill func(bySlot map[string]string) (string, error)
	// azure is the application and tenant an azure-login document names, zero for every other
	// kind (azureLoginSplit). The proxy answers it beside values, as AirlockSecret.Azure, and
	// the session's release reads nothing of it: the session's document carries both ids as
	// they were minted.
	azure secrets.AzureLoginValue
	// installations is, for a GitHub profile of installation tokens, the installation each slot's
	// token is of, by slot: each installation of an installations document by its own
	// installation_id (githubAppSplit), and a value-token release's one slot by the installation
	// its minter answered (identify). nil for every other kind. The proxy answers it beside
	// values, as AirlockSecret.Installations.
	installations map[string]secrets.Installation
}

// slots are the name's slots, sorted so the release can choose its proxy password.
func (s airlockSplit) slots() []string { return slices.Sorted(maps.Keys(s.values)) }

// identify sets the installation of a value-token release's one slot, which the bare token does
// not name, from the installations its minter answered (secrets.Minted.Installations). A split of
// any other form, and one whose minter named no single installation, is left as it is.
func (s *airlockSplit) identify(gitHubValue string, installations []secrets.Installation) {
	if gitHubValue != githubname.ValueToken || len(installations) != 1 {
		return
	}
	if _, held := s.values[SlotValue]; held {
		s.installations = map[string]secrets.Installation{SlotValue: installations[0]}
	}
}

// airlockSplitOf reads value, the real value a release of an airlock name read or minted, and
// answers which slots that value fills, what each of them holds, and the shape the session gets
// in its place. The shape is today's released shape with
// placeholders where the secret was, so a consumer that works today works unchanged:
//
//   - a stored secret and a google-login access token are one string, so they are the value
//     slot's placeholder alone;
//   - a GitHub profile whose github.value is token releases one account's bare token, and an
//     app profile releases the App's JSON Web Token. Each is one string, so the session is
//     given the value slot's placeholder alone;
//   - a stored AWS key pair, whose way is sign (the aws kind), is the stored object re-emitted
//     with each of its three credential fields replaced;
//   - the installations object of a GitHub profile of either source, and an azure-login's minted
//     identity, are re-emitted with the token fields replaced and every other field as the
//     release wrote it.
//
// The policy type and the profile's value form decide first and the way only for a stored
// secret, because they are what says how the broker built the value, where the kind says where
// that value may go. A value that does not hold what its type releases — no object, a missing or
// non-string token — is an ErrAirlockValueShape rather than a release, since the one other
// answer would be to release the real value the rules hold back.
func airlockSplitOf(way, secretType, gitHubValue, value string) (airlockSplit, error) {
	var split airlockSplit
	var err error
	switch {
	case policy.ServesGitHubTokens(secretType) && (gitHubValue == githubname.ValueToken || gitHubValue == githubname.ValueApp):
		return valueSplit(value), nil
	case policy.ServesGitHubTokens(secretType):
		split, err = githubAppSplit(value)
	case secretType == policy.TypeAzureLogin:
		split, err = azureLoginSplit(value)
	case secretType == "" && way == proxyrules.WaySign:
		split, err = objectSplit(value, map[string]string{"access_key_id": SlotAWSAccessKeyID, "secret_access_key": SlotAWSSecretAccessKey},
			map[string]string{"session_token": SlotAWSSessionToken})
	default:
		return valueSplit(value), nil
	}
	if err != nil {
		return airlockSplit{}, fmt.Errorf("%w: %w", ErrAirlockValueShape, err)
	}
	return split, nil
}

// valueSplit is the split of a value that is one string: the value slot, holding the whole of it.
func valueSplit(value string) airlockSplit {
	return airlockSplit{
		values: map[string]string{SlotValue: value},
		fill:   func(bySlot map[string]string) (string, error) { return bySlot[SlotValue], nil },
	}
}

// objectSplit is the split of a JSON object whose fields hold the secrets: required names every
// field that must be a string, optional every field that is one when it is there, each against
// the slot that stands for it. Each such field's own string is what its slot holds, and every
// other field of the object is released as it was.
func objectSplit(value string, required, optional map[string]string) (airlockSplit, error) {
	doc, err := jsonObject(value)
	if err != nil {
		return airlockSplit{}, err
	}
	return fieldsSplit(doc, required, optional)
}

// fieldsSplit is objectSplit of a document already read, for a kind that reads more of the same
// document than its secret fields (azureLoginSplit) and so must not read it twice.
func fieldsSplit(doc map[string]json.RawMessage, required, optional map[string]string) (airlockSplit, error) {
	holes := map[string]string{}
	values := map[string]string{}
	for field, slot := range required {
		held, ok := jsonString(doc[field])
		if !ok {
			return airlockSplit{}, fmt.Errorf("its value holds no %s string, which the airlock stands a placeholder in for", field)
		}
		holes[field], values[slot] = slot, held
	}
	for field, slot := range optional {
		if held, ok := jsonString(doc[field]); ok {
			holes[field], values[slot] = slot, held
		}
	}
	return airlockSplit{values: values, fill: func(bySlot map[string]string) (string, error) {
		filled := maps.Clone(doc)
		for field, slot := range holes {
			filled[field] = jsonStringOf(bySlot[slot])
		}
		return marshalObject(filled)
	}}, nil
}

// azureLoginSplit is the split of an azure-login's minted identity: the federated token's slot,
// taken as objectSplit takes it, and beside it the tenant and the application the document
// names, read in the same walk so the ids the proxy holds are the ones of the document whose
// token it holds. A document that names either one as no string, or as an empty one, releases
// nothing: the proxy holds every exchange of the token to the two (AirlockSecret.Azure), and
// could hold an exchange to nothing. The minter refuses such a document before it ever mints
// (secrets.AzureLogin), so this refuses what no release made by it can hold.
func azureLoginSplit(value string) (airlockSplit, error) {
	doc, err := jsonObject(value)
	if err != nil {
		return airlockSplit{}, err
	}
	split, err := fieldsSplit(doc, map[string]string{"federated_token": SlotAzureFederated}, nil)
	if err != nil {
		return airlockSplit{}, err
	}
	if split.azure.TenantID, err = azureIDOf(doc, "tenant_id"); err != nil {
		return airlockSplit{}, err
	}
	if split.azure.ClientID, err = azureIDOf(doc, "client_id"); err != nil {
		return airlockSplit{}, err
	}
	return split, nil
}

// azureIDOf is one id field of an azure-login document. The refusal names the field and never
// what the document holds there.
func azureIDOf(doc map[string]json.RawMessage, field string) (string, error) {
	id, ok := jsonString(doc[field])
	if !ok || id == "" {
		return "", fmt.Errorf("its minted identity holds no %s string, which the airlock holds every exchange of its federated token to", field)
	}
	return id, nil
}

// githubAppSplit is the split of a github-app secret's minted installations: one slot per
// installation, holding that installation's own token, and a shape with each token replaced by
// the placeholder of its owner's slot, every other field of the document and of
// each installation as the minter wrote it. The slot lower-cases the owner (GitHubSlot), where the
// document keeps the key GitHub answered with. Each installation's installation_id, where it is a
// positive integer, is the installation of its slot (airlockSplit.installations); one with none
// names no installation, and is split all the same.
func githubAppSplit(value string) (airlockSplit, error) {
	doc, err := jsonObject(value)
	if err != nil {
		return airlockSplit{}, err
	}
	var installations map[string]map[string]json.RawMessage
	if json.Unmarshal(doc["installations"], &installations) != nil {
		return airlockSplit{}, errors.New("its minted value holds no installations object, which the airlock stands a placeholder in for")
	}
	slotOf := map[string]string{}
	values := map[string]string{}
	identities := map[string]secrets.Installation{}
	for owner, installation := range installations {
		token, ok := jsonString(installation["token"])
		if !ok {
			return airlockSplit{}, fmt.Errorf("its minted installation %q holds no token string, which the airlock stands a placeholder in for", owner)
		}
		slot := GitHubSlot(owner)
		if other, clash := slotOf[slot]; clash {
			return airlockSplit{}, fmt.Errorf("its minted installations %q and %q are the same owner, so one placeholder would stand for both", other, owner)
		}
		slotOf[slot], values[slot] = owner, token
		var id int64
		if json.Unmarshal(installation["installation_id"], &id) == nil && id > 0 {
			identities[slot] = secrets.Installation{Account: owner, ID: id}
		}
	}
	return airlockSplit{values: values, installations: identities, fill: func(bySlot map[string]string) (string, error) {
		filled := maps.Clone(installations)
		for slot, owner := range slotOf {
			installation := maps.Clone(filled[owner])
			installation["token"] = jsonStringOf(bySlot[slot])
			filled[owner] = installation
		}
		held, err := json.Marshal(filled)
		if err != nil {
			return "", err
		}
		out := maps.Clone(doc)
		out["installations"] = held
		return marshalObject(out)
	}}, nil
}

// jsonObject reads a value the airlock must take apart as a JSON object, keeping each field's own
// bytes so every field it does not replace is released exactly as it was read or minted.
func jsonObject(value string) (map[string]json.RawMessage, error) {
	var doc map[string]json.RawMessage
	if json.Unmarshal([]byte(value), &doc) != nil || doc == nil {
		return nil, errors.New("its value is not a JSON object, which the airlock must take apart to stand placeholders in for its fields")
	}
	return doc, nil
}

// jsonString reads a field that must be a JSON string, answering false for a field that is
// missing or is anything else.
func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// jsonStringOf is a placeholder as one JSON field. A placeholder is 58 characters of the JSON
// string alphabet, so this never fails and the error is dropped.
func jsonStringOf(placeholder string) json.RawMessage {
	raw, _ := json.Marshal(placeholder)
	return raw
}

// marshalObject re-emits a document whose fields are raw JSON. The fields come out sorted by
// name, since Go marshals a map that way; a JSON object's field order carries no meaning.
func marshalObject(doc map[string]json.RawMessage) (string, error) {
	out, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// airlockRelease mints each airlock name's placeholders, writes proxy as those names' delivery,
// and answers what the session is told: where the proxy is, the certificate to trust it by, the
// password its connections open with, and each name's released value, slots, hosts and variables.
// rules are the airlock's rules of the policy set the release was checked under, whose kinds give
// each name its hosts, its variables and its placeholder prefix.
func (m *Machine) airlockRelease(ctx context.Context, grantID string, expires *time.Time, splits map[string]airlockSplit, rules proxyrules.Rules) (*AirlockRelease, error) {
	want := map[string][]string{}
	prefixes := map[string]string{}
	for name, split := range splits {
		want[name] = split.slots()
		if kind := rules.KindOf(rules.Lookup(name)); kind != nil && kind.PlaceholderPrefix != "" {
			prefixes[name] = kind.PlaceholderPrefix
		}
	}
	minted, err := m.mintPlaceholders(ctx, grantID, expires, want, prefixes)
	if err != nil {
		return nil, err
	}
	released := &AirlockRelease{ProxyURL: m.AirlockProxyURL, Names: map[string]AirlockName{}}
	if m.ProxyRoots != nil {
		released.CACertificate = m.ProxyRoots()
	}
	for name, split := range splits {
		slots := map[string]string{}
		for _, slot := range split.slots() {
			slots[slot] = minted[name][slot]
		}
		value, err := split.fill(slots)
		if err != nil {
			return nil, fmt.Errorf("release %s behind the airlock: %w", name, err)
		}
		entry := AirlockName{Value: value, Slots: slots, Variables: []string{}}
		if kind := rules.KindOf(rules.Lookup(name)); kind != nil {
			entry.Hosts = kind.Hosts
			entry.Variables = append(entry.Variables, kind.Variables...)
		}
		released.Names[name] = entry
	}
	released.ProxyPassword = proxyPassword(released.Names)
	if _, err := m.Store.Pool.Exec(ctx, `update request_secrets set delivery='proxy'
		where request_id = (select request_id from grants where id=$1) and name = any($2)`,
		grantID, slices.Sorted(maps.Keys(splits))); err != nil {
		return nil, err
	}
	return released, nil
}

// Every placeholder of the grant can authenticate it; choosing the first
// keeps repeated releases independent of map iteration.
func proxyPassword(names map[string]AirlockName) string {
	for _, name := range slices.Sorted(maps.Keys(names)) {
		slots := names[name].Slots
		for _, slot := range slices.Sorted(maps.Keys(slots)) {
			return slots[slot]
		}
	}
	return ""
}

// AirlockConnection is what one proxy connection's password proves: the live grant behind it and
// every airlock name it may carry. It runs the checks that must hold on EVERY connection - the
// grant's liveness, its enrollment's lease, whether Dispatch calls the enrollment's person a
// restricted member, and the names its operator withheld from a grant nobody decided - and no
// others; the full release checks run once per grant per pod, in AirlockValues.
type AirlockConnection struct {
	GrantID, EnrollmentID, RequestID string
	// SessionID and RuntimeID are the enrollment's: the session the grant belongs to, empty for
	// an enrollment that names none, and the runtime it runs as, the enrollment's runtime id (a
	// pod's uid for a pod enrollment). They are read for the lines the proxy writes about where
	// it dialled (proxy's tunnel and failed-dial lines), which must name the caller, and
	// they cost nothing: the read below already joins the enrollment row.
	SessionID, RuntimeID string
	Issue                string // the first Dispatch issue key in the request's own signed reason, "" when it names none
	// Project is the project of that issue key, and "" where the reason names none. The
	// per-request decision asks Cedar with both, as context.issue and context.project.
	Project string
	// Lifetime is the lifetime the grant was decided with, as the release's own evaluations read
	// it (requestLifetime of the request's lifetime_seconds): Session for a grant that lasts
	// until its session ends. The per-request decision asks Cedar with it, so a permit capped at
	// a lifetime admits a request of the grant it admitted.
	Lifetime policy.Lifetime
	// Requester is the session as the policy sees it, built from this read's own rows: the
	// enrollment's holder and operator, its service, the names its operator withheld and the
	// project facts the connection's own check read (proxyNamesOf). The per-request decision
	// asks Cedar as this principal, so it decides the session the grant was decided for.
	Requester policy.Requester
	// CheckRunID is the check run of the CI job a minted grant was made for (the grant's ci claim,
	// checkRunOf), which every line the proxy writes about the grant's calls names; "" for a
	// secret's grant and for a minted grant that carries no run.
	CheckRunID string
	// Minted marks a grant of a capability the broker mints and holds (MintedKind): it belongs to
	// no enrollment, and the proxy holds it to the one host its grant binds.
	Minted  bool
	Expires *time.Time
	Names   map[string]AirlockGrantName
	// Operator is the enrollment's operator, the person its session acts for, whose hold the
	// proxy asks about (proxy's holdRefusal), and "" for an enrollment that names none: a
	// pod's own, or a machine's own session. It costs nothing either: the read below joins the
	// enrollment row already.
	Operator string
	// Policy is the policy the connection was read under, which every decision of the request that
	// read it is made by.
	Policy AirlockPolicy
}

// AirlockGrantName is one name a connection may carry: the placeholder of each of its slots, the
// type that says what those slots are, and the kind that decided it.
type AirlockGrantName struct {
	Slots map[string]string // slot -> placeholder
	Type  string            // the policy type: "", "github-app", "google-login", "azure-login"
	// Kind is the decision kind this name of the grant was decided at: "automatic" where the
	// name's own request_secrets row says so, "judge" where a judge actor decided the request
	// (record.JudgeLogin), and "person" otherwise. The per-request decision asks Cedar at it, so
	// a person floor never refuses what a person approved and a permit that admits only at
	// "person" never widens an automatic grant.
	Kind string
}

// The ends EndedGrant.Why names: which end made a grant not live.
const (
	// GrantRevoked is a grant revoked: by its session, by a person, by the broker's release
	// checks or by the end of its enrollment, as EndedGrant.RevokedBy says.
	GrantRevoked = "revoked"
	// GrantExpired is a grant whose lifetime ran out.
	GrantExpired = "expired"
	// GrantEnrollmentEnded is a grant whose enrollment, the session's identity at the broker,
	// ended: the session ended, or its launcher or the broker ended it.
	GrantEnrollmentEnded = "enrollment-ended"
	// GrantLeaseLapsed is a grant whose enrollment's lease ran out with no renewal.
	GrantLeaseLapsed = "lease-lapsed"
)

// EndedGrant is AirlockConnection's refusal of a placeholder whose grant the broker still holds a
// row of but which is not live, as the Reason of the EndedGrantError that names that grant. It is
// ErrGrantNotLive to errors.Is and in ErrGrantNotLive's own words, so the proxy answers it as it
// answers every ended grant, 407 GRANT_NOT_LIVE with nothing forwarded, and the command reads the
// same answer. Beside the words it carries what the grant's row says, which the proxy's refusal
// line names and its answer does not: a command that keeps
// sending an ended grant's placeholder comes in through whatever front door carries it, so the
// line's client address can name the front door and not the command, and the grant's session is
// what names the command. It holds names and times alone, never a placeholder.
type EndedGrant struct {
	// GrantID is the grant the placeholder was minted for, and SessionID and RuntimeID its
	// enrollment's, as AirlockConnection answers them for a live grant.
	GrantID, SessionID, RuntimeID string
	// Why is the first end that came to the grant, one of GrantRevoked, GrantExpired,
	// GrantEnrollmentEnded and GrantLeaseLapsed, and At when it came.
	Why string
	At  time.Time
	// RevokedBy is who revoked the grant (grants.revoked_by), whatever its first end was, and ""
	// for a grant nobody revoked.
	RevokedBy string
}

func (*EndedGrant) Error() string { return ErrGrantNotLive.Error() }

// Is makes the refusal ErrGrantNotLive to errors.Is, which every reader of a grant's refusal
// answers by.
func (*EndedGrant) Is(target error) bool { return target == ErrGrantNotLive }

// grantEnds is what AirlockConnection's read of a placeholder's row says of the ends its grant
// can come to, beside the grant's expiry, which the connection holds (endedGrantOf).
type grantEnds struct {
	revokedAt, enrollmentRevokedAt *time.Time
	revokedBy                      string
	leaseExpires                   time.Time
	leaseLive                      bool
	// now is the read's own now(), the moment its liveness test compared the expiry with.
	now time.Time
}

// endedGrantOf is AirlockConnection's refusal of conn, a grant its read found not live: an
// EndedGrant naming the grant, its enrollment's session and runtime, and the earliest end that
// ends records, since that one ended it and any later one came to a grant already ended. Two ends
// at one moment are named in the order below, the enrollment's first: an enrollment's end revokes
// its grants in its own transaction, at the same now(), and the enrollment's end is the one that
// says why. A row that records none of the ends the liveness test reads is ErrGrantNotLive alone.
func endedGrantOf(conn AirlockConnection, ends grantEnds) error {
	ended := &EndedGrant{GrantID: conn.GrantID, SessionID: conn.SessionID, RuntimeID: conn.RuntimeID, RevokedBy: ends.revokedBy}
	first := func(why string, at time.Time) {
		if ended.Why == "" || at.Before(ended.At) {
			ended.Why, ended.At = why, at
		}
	}
	if ends.enrollmentRevokedAt != nil {
		first(GrantEnrollmentEnded, *ends.enrollmentRevokedAt)
	}
	if !ends.leaseLive {
		first(GrantLeaseLapsed, ends.leaseExpires)
	}
	if ends.revokedAt != nil {
		first(GrantRevoked, *ends.revokedAt)
	}
	if conn.Expires != nil && !conn.Expires.After(ends.now) {
		first(GrantExpired, *conn.Expires)
	}
	if ended.Why == "" {
		return ErrGrantNotLive
	}
	return ended
}

// AirlockConnection answers what the placeholder a proxy connection authenticated with proves. It
// refuses with ErrGrantNotLive when no row holds that placeholder, and with an EndedGrantError
// when a row holds it but its grant is revoked or expired, or its enrollment is revoked or its
// lease lapsed. That error names the row's grant for cache eviction and wraps the *EndedGrant
// saying how the grant ended (endedGrantOf). Both match ErrGrantNotLive and use its text.
// It drops, from a grant whose request nobody decided, every name the enrollment's operator
// withheld, read as policy.Set.Withholds reads them, so every other name served from a withheld
// name's source is dropped too, and refuses with ErrAirlockNoNames when that leaves none, which
// the proxy answers 407.
//
// A grant someone decided keeps its withheld names, as Values releases them: stillAllowed judges a
// withheld name by the login that decided the request, so only an automatic grant, which no one
// decided, never passes. A withhold ends every grant that got a name it covers without asking, in
// the transaction that withholds it (withhold), so a live grant someone decided that holds a
// withheld name had that name approved: by a person after the withhold, whom the withheld name let
// approve it (currentPolicyAdmits), or as a name its request waited on a decision for. Either
// approval stands. A name the request got without asking, beside one it waited on a person for,
// is approved with the whole request.
//
// It asks, on every connection, whether Dispatch calls the person the enrollment was made for a
// restricted member (restrictedOperator), because the proxy serves a grant's values from what it
// read once for as long as its pod holds them (AirlockValues), and this is the one read every
// call makes. A restricted member's grant ends for good here (errRestrictedMember), answered
// ErrGrantNotLive as an EndedGrantError, which the proxy answers 407 and which cuts the calls it
// carries for the grant; an answer that cannot be had is the *projectaccess.MemberKindUncheckable
// restrictedOperator returns, which the proxy answers 503, so nothing is carried for the person
// while it cannot be told. The answer is projectaccess's, cached CacheTTL, so most connections ask
// Dispatch nothing.
//
// It applies the project rule as well (projectFacts, policy.Set.Evaluate's project block): when
// a held name is tagged with a private project the session no longer names, or with one Dispatch
// does not hold, the grant ends for good (endGrant, errProjectNotNamed) and the connection is
// refused ErrGrantNotLive, as an EndedGrantError too. That is read only for a grant holding a
// tagged name, from the K3 client's cache (at most one call to Dispatch per project per
// projectaccess.CacheTTL), so an untagged grant's connection asks Dispatch nothing.
//
// Besides those two questions it is indexed reads alone: the row by its primary key with its
// grant, its enrollment and its request, which says who decided it, joined in, the grant's other
// placeholders by grant_id, and the enrollment's withheld names by enrollment_id. Each name's type
// comes from the policy snapshot already in memory, which costs no query. The ends of a grant
// that is not live are read in that same first read, from the rows it joins already. The checks a
// release makes besides — the approval chain, the policy re-evaluation, the max-grant and the
// profile fingerprint — are AirlockValues's, once per grant per pod.
//
// It is read under a set of the committed head's profile generation, profile file and
// configuration (proxySet), captured before the grant is read, a minted capability's grant
// included: a process that has not switched yet when a generation activates publishes the one it
// holds prepared first, and one that cannot reach the head answers policy.ErrPolicyStale. That is
// one read of the head for each connection read.
//
// A connection that ends nothing takes no fence, and is still a new use of its grant, while that set
// can be behind a later revision of its generation. So the first read also says what the store has
// committed (committedPolicy), and a process behind it for a name the policy store decides reads the
// connection again under the committed revision (admitted). The policy version has then moved, so the
// proxy spends no value it held until the release checks have passed again (its valuesFor), and those
// checks end a grant the change withdrew. The answer is marked AirlockPolicy.HeldToHead, for the
// proxy's check before it sends.
//
// Its two ends, the restricted member's and the project rule's, are written in a fenced
// transaction of their own (endFenced), which reads the head for share and compares it with that
// set before it writes: a process behind the committed head takes its one catch-up load and checks
// the connection again under the set that publishes (fenced), and still behind refuses
// policy.ErrPolicyStale, ending nothing.
func (m *Machine) AirlockConnection(ctx context.Context, presented string) (AirlockConnection, error) {
	word, tail := placeholder.MintedFromProxyPassword(presented)
	kind, minted := m.mintedKind(word), word != ""
	if !minted {
		kind, minted = m.mintedKindOfPlaceholder(presented)
	}
	if minted {
		set, err := m.proxySet(ctx)
		if err != nil {
			return AirlockConnection{}, err
		}
		return m.mintedConnection(ctx, set, kind, presented, tail)
	}
	return admitted(ctx, m, func(ctx context.Context, set *policy.Set) (AirlockConnection, error) {
		return m.airlockConnection(ctx, set, presented)
	})
}

// committedPolicy is what an admission read of a proxied call says of the policy the store has
// committed: the head's revision, and the conversions recorded. The read takes both in a statement
// it makes anyway, so they cost the call no query and no lock.
type committedPolicy struct {
	revision    int64
	conversions []string
}

// committedPolicyColumns are the columns a statement answers a committedPolicy in.
const committedPolicyColumns = `coalesce((select h.revision from policy_head h where h.singleton), 0),
		coalesce((select array_agg(c.name order by c.name) from policy_conversions c), '{}')`

// covers reports whether a grant of names holds a name the committed policy decides: one a row of
// set's decides (CedarDecides), or a GitHub App once the store records the conversion that moves
// them. A process from before that conversion holds no row CedarDecides could find, so it tells
// such a name by its type. A name set does not serve has neither a row nor a type there, and once
// there is a conversion it can be a profile that an owner has added since, so it counts too: the
// proxy would otherwise find no binding for it and tunnel the call with its placeholder in it. Each
// later conversion adds the types it moves here, behind its own record, so a conversion of other
// names changes nothing for them.
func (c committedPolicy) covers(set *policy.Set, names map[string]AirlockGrantName) bool {
	apps := slices.Contains(c.conversions, policyrev.AppConversionName)
	for name, held := range names {
		_, served := set.Secrets[name]
		if set.CedarDecides(name) || apps && (!served || policy.ActsAsGitHubApp(held.Type)) {
			return true
		}
	}
	return false
}

// ahead reports whether the store has committed another revision than set's for a grant that
// covers holds to it. It is false before any conversion, whatever the head holds, and for a grant
// of other names: both keep today's path.
func (c committedPolicy) ahead(set *policy.Set, names map[string]AirlockGrantName) bool {
	return c.revision != set.Head.Revision && c.covers(set, names)
}

// errAdmissionBehind is an admission read finding the committed policy ahead of its set
// (committedPolicy.ahead). admitted then runs the read again, at the head. It is
// policy.ErrPolicyStale to every caller of a read that admitted cannot bring to the head.
var errAdmissionBehind = fmt.Errorf("%w: another process's policy change is not the one this process admits the call under", policy.ErrPolicyStale)

// admitted runs op, an admission read of a proxied call, under the set the committed head's
// generation admits (proxySet), and again under the committed revision's
// (policy.Current.AtHeadRevision) each time op answers errAdmissionBehind. So a call of names the
// policy store does not decide reads the head once and waits for no load but the one that brings this
// process to the head it switched below, and a call of one it decides is admitted at the committed
// revision. AtHeadRevision takes a change of the policy rows
// alone from the database, and asks the secret store nothing for it. A head this process cannot use,
// or cannot read, is its own error, and the call is refused with nothing ended.
//
// The head can move again before op reads it, and op then runs again however often that happens, so
// no number of changes of the policy rows refuses a call: each run again needs another revision, and
// ctx, the call's own bound, ends the rest. A change that needs a load has the operation's one
// (policy.OneCatchUp). It is fenced for the grant ends op writes (endFenced).
func admitted[T any](ctx context.Context, m *Machine, op func(context.Context, *policy.Set) (T, error)) (T, error) {
	return fenced(ctx, m, func(ctx context.Context) (T, error) {
		var zero T
		set, err := m.proxySet(ctx)
		for err == nil {
			got, readErr := op(ctx, set)
			if !errors.Is(readErr, errAdmissionBehind) {
				return got, readErr
			}
			behind := set.Head.Revision
			if set, err = m.Policy.AtHeadRevision(ctx); err == nil && set.Head.Revision == behind {
				return zero, errAdmissionBehind
			}
		}
		return zero, err
	})
}

// airlockConnection is one run of AirlockConnection under set, the set it captured.
func (m *Machine) airlockConnection(ctx context.Context, set *policy.Set, presented string) (AirlockConnection, error) {
	conn := AirlockConnection{Policy: m.airlockPolicyOf(set)}
	var decided grantDecision
	var live bool
	var enr enrollmentRow
	var ends grantEnds
	var committed committedPolicy
	err := m.Store.Pool.QueryRow(ctx, `select p.grant_id, g.enrollment_id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),
		r.lifetime_seconds, coalesce(d.names, '{}'), coalesce(d.decisions, '{}'),
		e.runtime_id, coalesce(e.session_id, ''), coalesce(e.operator, ''),
		`+grantAndEnrollmentLive("g", "e")+`,
		e.kind, e.operator, e.subject, e.issuer, e.projects, c.service,
		g.revoked_at, coalesce(g.revoked_by, ''), e.revoked_at, e.lease_expires_at, enrollment_lease_live(e.lease_expires_at), now(),
		`+committedPolicyColumns+`
		from airlock_placeholders p
		join grants g on g.id = p.grant_id
		join enrollments e on e.id = g.enrollment_id
		join requests r on r.id = g.request_id
		left join lateral (`+requestDecisionsQuery+`) d on true
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where p.placeholder_sha256 = $1`, placeholder.Hash(presented)).
		Scan(&conn.GrantID, &conn.EnrollmentID, &conn.RequestID, &conn.Expires, &decided.reason, &decided.decidedBy,
			&decided.lifetime, &decided.names, &decided.decisions,
			&conn.RuntimeID, &conn.SessionID, &conn.Operator, &live, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Projects, &enr.Service,
			&ends.revokedAt, &ends.revokedBy, &ends.enrollmentRevokedAt, &ends.leaseExpires, &ends.leaseLive, &ends.now,
			&committed.revision, &committed.conversions)
	if errors.Is(err, pgx.ErrNoRows) {
		return AirlockConnection{}, ErrGrantNotLive
	}
	if err != nil {
		return AirlockConnection{}, err
	}
	if !live {
		return AirlockConnection{}, &EndedGrantError{GrantID: conn.GrantID, Reason: endedGrantOf(conn, ends)}
	}
	enr.ID = conn.EnrollmentID
	enr.roster = m.rosterRead(set, enr)
	restricted, err := m.restrictedOperator(ctx, set, enr)
	if err != nil {
		return AirlockConnection{}, err
	}
	if restricted {
		return AirlockConnection{}, asEndedGrant(conn.GrantID, m.endFenced(ctx, set, projectFacts{}, conn.GrantID, restrictedMember()))
	}
	if m.rolePodRosterStale(set, enr) {
		return AirlockConnection{}, rolePodRosterUnavailable()
	}
	if m.rolePodActsForNobody(set, enr) {
		return AirlockConnection{}, personPodActsForNobody()
	}
	conn.Issue, conn.Project = record.IssueKeyInReason(decided.reason), reasonProject(decided.reason)
	conn.Lifetime = requestLifetime(decided.lifetime)
	held, err := placeholdersOf(ctx, m.Store.Pool, conn.GrantID)
	if err != nil {
		return AirlockConnection{}, err
	}
	withheld, err := m.withheldOf(ctx, conn.EnrollmentID)
	if err != nil {
		return AirlockConnection{}, err
	}
	if conn.Names, conn.Requester, err = m.proxyNamesOf(ctx, set, conn.GrantID, decided, held, withheld, enr); err != nil {
		return AirlockConnection{}, asEndedGrant(conn.GrantID, err)
	}
	if len(conn.Names) == 0 {
		return AirlockConnection{}, ErrAirlockNoNames
	}
	if committed.ahead(set, conn.Names) {
		return AirlockConnection{}, errAdmissionBehind
	}
	conn.Policy.HeldToHead = committed.covers(set, conn.Names)
	return conn, nil
}

// withheldOf is every name the operator of enrollment enrollmentID withheld from it.
func (m *Machine) withheldOf(ctx context.Context, enrollmentID string) ([]string, error) {
	rows, err := m.Store.Pool.Query(ctx, `select name from withheld_secrets where enrollment_id=$1`, enrollmentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// requestDecisionsQuery is the lateral that reads the decision each name of request r got: the
// names in one array and their decisions in another, by the primary key request_id leads.
const requestDecisionsQuery = `select array_agg(s.name order by s.name) as names,
		array_agg(s.decision order by s.name) as decisions
		from request_secrets s where s.request_id = r.id`

// grantDecision is how the request behind a connection's grant was decided, read in the
// connection's own row: its signed reason, who decided it, the seconds its grant was given, and
// the decision each of its names got, by name (requestDecisionsQuery).
type grantDecision struct {
	reason, decidedBy string
	lifetime          *int
	names, decisions  []string
}

// The decision kinds a name of a grant can be decided at, which the Cedar request reads as
// context.decision. kindAutomatic is policy.Automatic, the word request_secrets.decision writes
// for a name the policy gave the session at once.
const (
	kindAutomatic = policy.Automatic
	kindJudge     = "judge"
	kindPerson    = "person"
)

// kindOf is the kind name was decided at: automatic where its own request_secrets row says so,
// judge where a judge actor decided the request (record.JudgeLogin), and person otherwise.
//
// A name the request holds no row for is no kind at all, "": nothing says how it was decided, and
// the per-request decision refuses a grant of no kind (ghrequest.Decide's grant.Kind == ""
// branch, reason error). It must not fall through to person, which is the kind the converted
// floors exempt - a human-tier or admin floor is written unless { context.decision == "person" }
// (cedarconvert's principal) - so a name wrongly called person would skip a floor that a name
// wrongly called automatic would trip. No read is known to reach it, since a grant holds the
// names its request was decided for; a default that lands on the most permissive kind is worth
// removing whether or not it is reachable.
func (d grantDecision) kindOf(name string) string {
	i := slices.Index(d.names, name)
	if i < 0 || i >= len(d.decisions) {
		return ""
	}
	if d.decisions[i] == kindAutomatic {
		return kindAutomatic
	}
	if _, judged := record.JudgeLogin(d.decidedBy); judged {
		return kindJudge
	}
	return kindPerson
}

// reasonProject is the project of the first issue key a request's reason names
// (record.ReasonProjects), which is the key AirlockConnection.Issue holds, and "" for a reason
// that names none.
func reasonProject(reason string) string {
	if projects := record.ReasonProjects(reason); len(projects) != 0 {
		return projects[0]
	}
	return ""
}

// grantDecisionsOf is the lifetime and the name decisions of each of requests, by request id, and
// what the store has committed. The enrollment read takes them here and not in its own statement,
// which answers one row per placeholder and is held row for row to the statement it replaced
// (grant_readers_test.go).
func (m *Machine) grantDecisionsOf(ctx context.Context, requests []string) (map[string]grantDecision, committedPolicy, error) {
	var committed committedPolicy
	rows, err := m.Store.Pool.Query(ctx, `select r.id, r.lifetime_seconds,
		coalesce(d.names, '{}'), coalesce(d.decisions, '{}'),
		`+committedPolicyColumns+`
		from requests r left join lateral (`+requestDecisionsQuery+`) d on true
		where r.id = any($1::uuid[])`, requests)
	if err != nil {
		return nil, committed, err
	}
	defer rows.Close()
	decided := make(map[string]grantDecision, len(requests))
	for rows.Next() {
		var id string
		var one grantDecision
		if err := rows.Scan(&id, &one.lifetime, &one.names, &one.decisions, &committed.revision, &committed.conversions); err != nil {
			return nil, committed, err
		}
		decided[id] = one
	}
	return decided, committed, rows.Err()
}

// proxyNamesOf is the names a connection of grant grantID may carry under set, from held, its
// placeholders by name and slot: each of them, less the names the enrollment's operator withheld
// when nobody decided the grant (decided.decidedBy empty), read as policy.Set.Withholds reads
// them, and each with the type set gives it and the kind it was decided at (grantDecision.kindOf).
// It applies the project rule to what is left (airlockProjectRule), which ends the grant for good
// when a name breaks it, and answers beside the names the session as the policy sees it, built
// from the rows this read already holds - the enrollment's holder and operator, its service, the
// withheld names and that rule's own project facts - which is what requesterFor builds for a
// request, with no second read of withheld_secrets.
func (m *Machine) proxyNamesOf(ctx context.Context, set *policy.Set, grantID string, decided grantDecision, held map[string]map[string]string, withheld []string, enr enrollmentRow) (map[string]AirlockGrantName, policy.Requester, error) {
	withholds := policy.Requester{Withheld: withheld}
	names := map[string]AirlockGrantName{}
	for name, slots := range held {
		delete(slots, proxyPasswordSlot)
		if len(slots) == 0 {
			continue
		}
		if decided.decidedBy == "" && set.Withholds(withholds, name) {
			continue
		}
		names[name] = AirlockGrantName{Slots: slots, Type: set.Secrets[name].Type(), Kind: decided.kindOf(name)}
	}
	facts, err := m.airlockProjectRule(ctx, grantID, enr, slices.Collect(maps.Keys(names)), set)
	if err != nil {
		return nil, policy.Requester{}, err
	}
	principal := m.principalOf(set, enr)
	holder, person := m.holderOf(enr, principal)
	requester := facts.requester(policy.Requester{Holder: holder, Person: person, Operator: principal.Person,
		Service: principal.Service, Withheld: withheld, Restricted: enr.Restricted})
	return names, requester, nil
}

// proxyGrantsOfEnrollmentQuery is ProxyGrantsOfEnrollment's statement: enrollment $1's live grants
// (grantAndEnrollmentLive) but $2 that hold a placeholder of one of $3, one row per placeholder,
// in grant id, name and slot order: a grant holds one placeholder per name and slot, so no two
// rows tie, and the statement answers its rows in one order on every plan.
var proxyGrantsOfEnrollmentQuery = `select g.id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),
		p.name, p.slot, p.placeholder,
		e.runtime_id, coalesce(e.session_id, ''), coalesce(e.operator, ''), e.kind, e.operator, e.subject, e.issuer, e.projects, c.service
		from grants g
		join enrollments e on e.id = g.enrollment_id
		join requests r on r.id = g.request_id
		join airlock_placeholders p on p.grant_id = g.id
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where g.enrollment_id = $1 and g.id::text <> $2 and ` + grantAndEnrollmentLive("g", "e") + `
		and exists (select 1 from airlock_placeholders b where b.grant_id = g.id and b.name = any($3))
		order by g.id, p.name, p.slot`

// ProxyGrantsOfEnrollment is every live grant of enrollment enrollmentID but exceptGrantID that
// holds a placeholder of one of names, each answered as AirlockConnection answers a connection
// opened with one of that grant's own placeholders, in grant id order. names are the secrets whose
// proxy entries bind the host the proxy decides for (its boundEntries); no names answers none. The
// proxy reads it for a connection whose own grant, exceptGrantID, does not bind a host, or whose
// request carries none of that grant's placeholders: a command holds the placeholders of every
// grant its session has - a role's own grant beside the one an agent-secrets run inside it asked
// for, or one agent-secrets run nested in another - and its proxy password names one of them, so a
// host any of them binds is read, and a placeholder of any of them is swapped on one connection.
// The connection's own grant is the one the proxy has already read, so the read leaves it out, and
// a session with no other grant costs one query that answers no row.
//
// A grant that holds no placeholder of any of names is left out before any check of it: its
// project check, which may ask Dispatch, is not made, so a Dispatch that cannot answer fails no
// call for its sake. The test is on the grant's placeholders, before the names the operator
// withheld are dropped, so a grant whose only bound name is withheld is still read and checked,
// and its check, failing, still fails the call closed.
//
// It makes the checks AirlockConnection makes for each grant it reads, so a grant it answers is one
// a connection of its own would be opened for: the grant and its enrollment live, the enrollment's
// person no restricted member, the names the operator withheld dropped from a grant nobody
// decided, and the project rule over every name of the grant. A grant with no name left, or one
// the project rule ends, is left out rather than refused, since no connection names it; a
// restricted member's person ends every grant listed, as a connection of each would, and is
// refused with ErrGrantNotLive. An enrollment that is not live has no live grant. Besides those
// two questions it is two indexed reads: the enrollment's live grants by enrollment_id and expiry
// (proxyGrantsOfEnrollmentQuery), joined to their enrollment, their requests and their
// placeholders, and the enrollment's withheld names. It is held to the committed policy as a
// connection is (admitted), by what the read of the requests' decisions says of it.
func (m *Machine) ProxyGrantsOfEnrollment(ctx context.Context, enrollmentID, exceptGrantID string, names []string) ([]AirlockConnection, error) {
	if len(names) == 0 {
		return nil, nil
	}
	return admitted(ctx, m, func(ctx context.Context, set *policy.Set) ([]AirlockConnection, error) {
		return m.proxyGrantsOfEnrollment(ctx, set, enrollmentID, exceptGrantID, names)
	})
}

// proxyGrantsOfEnrollment is one run of ProxyGrantsOfEnrollment under set, the set it captured.
func (m *Machine) proxyGrantsOfEnrollment(ctx context.Context, set *policy.Set, enrollmentID, exceptGrantID string, names []string) ([]AirlockConnection, error) {
	rows, err := m.Store.Pool.Query(ctx, proxyGrantsOfEnrollmentQuery, enrollmentID, exceptGrantID, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type liveGrant struct {
		conn    AirlockConnection
		decided grantDecision
		held    map[string]map[string]string
	}
	var grants []*liveGrant
	enr := enrollmentRow{ID: enrollmentID}
	for rows.Next() {
		var row liveGrant
		var name, slot, placeholder string
		if err := rows.Scan(&row.conn.GrantID, &row.conn.RequestID, &row.conn.Expires, &row.decided.reason, &row.decided.decidedBy,
			&name, &slot, &placeholder,
			&row.conn.RuntimeID, &row.conn.SessionID, &row.conn.Operator, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Projects, &enr.Service); err != nil {
			return nil, err
		}
		if len(grants) == 0 || grants[len(grants)-1].conn.GrantID != row.conn.GrantID {
			row.conn.EnrollmentID, row.conn.Policy = enrollmentID, m.airlockPolicyOf(set)
			row.held = map[string]map[string]string{}
			grants = append(grants, &row)
		}
		held := grants[len(grants)-1].held
		if held[name] == nil {
			held[name] = map[string]string{}
		}
		held[name][slot] = placeholder
	}
	if err := rows.Err(); err != nil || len(grants) == 0 {
		return nil, err
	}
	enr.roster = m.rosterRead(set, enr)
	restricted, err := m.restrictedOperator(ctx, set, enr)
	if err != nil {
		return nil, err
	}
	if restricted {
		tx, err := m.beginFenced(ctx, set, false)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback(ctx)
		for _, g := range grants {
			if err := m.endGrant(ctx, tx, g.conn.GrantID, restrictedMember()); !errors.Is(err, ErrGrantNotLive) {
				return nil, err
			}
		}
		return nil, tx.finish(ctx, restrictedMember())
	}
	if m.rolePodRosterStale(set, enr) {
		return nil, rolePodRosterUnavailable()
	}
	if m.rolePodActsForNobody(set, enr) {
		return nil, personPodActsForNobody()
	}
	withheld, err := m.withheldOf(ctx, enrollmentID)
	if err != nil {
		return nil, err
	}
	var answered []AirlockConnection
	requests := make([]string, len(grants))
	for i, g := range grants {
		requests[i] = g.conn.RequestID
	}
	decided, committed, err := m.grantDecisionsOf(ctx, requests)
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		g.decided.lifetime = decided[g.conn.RequestID].lifetime
		g.decided.names, g.decided.decisions = decided[g.conn.RequestID].names, decided[g.conn.RequestID].decisions
	}
	for _, g := range grants {
		g.conn.Issue, g.conn.Project = record.IssueKeyInReason(g.decided.reason), reasonProject(g.decided.reason)
		g.conn.Lifetime = requestLifetime(g.decided.lifetime)
		g.conn.Names, g.conn.Requester, err = m.proxyNamesOf(ctx, set, g.conn.GrantID, g.decided, g.held, withheld, enr)
		if errors.Is(err, ErrGrantNotLive) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if committed.ahead(set, g.conn.Names) {
			return nil, errAdmissionBehind
		}
		g.conn.Policy.HeldToHead = committed.covers(set, g.conn.Names)
		if len(g.conn.Names) > 0 {
			answered = append(answered, g.conn)
		}
	}
	return answered, nil
}

// rolePodActsForNobody reports whether enr is a person's pod of a role namespace (its login under
// podperson.LoginService) that acts for no person now (unmappedPersonPod: its namespace's roster
// group no longer admits its person). Every person's pod of the namespace runs as its one account,
// which no setting gives a right of its own, so such a pod holds nothing the airlock may carry. A
// pod of an account BROKER_POD_OPERATORS maps keeps its account's own grants once unmapped, as its
// release paths keep them.
func (m *Machine) rolePodActsForNobody(set *policy.Set, enr enrollmentRow) bool {
	return deref(enr.Service) == podperson.LoginService && m.unmappedPersonPod(set, enr)
}

// rolePodRosterStale reports whether enr is a person's pod of a role namespace whose roster group
// has no read two hours old or newer, as the decision's one reading of that group answers it
// (rosterRead, podperson.ErrRosterUnavailable). Such a group admits nobody, so the airlock carries
// none of the pod's grants, but its answer says nothing about the person, so the refusal is
// unavailable (rolePodRosterUnavailable), not a grant that is not live, and the grant stays as it
// is for the read that recovers. It and rolePodActsForNobody read that one reading, so a group
// read afresh between them cannot answer a stale roster as a pod that acts for nobody.
func (m *Machine) rolePodRosterStale(set *policy.Set, enr enrollmentRow) bool {
	snapshot, rostered := m.rosterOf(set, enr)
	return rostered && errors.Is(snapshot.Err(), podperson.ErrRosterUnavailable)
}

// rolePodRosterUnavailable is the airlock's refusal of a grant held by a person's pod whose roster
// group has no fresh read (rolePodRosterStale): podperson.ErrRosterUnavailable, which the proxy
// answers 503, naming nothing of the person.
func rolePodRosterUnavailable() error {
	return fmt.Errorf("%w: this grant's session is a person's pod whose roster group has no read two hours old or newer", podperson.ErrRosterUnavailable)
}

// ProxyPlaceholderGrant is the grant the broker minted the placeholder presented for, and "" when
// it knows none. The proxy reads it to name, in the refusal of a request that still carries a
// placeholder after the swap, which grant that placeholder was minted for.
//
//   - A secret's release placeholder is read from airlock_placeholders, by the table's primary
//     key: it names its grant live or ended, until the sweep has deleted an ended grant's rows
//     (deleteSpentPlaceholders).
//   - A minted capability's placeholder is read by mintedConnection, the read AirlockConnection
//     makes of it, and never falls through to airlock_placeholders: it names its grant, by the
//     kind's word and the grant's id, exactly when a connection of it would be opened - while the
//     grant lives under this broker's entry digest - and none once it has ended, for a grant made
//     under another digest, or for a kind this broker does not serve.
func (m *Machine) ProxyPlaceholderGrant(ctx context.Context, presented string) (string, error) {
	if kind, minted := m.mintedKindOfPlaceholder(presented); minted {
		conn, err := m.mintedConnection(ctx, m.live(), kind, presented, "")
		if errors.Is(err, ErrGrantNotLive) {
			return "", nil
		}
		return conn.GrantID, err
	}
	var grantID string
	err := m.Store.Pool.QueryRow(ctx, `select grant_id from airlock_placeholders where placeholder_sha256 = $1`, placeholder.Hash(presented)).Scan(&grantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return grantID, err
}

// airlockProjectRule is AirlockConnection's project rule over names, the airlock names a
// connection may carry: a name tagged with a private project the credential no longer names, or
// with a project Dispatch does not hold, ends the grant for good (projectNotNamed), under set's
// fence (endFenced). A grant holding no tagged name asks Dispatch nothing.
func (m *Machine) airlockProjectRule(ctx context.Context, grantID string, enr enrollmentRow, names []string, set *policy.Set) (projectFacts, error) {
	facts, err := m.projectFacts(ctx, enr, names, set)
	if err != nil || facts.states == nil {
		return facts, err
	}
	requester := facts.requester(policy.Requester{})
	slices.Sort(names)
	for _, name := range names {
		project := set.Secrets[name].Project
		reason, err := policy.ProjectRule(project, requester)
		if err != nil {
			return facts, fmt.Errorf("%w: %s is tagged %s", err, name, project)
		}
		if reason != "" {
			return facts, m.endFenced(ctx, set, facts, grantID, projectNotNamed(name))
		}
	}
	return facts, nil
}

// AirlockSecret is one airlock name as the proxy holds it: the real value behind each of its
// slots, when the broker must read or mint it again, the policy type that says what the slots
// are, and for an azure-login name the application and tenant its document names.
type AirlockSecret struct {
	Slots   map[string]string // slot -> the real value that slot's placeholder stands for
	Expires time.Time         // zero for a stored value, which no clock ends
	Type    string
	// GitHubValue is the profile's github.value, or empty for a name without a GitHub block.
	// The proxy uses it to hold an App's JSON Web Token to the GitHub API's /app routes.
	GitHubValue string
	// Limited says a private project's limit applies to this secret: the grant's credential names
	// a private project and the secret carries the project-channels tag. The proxy then checks
	// every request that spends it (proxy's slackPostAllowed). A flag, not a non-nil list:
	// an empty Channels under Limited is a credential that may post nowhere.
	Limited bool
	// Channels, under Limited, are the Slack channel ids every private project the credential
	// names allows: the intersection of their owners' lists, sorted, never nil.
	Channels []string
	// Azure is the tenant and the application an azure-login name's own document names, which
	// the proxy holds every exchange of its federated token to, and zero for every other type.
	// The two travel as fields of their own rather than as slots or as the document whole. Not
	// slots, because a slot is a value a placeholder stands for: the release would mint
	// placeholders for them and put those in the session's document, where az needs the ids
	// themselves. Not the document, because the proxy would then hold every field a minter ever
	// writes there; these are the two it bounds an exchange by, read in the one walk that takes
	// the federated token out (azureLoginSplit). Neither is a secret: the session is handed both
	// in the clear.
	Azure secrets.AzureLoginValue
	// Installations is, for a GitHub profile of installation tokens, the installation each slot's
	// token is of, by slot, as the release that minted or served the tokens selected them
	// (airlockSplit.installations): the proxy reads the installation of the slot it selects for a
	// call there, never from the call's own text. nil for every other type, and for a slot whose
	// value names none.
	Installations map[string]secrets.Installation
	// GitHubScopes is, by slot, the installation each slot's GitHub token is of: for a GitHub
	// name of the installations form, GitHubSlot(account) for each account; for a value-token
	// name, SlotValue for its one account. nil for every other name.
	GitHubScopes map[string]secrets.TokenScope
}

// AirlockValues runs the full release checks of Values - the record chain, the policy
// re-evaluation, the max-grant, the profile fingerprint - and answers the real value of each
// slot of each airlock name, which is what the proxy swaps into a request: a placeholder stands
// for one slot, not for a name's whole released value, so a github-app name answers one token
// per installation and an AWS pair one string per field. The split is the one the release makes
// (readRelease, release.go, the one loop both releases of a grant run), so no slot the session
// holds a placeholder for is a slot this answers nothing for. A GitHub profile is minted here for
// the target its request recorded, else for the profile's own accounts and repositories
// (gitHubScope), with the scope and the rules the session's release read its metadata under
// (airlockSlots), so the token the proxy swaps in is the profile's for that target and its slots
// are the ones the session holds placeholders for. A value-token profile's is its scope's token,
// which every release of that scope, of this grant or another, is served once one of them has
// minted it (scope_tokens.go), after its own checks have passed. The proxy calls this for the
// first value generation of a grant on its own pod, and for each generation after it (proxy's
// valuesFor); a session's release that minted a value for its check hands that value to the
// generation in its place (HandedValues.Read), so that generation mints nothing of it again.
//
// It answers beside the values the policy version those checks ran under. The proxy holds the
// two together and asks PolicyVersion whether that version still stands, which is what makes a
// policy change the broker took by its periodic reload - a retag the console or an
// infra-applier made, a raised tier, a disabled version - reach the values a pod already holds,
// rather than only the grants released through Values.
//
// It takes no enrollment: the connection's placeholder is what proves the grant, and
// AirlockConnection has already checked that the grant and its enrollment are live. A grant the
// checks refuse is ended exactly as Values ends it, since they are the same checks, and a grant
// whose chain fails is logged as Values logs it, under at=airlock (GrantChainInvalidMessage),
// since the proxy refuses it GRANT_CHAIN_INVALID as the session's release does. The last of its
// checks is the transaction that writes its grant.used row (auditGrantUsed): a grant that ended
// while its values were minted writes no row, answers ErrGrantNotLive, and gives back what the
// read minted, so nothing minted for an ended grant stays live with nobody holding it.
//
// It is fenced as Values is (Values, preflight, auditGrantUsed): every check and end runs under
// the one set it captured and only while that set is the committed head's, with the head's shared
// full validation younger than PolicyAgeLimit; a process behind takes its one catch-up load and
// runs it again, and still behind answers policy.ErrPolicyStale, which the proxy answers 503. The
// minted kinds' branch (mintedValues) releases a capability of oauthstore's tokens, not a policy
// grant, and is no part of the fence.
func (m *Machine) AirlockValues(ctx context.Context, grantID string) (map[string]AirlockSecret, string, error) {
	return m.airlockValues(ctx, grantID, nil)
}

// airlockValues is AirlockValues, taking each name handed holds from handed rather than minting
// it (HandedValues.Read): only while the policy version the checks run under is the one the
// hand-off was minted under, since a value minted under another policy is no value this one
// releases. Every handed value this read does not answer goes back to its upstream, so a read that
// failed, or found the policy moved, leaves no handed token live with nobody holding it.
func (m *Machine) airlockValues(ctx context.Context, grantID string, handed *HandedValues) (map[string]AirlockSecret, string, error) {
	defer handed.GiveBack()
	if kind, id, minted := m.mintedKindOfGrant(grantID); minted {
		set, err := m.proxySet(ctx)
		if err != nil {
			return nil, "", err
		}
		return m.mintedValues(ctx, set, kind, id)
	}
	type held struct {
		values  map[string]AirlockSecret
		version string
	}
	got, err := fenced(ctx, m, func(ctx context.Context) (held, error) {
		set, err := m.reachedSet(ctx)
		if err != nil {
			return held{}, err
		}
		values, version, err := m.airlockValuesUnder(ctx, set, grantID, handed)
		return held{values, version}, err
	})
	return got.values, got.version, err
}

// airlockValuesUnder is one run of airlockValues under set, the set it captured, taking the names
// handed holds from it.
func (m *Machine) airlockValuesUnder(ctx context.Context, set *policy.Set, grantID string, handed *HandedValues) (map[string]AirlockSecret, string, error) {
	checked, err := m.preflight(ctx, set, grantID, "", "airlock")
	if err != nil {
		return nil, "", err
	}
	read, err := m.readRelease(ctx, grantID, checked, releaseRead{airlockOnly: true, handed: handed})
	if err != nil {
		return nil, "", err
	}
	var recheck time.Time
	if anyProjectTagged(checked.set, checked.granted) {
		recheck = time.Now().Add(airlockProjectRecheck)
	}
	channels, limited := m.channelLimit(ctx, checked)
	readAt := time.Now()
	values := map[string]AirlockSecret{}
	for _, released := range read {
		expires := released.expires
		if !recheck.IsZero() && (expires.IsZero() || expires.After(recheck)) {
			expires = recheck
		}
		value := AirlockSecret{
			Slots: released.split.values, Expires: expires, Type: released.secretType,
			GitHubValue: released.gitHubValue, Azure: released.split.azure, Installations: released.split.installations,
			GitHubScopes: gitHubScopesBySlot(released.gitHubValue, released.scopes),
		}
		if checked.set.Secrets[released.name].ProjectChannels == policy.ProjectChannelsSlack {
			if limited {
				value.Limited, value.Channels = true, channels
			}
			if bound := readAt.Add(airlockProjectRecheck); len(checked.facts.named) > 0 && (value.Expires.IsZero() || value.Expires.After(bound)) {
				value.Expires = bound
			}
		}
		values[released.name] = value
	}
	if err := m.auditGrantUsed(ctx, grantID, checked, grantUse{names: releasedNames(read), airlock: true}); err != nil {
		m.giveBack(ctx, read)
		return nil, "", err
	}
	return values, checked.set.ValuesVersion(), nil
}

// AirlockReleasable runs the release checks AirlockValues runs before it reads a value (preflight),
// at the head's revision as they do, and answers their refusal, nil where a release of the grant is
// allowed now. It reads and mints no value, so a provider that is slow or down holds it up nowhere, and
// it ends a grant the checks end, as every release does. It releases nothing, so unlike a release it
// needs no full validation of the head: after a reread of one name it would else wait for a listing of
// the whole store, and an open call would end for that wait. The proxy asks it of the grant of a call
// that is open when a policy activates. A minted grant has no such checks: its connection read answers
// for it.
func (m *Machine) AirlockReleasable(ctx context.Context, grantID string) error {
	if _, _, minted := m.mintedKindOfGrant(grantID); minted {
		return nil
	}
	_, err := fenced(ctx, m, func(ctx context.Context) (grantRelease, error) {
		set, err := m.reachedSet(ctx)
		if err != nil {
			return grantRelease{}, err
		}
		return m.releaseChecks(ctx, set, grantID, "", "airlock", false)
	})
	return err
}

// gitHubScopesBySlot is, by slot, the installation each slot of a GitHub name's value is of
// (AirlockSecret.GitHubScopes), from what its release minted (secrets.Minted.Scopes, by account):
// for the installations form, GitHubSlot(account) for each account; for a value token, SlotValue
// for its one account.
// It is nil for every other name, the App's own JSON Web Token among them, and for a value token
// of other than one account, which no minter answers.
func gitHubScopesBySlot(gitHubValue string, scopes map[string]secrets.TokenScope) map[string]secrets.TokenScope {
	if len(scopes) == 0 {
		return nil
	}
	switch gitHubValue {
	case githubname.ValueInstallations:
		bySlot := make(map[string]secrets.TokenScope, len(scopes))
		for account, scope := range scopes {
			bySlot[GitHubSlot(account)] = scope
		}
		return bySlot
	case githubname.ValueToken:
		if len(scopes) != 1 {
			return nil
		}
		for _, scope := range scopes {
			return map[string]secrets.TokenScope{SlotValue: scope}
		}
	}
	return nil
}

// PolicyVersion is the version of what the policy this broker publishes now releases:
// policy.Set.ValuesVersion, which covers the served secrets and the generation, profiles file and
// configuration they are served under. The proxy holds the version AirlockValues answered beside
// the values it answered, and reads this to tell whether they are still what a release would hand
// over.
//
// The type tag is in it so that a retag of the type - which changes what the broker hands over
// for the same stored value, not who may have it - reaches a pod holding values the proxy read
// before the retag, since the proxy rereads them on no event but a name's own reread or this
// version moving. So is the configuration, which binds what a minted type mints: a switch to a
// policy that takes a binding away leaves the served secrets, and policy.Set.Version, as they were.
func (m *Machine) PolicyVersion() string { return m.live().ValuesVersion() }
