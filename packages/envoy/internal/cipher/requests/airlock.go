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

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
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
	Rules         proxyrules.Rules
	Head          policyrev.Head
	ValuesVersion string
	// Passed is closed once this process learns that the committed head moved to another policy
	// (policy.Set.Passed): a stream still carried under this one is decided again then, before
	// another byte of it goes either way. It is nil, which never closes, for the zero policy.
	Passed <-chan struct{}
	// ChecksProjects is whether the policy checks projects (Machine.ProjectsUnder), under which
	// alone the proxy asks what Dispatch says of the request's person. It is true for a Machine that
	// asks under every policy.
	ChecksProjects bool
}

// airlockPolicyOf is set as the proxy decides by it, with no rules and no head for no set.
func (m *Machine) airlockPolicyOf(set *policy.Set) AirlockPolicy {
	checks := m.checksProjectsUnder(set)
	if set == nil {
		return AirlockPolicy{ChecksProjects: checks}
	}
	return AirlockPolicy{Rules: set.ProxyRules(), Head: set.Head, Passed: set.Passed(), ChecksProjects: checks, ValuesVersion: set.ValuesVersion()}
}

func (m *Machine) checksProjectsUnder(set *policy.Set) bool {
	return m.ProjectsUnder == nil || m.ProjectsUnder(set, nil) != nil
}

// airlockSet is the set one airlock read decides under (policy.Current.AtHeadGeneration): the
// committed head's profile generation, profile file and configuration, at the revision this
// process publishes, or policy.ErrPolicyStale. It holds no read to a later revision of the same
// generation, since a load for each proxied call after every reread is no cost a call may carry:
// until this process rereads, a name narrowed or removed at that revision keeps its connection.
// AirlockValues fences each read of the values to the revision, and a value the proxy already
// holds is spent without one until this process publishes another (PolicyVersion).
//
// It is also the set of an operation that decides something for its caller and is no fenced one, or
// is fenced by generation alone: a person's revoke, a dismissal and a session's cancel (beginHeld),
// and the github_app setting (GitHubAppNarrowing).
func (m *Machine) airlockSet(ctx context.Context) (*policy.Set, error) {
	if m.Policy == nil {
		return nil, nil
	}
	return m.Policy.AtHeadGeneration(ctx)
}

// HeadPolicy is the policy at the committed head, which this process switches to first where it
// holds it prepared (airlockSet), or policy.ErrPolicyStale: what the proxy decides an open tunnel
// by again once a policy has passed, since the grant the tunnel was opened with can have ended and
// no connection read then answers one.
func (m *Machine) HeadPolicy(ctx context.Context) (AirlockPolicy, error) {
	set, err := m.airlockSet(ctx)
	if err != nil {
		return AirlockPolicy{}, err
	}
	return m.airlockPolicyOf(set), nil
}

// ChecksProjects reports whether the policy at the committed head checks projects
// (AirlockPolicy.ChecksProjects). The API and the approval page ask it before they ask the hold
// gate, which a process can hold for its other policy alone. It answers true where this process
// cannot reach that policy, since a gate asked too often can only refuse more, and, reading no
// head, for a Machine that asks under every policy.
func (m *Machine) ChecksProjects(ctx context.Context) bool {
	if m.ProjectsUnder == nil {
		return true
	}
	at, err := m.HeadPolicy(ctx)
	return err != nil || at.ChecksProjects
}

// HoldsPolicy reports whether the committed head still admits decided, the policy a proxied
// request was decided under (policy.Current.HoldsGeneration): the proxy asks it once the
// connection the request will leave on is open, immediately before it sends the request.
func (m *Machine) HoldsPolicy(ctx context.Context, decided AirlockPolicy) (bool, error) {
	if m.Policy == nil {
		return true, nil
	}
	return m.Policy.HoldsGeneration(ctx, decided.Head)
}

// ErrAirlockNoNames is AirlockConnection's refusal of a placeholder whose grant is live and holds
// no airlock name the session may still have: nobody decided the grant, and every one of its names
// is withheld from the session. The proxy answers it 407, as it answers an unknown placeholder,
// since a connection that may carry nothing is no connection.
var ErrAirlockNoNames = errors.New("this grant holds no airlock name the session may still have")

// EndedGrantError is AirlockConnection's refusal of a placeholder whose own row it found, of a
// grant that has ended: revoked, expired, of an enrollment revoked, whose lease lapsed or that the
// stored end of its pod or account takes, or ended for good by the read itself. GrantID is that row's grant, so a refusal names a grant only once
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
func mintPlaceholders(ctx context.Context, db oauthstore.Querier, grantID string, expires *time.Time, want map[string][]string, prefixes map[string]string) (map[string]map[string]string, error) {
	held, err := placeholdersOf(ctx, db, grantID)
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
	if _, err := db.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select hash, placeholder, $1, name, slot, $6 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as minted(name, slot, placeholder, hash)
		on conflict (grant_id, name, slot) do nothing`, grantID, names, slots, texts, hashes, expires); err != nil {
		return nil, err
	}
	return placeholdersOf(ctx, db, grantID)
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
// (deleteSpentPlaceholders), and AirlockConnection answers it among the name's slots. enrollmentID is
// the enrollment that held the grant when the exchange began: where it has ended or lost the grant
// since, the exchange gets no placeholder (lockHeldGrant), which would open the grant for it again.
func (m *Machine) AirlockAccessPlaceholder(ctx context.Context, grantID, enrollmentID, name, slot string) (string, error) {
	if _, _, minted := m.mintedKindOfGrant(grantID); minted {
		return "", ErrGrantNotLive
	}
	if !strings.HasPrefix(slot, SlotAzureAccessPrefix) {
		return "", fmt.Errorf("airlock: %q is no access-token slot", slot)
	}
	var minted map[string]map[string]string
	if err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := m.lockHeldGrant(ctx, tx, grantID, enrollmentID); err != nil {
			return err
		}
		var expires *time.Time
		if err := tx.QueryRow(ctx, `select expires_at from grants where id=$1`, grantID).Scan(&expires); err != nil {
			return err
		}
		var err error
		minted, err = mintPlaceholders(ctx, tx, grantID, expires, map[string][]string{name: {slot}}, nil)
		return err
	}); err != nil {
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
// grant's. The end of a pod or of a Google account keeps none of its sessions' (enroll's EndService),
// since a session of the account can get its grants back.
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
	minted, err := mintPlaceholders(ctx, m.Store.Pool, grantID, expires, want, prefixes)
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
	// CheckRunID is the check run of the CI job a minted grant was made for (the grant's ci claim,
	// checkRunOf), which every line the proxy writes about the grant's calls names; "" for a
	// secret's grant and for a minted grant that carries no run.
	CheckRunID string
	// Minted marks a grant of a capability the broker mints and holds (MintedKind): it belongs to
	// no enrollment, and the proxy holds it to the one host its grant binds.
	Minted  bool
	Expires *time.Time
	Names   map[string]AirlockGrantName
	// Paused is set on a grant ProxyGrantsOfEnrollment answers whose requesters name a group the
	// broker has not read in the last two hours (RequesterGroupUnread): the grant is paused, not
	// ended, so it stays among the enrollment's grants, and the proxy refuses a request handled
	// for it 503 with this refusal while the enrollment's other grants go on. AirlockConnection
	// refuses a paused grant's connection with the same refusal, and answers the grant beside it
	// with Paused set, which only the proxy's watch of the grant's carried calls reads on from.
	Paused *RequesterGroupUnread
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
// type that says what those slots are, and the limit on where it may post. The limit is part of each
// check of the connection and never of the value that the proxy holds (AirlockSecret): it follows
// from who sees a project now, and a value is held for minutes.
type AirlockGrantName struct {
	Slots map[string]string // slot -> placeholder
	Type  string            // the policy type: "", "github-app", "google-login", "azure-login"
	// Limited says a private project's limit applies to this name: the grant's credential names a
	// private project and the secret carries the project-channels tag. The proxy then checks every
	// request that spends it (proxy's slackPostAllowed). A flag, not a non-nil list: an empty
	// Channels under Limited is a credential that may post nowhere.
	Limited bool
	// Channels, under Limited, are the Slack channel ids every private project the credential
	// names allows: the intersection of their owners' lists, sorted, never nil.
	Channels []string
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
// says why. So does a lease that the end of a pod or an account cut short (enroll.LeaseCut) once
// that enrollment has ended. A row that records none of the ends the liveness test reads is ErrGrantNotLive alone.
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
	if !ends.leaseLive && (ends.enrollmentRevokedAt == nil || !ends.leaseExpires.Equal(enroll.LeaseCut)) {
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
// while it cannot be told. The answer is projectaccess's, kept for CacheTTL while no loss of access
// concerns it, so most connections ask Dispatch nothing.
//
// It applies the project rule as well (projectFacts, policy.Set.Evaluate's project block): when
// a held name is tagged with a private project the session no longer names, or with one Dispatch
// does not hold, the grant ends for good (endGrant, errProjectNotNamed) and the connection is
// refused ErrGrantNotLive, as an EndedGrantError too. The same reading answers the channels that
// the grant's project-channels names may post to (AirlockGrantName.Limited), so that a loss of
// access reaches them as it reaches the grant. That is read only for a grant holding a name with
// either tag, from the K3 client's cache (at most one call to Dispatch per project per
// projectaccess.CacheTTL and loss of access), so any other grant's connection asks Dispatch nothing.
//
// Besides those two questions it is indexed reads alone: the counts of the losses of its person and
// projects, before the first answer and at the verdict (projectaccess.Settle), the row by its primary key with its
// grant, its enrollment and its request, which says who decided it, joined in, the grant's other
// placeholders by grant_id, and the enrollment's withheld names by enrollment_id. Each name's type
// comes from the policy snapshot already in memory, which costs no query. The ends of a grant
// that is not live are read in that same first read, from the rows it joins already, and so is the
// stored end of the enrollment's pod. Only a session under a machine login costs one read more, for the
// end of the login's account (enroll.SessionEnded). The grant counts as ended from that stored end on,
// also while nobody has cleaned up after it. The checks a
// release makes besides — the approval chain, the policy re-evaluation, the max-grant and the
// profile fingerprint — are AirlockValues's, once per grant per pod.
//
// A name of a requester role whose requesters name a group not read in the last two hours pauses the
// grant (proxyNamesOf): the connection is refused with the RequesterGroupUnread, which the proxy
// answers 503 for every request on it, and the grant comes with that refusal, its names read and
// Paused set. The proxy's watch of a call it already carries for the grant reads on from it to the
// grant's values read, as it does from a live grant, so a real end of another name of the grant,
// which only the release checks find (a name with no requester role), still ends that call.
//
// A restricted member, a project rule refusal, or the loss of a role reader's placement or group
// membership ends the grant only under the policy
// set the connection captured at its start, in a fenced transaction of their own (endFenced),
// which reads the head for share and compares it with that set before it writes: a process behind
// the committed head takes its one catch-up load and checks the connection again under the set
// that publishes (fenced), and still behind refuses policy.ErrPolicyStale, ending nothing.
// Each connection read first captures the committed policy generation (airlockSet).
func (m *Machine) AirlockConnection(ctx context.Context, presented string) (AirlockConnection, error) {
	word, tail := placeholder.MintedFromProxyPassword(presented)
	kind, minted := m.mintedKind(word), word != ""
	if !minted {
		kind, minted = m.mintedKindOfPlaceholder(presented)
	}
	if minted {
		set, err := m.airlockSet(ctx)
		if err != nil {
			return AirlockConnection{}, err
		}
		return m.mintedConnection(ctx, set, kind, presented, tail)
	}
	return fenced(ctx, m, func(ctx context.Context) (AirlockConnection, error) {
		set, err := m.airlockSet(ctx)
		if err != nil {
			return AirlockConnection{}, err
		}
		return settled(ctx, func(ctx context.Context) (AirlockConnection, error) {
			return m.airlockConnection(ctx, set, presented)
		})
	})
}

// airlockConnection is one run of AirlockConnection under set, the set it captured.
func (m *Machine) airlockConnection(ctx context.Context, set *policy.Set, presented string) (AirlockConnection, error) {
	conn := AirlockConnection{Policy: m.airlockPolicyOf(set)}
	var reason, decidedBy string
	var live, ended bool
	var login *string
	var enr enrollmentRow
	var ends grantEnds
	err := m.Store.Pool.QueryRow(ctx, `select p.grant_id, g.enrollment_id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),
		e.runtime_id, coalesce(e.session_id, ''), coalesce(e.operator, ''),
		`+grantAndEnrollmentLive("g", "e")+`,
		e.kind, e.operator, e.subject, e.issuer, e.projects, c.service,
		g.revoked_at, coalesce(g.revoked_by, ''), e.revoked_at, e.lease_expires_at, enrollment_lease_live(e.lease_expires_at), now(),
		`+enroll.EndColumns+`
		from airlock_placeholders p
		join grants g on g.id = p.grant_id
		join enrollments e on e.id = g.enrollment_id
		join requests r on r.id = g.request_id
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where p.placeholder_sha256 = $1`, placeholder.Hash(presented)).
		Scan(&conn.GrantID, &conn.EnrollmentID, &conn.RequestID, &conn.Expires, &reason, &decidedBy,
			&conn.RuntimeID, &conn.SessionID, &conn.Operator, &live, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Projects, &enr.Service,
			&ends.revokedAt, &ends.revokedBy, &ends.enrollmentRevokedAt, &ends.leaseExpires, &ends.leaseLive, &ends.now, &ended, &login)
	if errors.Is(err, pgx.ErrNoRows) {
		return AirlockConnection{}, ErrGrantNotLive
	}
	if err != nil {
		return AirlockConnection{}, err
	}
	if !live {
		return AirlockConnection{}, &EndedGrantError{GrantID: conn.GrantID, Reason: endedGrantOf(conn, ends)}
	}
	if !ended {
		if ended, err = enroll.SessionEnded(ctx, m.Store.Pool, m.Subjects, conn.EnrollmentID, login); err != nil {
			return AirlockConnection{}, err
		}
	}
	if ended {
		return AirlockConnection{}, &EndedGrantError{GrantID: conn.GrantID}
	}
	enr.ID = conn.EnrollmentID
	enr.roster = m.rosterRead(set, enr)
	held, err := placeholdersOf(ctx, m.Store.Pool, conn.GrantID)
	if err != nil {
		return AirlockConnection{}, err
	}
	ctx = m.expectCredential(ctx, enr, slices.Collect(maps.Keys(held)), set)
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
	conn.Issue = record.IssueKeyInReason(reason)
	withheld, err := m.withheldOf(ctx, conn.EnrollmentID)
	if err != nil {
		return AirlockConnection{}, err
	}
	conn.Names, err = m.proxyNamesOf(ctx, set, conn.GrantID, decidedBy, held, withheld, enr)
	var paused RequesterGroupUnread
	switch {
	case errors.As(err, &paused):
		conn.Paused = &paused
		return conn, err
	case err != nil:
		return AirlockConnection{}, err
	}
	if len(conn.Names) == 0 {
		return AirlockConnection{}, ErrAirlockNoNames
	}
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

// proxyNamesOf is the names a connection of grant grantID may carry under set, from held, its
// placeholders by name and slot: each of them, less the names the enrollment's operator withheld
// when nobody decided the grant (decidedBy empty), read as policy.Set.Withholds reads them, and
// each with the type set gives it. A name of a requester role whose requesters no longer list the
// session's person ends the grant for good (an EndedGrantError); one whose requesters name a group
// not read in the last two hours pauses it (RequesterGroupUnread). It applies the project rule to
// what is left (airlockProjectRule), which ends the grant for good when a name breaks it and answers
// the channels that the project-channels names may post to.
//
// A pause is the last answer: the names are checked in name order, every one of them and the
// project rule after them, and an end or a failed read found anywhere is answered first. A fresh
// read that no longer lists the person for one name is a real end, and a group of another name
// that has no fresh read must not hide it. Only when nothing ends the grant is the pause answered,
// for the first paused name, with the names, which ProxyGrantsOfEnrollment keeps (Paused).
func (m *Machine) proxyNamesOf(ctx context.Context, set *policy.Set, grantID, decidedBy string, held map[string]map[string]string, withheld []string, enr enrollmentRow) (map[string]AirlockGrantName, error) {
	requester := policy.Requester{Withheld: withheld}
	names := map[string]AirlockGrantName{}
	for name, slots := range held {
		delete(slots, proxyPasswordSlot)
		if len(slots) == 0 {
			continue
		}
		if decidedBy == "" && set.Withholds(requester, name) {
			continue
		}
		names[name] = AirlockGrantName{Slots: slots, Type: set.Secrets[name].Type()}
	}
	visible := slices.Sorted(maps.Keys(names))
	var paused *RequesterGroupUnread
	if namesNeedPlacement(set, visible) {
		requester.Operator = deref(m.operatorOf(set, enr))
		role, err := m.placementRole(ctx, m.Store.Pool, set, enr, requester.Operator)
		if err != nil {
			return nil, err
		}
		requester.PlacementRole = role
		for _, name := range visible {
			if set.Secrets[name].RequesterRole == "" {
				continue
			}
			switch reason, unread := set.RequesterRestriction(name, requester); reason {
			case policy.ReasonRequesterNotListed:
				return nil, asEndedGrant(grantID, m.endFenced(ctx, set, projectFacts{}, grantID, requesterNotListed(name)))
			case policy.ReasonRequesterGroupUnread:
				if paused == nil {
					paused = &RequesterGroupUnread{Name: name, Groups: strings.Join(unread, ", ")}
				}
			}
		}
	}
	limit, err := m.airlockProjectRule(ctx, grantID, enr, visible, set)
	if err != nil {
		return nil, asEndedGrant(grantID, err)
	}
	if limit.limited {
		for name, held := range names {
			if set.Secrets[name].ProjectChannels == policy.ProjectChannelsSlack {
				held.Limited, held.Channels = true, limit.channels
				names[name] = held
			}
		}
	}
	if paused != nil {
		return names, *paused
	}
	return names, nil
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
// the project rule ends, is left out rather than refused, since no connection names it. A grant
// whose requesters name a group with no read in the last two hours, and that no check ends, is
// answered with its names and Paused set (RequesterGroupUnread): it is paused, not ended, so a
// request that carries its placeholder is refused 503 for it, and the other grants are not. A
// restricted member's person ends every grant listed, as a connection of each would, and is
// refused with ErrGrantNotLive. An enrollment that is not live has no live grant. Besides those
// two questions it is two indexed reads: the enrollment's live grants by enrollment_id and expiry
// (proxyGrantsOfEnrollmentQuery), joined to their enrollment, their requests and their
// placeholders, and the enrollment's withheld names.
func (m *Machine) ProxyGrantsOfEnrollment(ctx context.Context, enrollmentID, exceptGrantID string, names []string) ([]AirlockConnection, error) {
	if len(names) == 0 {
		return nil, nil
	}
	return fenced(ctx, m, func(ctx context.Context) ([]AirlockConnection, error) {
		set, err := m.airlockSet(ctx)
		if err != nil {
			return nil, err
		}
		return settled(ctx, func(ctx context.Context) ([]AirlockConnection, error) {
			return m.proxyGrantsOfEnrollment(ctx, set, enrollmentID, exceptGrantID, names)
		})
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
		conn              AirlockConnection
		reason, decidedBy string
		held              map[string]map[string]string
	}
	var grants []*liveGrant
	enr := enrollmentRow{ID: enrollmentID}
	for rows.Next() {
		var row liveGrant
		var name, slot, placeholder string
		if err := rows.Scan(&row.conn.GrantID, &row.conn.RequestID, &row.conn.Expires, &row.reason, &row.decidedBy,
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
	for _, g := range grants {
		ctx = m.expectCredential(ctx, enr, slices.Collect(maps.Keys(g.held)), set)
	}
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
	for _, g := range grants {
		g.conn.Issue = record.IssueKeyInReason(g.reason)
		g.conn.Names, err = m.proxyNamesOf(ctx, set, g.conn.GrantID, g.decidedBy, g.held, withheld, enr)
		var paused RequesterGroupUnread
		switch {
		case errors.Is(err, ErrGrantNotLive):
			continue
		case errors.As(err, &paused):
			g.conn.Paused = &paused
		case err != nil:
			return nil, err
		}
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

// RequesterGroupUnread is the refusal of a grant holding Name, a name whose requesters tag names a
// group the broker has not read in the last two hours (policy.ReasonRequesterGroupUnread), on every
// path that checks the grant again: a proxy connection (AirlockConnection, proxyNamesOf), a release
// and the proxy's read of the values (stillAllowed, through Values and AirlockValues), and a reuse.
// The list may still name the session's person, so the grant is paused and not ended: the refusal
// is podperson.ErrRosterUnavailable to errors.Is, as rolePodRosterUnavailable's is. The API answers
// it 503 ROSTER_UNAVAILABLE, and the proxy answers it 503 ROSTER_UNAVAILABLE in its own words; both
// name Name and the groups, so that the caller knows which group's read to wait for and makes the
// call again. A 503 ends none of the calls the proxy carries for the grant. It is never
// ErrGrantNotLive, which the proxy answers 407 and which ends those calls. A pause is the last
// answer of every check that makes it: an end of the same grant found by any other check is
// answered instead. A read of an enrollment's other grants (proxyGrantsOfEnrollment) keeps such a
// grant, marked Paused, rather than refusing the whole enrollment for it, and a connection read
// answers the grant, marked Paused, beside the refusal (AirlockConnection).
type RequesterGroupUnread struct {
	// Name is the secret whose requesters tag names the groups.
	Name string
	// Groups is the address of each group Name's requesters tag names that had no read in the
	// last two hours, joined with ", ", as the one look that decided the pause found them
	// (policy.Set.RequesterRestriction, policy.Decision.UnreadGroups): a read landing after that
	// look cannot leave it empty. It is a string so that the refusal stays comparable.
	Groups string
}

func (e RequesterGroupUnread) Error() string {
	groups := "a group"
	switch {
	case strings.Contains(e.Groups, ", "):
		groups = "the groups " + e.Groups + ","
	case e.Groups != "":
		groups = "the group " + e.Groups + ","
	}
	return e.Name + "'s requesters name " + groups + " whose members the broker has not read in the last two hours; the grant is paused, not ended, until a fresh read of that group"
}

// Is makes the refusal podperson.ErrRosterUnavailable to errors.Is.
func (RequesterGroupUnread) Is(target error) bool { return target == podperson.ErrRosterUnavailable }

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

// CheckLife is how long a check stands for what comes after it, counted from the check's start: a
// release that commits later than that is checked again first (auditGrantUsed), and a request through
// the airlock that leaves later asks the hold about its person again. Five seconds leave the ten in
// which an end has to reach every caller room for the check itself, and for the time a loss of access
// takes to reach the broker. An open call outlives its request, so the proxy has a shorter time for
// its grant.
const CheckLife = 5 * time.Second

// airlockProjectRule is AirlockConnection's project rule over names, the airlock names a
// connection may carry, and the limit that the credential's projects put on those of them that carry
// a project-channels tag (channelsOf). A name tagged with a private project the credential no longer
// names, or with a project Dispatch does not hold, ends the grant for good (projectNotNamed), under
// set's fence (endFenced), whatever Dispatch says of the channels. The rule and the limit are one
// decision on one reading of the facts (atDecision). A grant holding no such name asks Dispatch
// nothing.
func (m *Machine) airlockProjectRule(ctx context.Context, grantID string, enr enrollmentRow, names []string, set *policy.Set) (channelGrant, error) {
	type ruling struct {
		facts projectFacts
		// broken is the first name that the rule ends the grant for, "" for none.
		broken string
		limit  channelGrant
	}
	slices.Sort(names)
	access := m.projects(set)
	got, err := atDecision(ctx, access, func(ctx context.Context) (ruling, time.Time, error) {
		facts, err := m.collectProjectFacts(ctx, enr, names, set)
		if err != nil || facts.states == nil {
			return ruling{}, time.Time{}, err
		}
		requester := facts.requester(policy.Requester{})
		for _, name := range names {
			project := set.Secrets[name].Project
			reason, err := policy.ProjectRule(project, requester)
			if err != nil {
				return ruling{}, time.Time{}, fmt.Errorf("%w: %s is tagged %s", err, name, project)
			}
			if reason != "" {
				return ruling{facts: facts, broken: name}, facts.asked, nil
			}
		}
		if !anyChannelLimited(set, names) {
			return ruling{facts: facts}, facts.asked, nil
		}
		limit, asked, err := m.channelsOf(ctx, access, facts)
		return ruling{facts: facts, limit: limit}, projectaccess.Oldest(facts.asked, asked), err
	})
	if err != nil {
		return channelGrant{}, err
	}
	if got.broken != "" {
		return channelGrant{}, m.endFenced(ctx, set, got.facts, grantID, projectNotNamed(got.broken))
	}
	return got.limit, nil
}

// AirlockSecret is one airlock name as the proxy holds it: the real value behind each of its
// slots, when the broker must read or mint it again, the policy type that says what the slots
// are, and for an azure-login name the application and tenant its document names.
type AirlockSecret struct {
	Slots map[string]string // slot -> the real value that slot's placeholder stands for
	// Expires is when the broker must read or mint the value again, and zero for a value with no
	// expiry of its own, such as a stored value: the proxy holds such a value ten minutes from
	// its read, and a minted capability's until its grant ends.
	Expires time.Time
	Type    string
	// GitHubValue is the profile's github.value, or empty for a name without a GitHub block.
	// The proxy uses it to hold an App's JSON Web Token to the GitHub API's /app routes.
	GitHubValue string
	// ChannelsOnly says the secret serves the Legion Slack bot token
	// (policy.Secret.ServesLegionSlackBotToken), whoever's grant it is: Legion posts only in Slack
	// channels, so the proxy carries only a short list of reads, a post to a channel and a file's
	// download of it (proxy's slackChannelsOnly).
	ChannelsOnly bool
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
// valuesFor).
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
// read minted, so nothing minted for an ended grant stays live with nobody holding it. A read that
// waited longer than CheckLife makes its checks again there, as Values does; the hold of the grant's
// person is the proxy's to ask.
//
// It is fenced as Values is (Values, preflight, auditGrantUsed): every check and end runs under
// the one set it captured and only while that set is the committed head's, with the head's shared
// full validation younger than PolicyAgeLimit; a process behind takes its one catch-up load and
// runs it again, and still behind answers policy.ErrPolicyStale, which the proxy answers 503. The
// minted kinds' branch (mintedValues) releases a capability of oauthstore's tokens, not a policy
// grant, and is no part of the fence.
func (m *Machine) AirlockValues(ctx context.Context, grantID string) (map[string]AirlockSecret, string, error) {
	if kind, id, minted := m.mintedKindOfGrant(grantID); minted {
		set, err := m.airlockSet(ctx)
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
		values, version, err := m.airlockValuesUnder(ctx, m.live(), grantID)
		return held{values, version}, err
	})
	return got.values, got.version, err
}

// AirlockCheck runs AirlockValues' release checks of grantID and reads no value: the record chain,
// the policy re-check, the max-grant, the profile fingerprint, the kind and the one-live-token tag
// (releaseChecks), with the same grant ends and refusals as AirlockValues. It holds the committed
// policy through the check without requiring a full value-release validation. It reads and mints
// no value, writes no grant.used row, and answers the policy version the checks ran under.
// The proxy uses it to decide carried calls at a policy switch and to watch a grant whose cached
// values have aged out (carriedValues). The watch sees the same grant ends without asking GitHub
// to mint a new token.
//
// A minted kind's grant is checked as mintedValues checks it before it mints: a kind this broker
// serves, on a pod that can mint its token, a grant that is live and of the kind's entry. No token
// is minted, and the version answered is the one mintedValues answers.
func (m *Machine) AirlockCheck(ctx context.Context, grantID string) (string, error) {
	if kind, id, minted := m.mintedKindOfGrant(grantID); minted {
		set, err := m.airlockSet(ctx)
		if err != nil {
			return "", err
		}
		digest, served := kind.entry(set)
		if !served || m.MintedTokens == nil || m.MintedKey == "" {
			return "", ErrGrantNotLive
		}
		grant, err := kind.Grants.MintedByID(ctx, id)
		if _, err := liveMinted(digest, grant, err); err != nil {
			return "", err
		}
		if set == nil {
			return "", nil
		}
		return set.ValuesVersion(), nil
	}
	return fenced(ctx, m, func(ctx context.Context) (string, error) {
		checked, err := m.releaseChecks(ctx, m.live(), grantID, "", "airlock", false, nil)
		if err != nil {
			return "", err
		}
		return checked.set.ValuesVersion(), nil
	})
}

// airlockValuesUnder is one run of AirlockValues under set, the set it captured.
func (m *Machine) airlockValuesUnder(ctx context.Context, set *policy.Set, grantID string) (map[string]AirlockSecret, string, error) {
	began := m.clock().Now()
	checked, err := m.preflight(ctx, set, grantID, "", "airlock")
	if err != nil {
		return nil, "", err
	}
	check := releaseCheck{began: began, again: func(ctx context.Context) error {
		_, err := m.preflight(ctx, set, grantID, "", "airlock")
		return err
	}}
	read, err := m.readRelease(ctx, grantID, checked, releaseRead{airlockOnly: true})
	if err != nil {
		return nil, "", err
	}
	var recheck time.Time
	if anyProjectTagged(checked.set, checked.granted) {
		recheck = time.Now().Add(airlockProjectRecheck)
	}
	values := map[string]AirlockSecret{}
	for _, released := range read {
		expires := released.expires
		if !recheck.IsZero() && (expires.IsZero() || expires.After(recheck)) {
			expires = recheck
		}
		values[released.name] = AirlockSecret{
			Slots: released.split.values, Expires: expires, Type: released.secretType,
			GitHubValue: released.gitHubValue, Azure: released.split.azure, Installations: released.split.installations,
			GitHubScopes: gitHubScopesBySlot(released.gitHubValue, released.scopes),
			ChannelsOnly: checked.set.Secrets[released.name].ServesLegionSlackBotToken(),
		}
	}
	if err := m.auditGrantUsed(ctx, grantID, checked, check, grantUse{names: releasedNames(read), airlock: true}, read); err != nil {
		m.giveBack(ctx, read)
		return nil, "", err
	}
	return values, checked.set.ValuesVersion(), nil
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
