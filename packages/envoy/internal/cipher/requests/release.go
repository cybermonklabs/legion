// packages/envoy/internal/cipher/requests/release.go
// The one release loop of a grant, which both of its releases run: the session's own (Values,
// machine_read.go) and the proxy's (AirlockValues, airlock.go). It reads or mints each granted
// name, splits the names the airlock holds back into their slots, and writes the one grant.used
// row and the one log line the release writes, with the detail of whichever caller wrote it. One
// loop rather than two, because a fix to the split or to that row must not land in one release
// and not in the other.
package requests

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// MintMessage is logged, at INFO, once for each credential the broker mints for a grant: each
// token a minter makes on a release (one for each slot of its value, so one for each account of a
// GitHub App's installations), each token a release is served of its scope (scope_tokens.go),
// and each access token the proxy gets at an exchange (internal/cipher/proxy). Its fields are
// enrollment=, grant=, secret=, way= (mint, exchange), on a release's line reason= (release-minted
// for a token the release minted, release-cache for its scope's token another release minted),
// type= (the secret's type), slot= (which of the name's values: a GitHub account's slot, or
// "value"), what the release minted it from where it knows it (mintedFrom): app= (the GitHub
// App's id) and account= (the GitHub account of the slot, or the service account the token was
// minted as), the repositories= of that account and the permissions= the mint asked for (none of
// the three for a name whose github.value is app, whose JSON Web Token has no account, repository
// or permission), and sha256=, the hex SHA-256 of the credential. No field holds the credential
// or any part of it: the hash is what a scan of a pod's files compares against, to tell a minted
// token that reached the pod, and the grants a scope's token was served all name its one hash.
const MintMessage = "broker: a token was minted for a call"

// mintedFrom is what a release minted a value from, as its MintMessage lines name it: the GitHub
// App's id, which a github-app secret's stored value names (app_id); the account, which is the
// service account a google-service-account or anthropic-federation token is minted as (the stored
// value's service_account, which its minter mints for only where it is the deployment's binding of
// the secret), or the one GitHub account a scope of one account mints for; and the repositories and
// permissions of the GitHub scope the mint asked for (gitHubScope), the request's target's where it
// named one. A scope whose value is githubname.ValueApp gives no account, repository or permission:
// the App's JSON Web Token has none, whatever the profile names. None of it is a credential: the
// stored value's key and every token stay out of it. scope is whether the value is a scope's token
// (scope_tokens.go), which the release minted or was served, and so one other releases hand out
// too, which no give-back takes (giveBack).
type mintedFrom struct {
	app, account string
	repositories []string
	permissions  map[string]string
	scope        scopeUse
}

// mintedFromOf is what a release of secretType minted from value, the stored value its minter was
// given, under scope, the GitHub scope it asked for (nil for a type of no GitHub scope). The value
// is read for its two fields that name no credential and no other: the minter has decoded it
// whole already, so a field it lacks names nothing. A scope whose value is githubname.ValueApp
// leaves the account, repositories and permissions empty, since the JSON Web Token it mints has
// none.
func mintedFromOf(secretType, value string, scope *secrets.GitHubScope) mintedFrom {
	var from mintedFrom
	if scope != nil && scope.Value != githubname.ValueApp {
		from.repositories, from.permissions = scope.Repositories, scope.Permissions
		if len(scope.Accounts) == 1 {
			from.account = scope.Accounts[0]
		}
	}
	var named struct {
		AppID          string `json:"app_id"`
		ServiceAccount string `json:"service_account"`
	}
	switch secretType {
	case policy.TypeGitHubApp:
		if json.Unmarshal([]byte(value), &named) == nil {
			from.app = named.AppID
		}
	case policy.TypeGoogleServiceAccount, policy.TypeAnthropicFederation:
		if json.Unmarshal([]byte(value), &named) == nil {
			from.account = named.ServiceAccount
		}
	}
	return from
}

// logMinted writes one MintMessage line for each slot of a value a minter made for name (its
// split, or the split a release that holds nothing back would take of it, as redact.go takes it),
// with why the release holds it, minted or served its scope's token, and what the release minted
// it from: a GitHub account's slot names that account, and the repositories of it alone, since
// each account's token names its own repositories.
func (m *Machine) logMinted(grantID, enrollmentID, name, way string, released releasedName) {
	split := released.split
	if !released.behindAirlock() {
		split, _ = airlockSplitOf("", released.secretType, released.gitHubValue, released.value)
	}
	from := released.from
	reason := "release-minted"
	if from.scope == scopeServed {
		reason = "release-cache"
	}
	var permissions string
	for _, permission := range slices.Sorted(maps.Keys(from.permissions)) {
		permissions = strings.TrimSpace(permissions + " " + permission + ":" + from.permissions[permission])
	}
	for _, slot := range split.slots() {
		sum := sha256.Sum256([]byte(split.values[slot]))
		fields := []any{"enrollment", enrollmentID, "grant", grantID, "secret", name, "way", way, "reason", reason, "type", released.secretType, "slot", slot}
		account := from.account
		if owner, ok := strings.CutPrefix(slot, SlotGitHubPrefix); ok {
			account = owner
		}
		if from.app != "" {
			fields = append(fields, "app", from.app)
		}
		if account != "" {
			fields = append(fields, "account", account)
		}
		var repositories []string
		for _, repository := range from.repositories {
			if strings.HasPrefix(repository, account+"/") {
				repositories = append(repositories, repository)
			}
		}
		if len(repositories) > 0 {
			fields = append(fields, "repositories", strings.Join(repositories, " "))
		}
		if permissions != "" {
			fields = append(fields, "permissions", permissions)
		}
		m.logger().Info(MintMessage, append(fields, "sha256", hex.EncodeToString(sum[:]))...)
	}
}

// ReleasedMessage is logged, at INFO, once for each release of a grant, once its grant.used row
// is written, followed by grant=, request=, enrollment= and the fields of that row's detail
// (audit.GrantUsed.Attrs): names=<the names it released>, reason=<the reason the grant's
// request gave> and then, for the session's release (Values), call_reason=<the reason the
// session's own call gave, as record.Sanitize leaves it> where that says something the grant's
// reason does not, and command=<the argument vector the session said the release starts, as
// audit.Redactor.Command records it: empty from a client from before the field>; or, for the
// proxy's (AirlockValues), airlock=true, since that release starts no command; then
// policy_revision=<the committed policy revision the release ran under>, where it ran under one.
// It is the operator's line for what each grant was spent on and why.
//
// What the reason, the call's reason and the command do not hold is what the release's redactor
// redacts (audit.NewRedactor, with the values redact.go hands it): each value this release handed
// out of eight bytes or more, each string of eight bytes or more inside a stored JSON value, each
// token inside a minted document, each airlock placeholder, and every credential of a well-known
// shape, whatever its source. The request keeps its reason as it was signed. A secret that is
// none of these — a value from another store, a password typed in, a token of a shape not listed
// — is logged as the session typed it. A session passes its secrets in the command's
// environment, as the exec form does, and never on its command line.
const ReleasedMessage = "broker: released a grant"

// ReleaseCall is what a session says of one release of its grant (Values): the command the
// release starts, nil for none, and the reason its own call gave, "" for none. That reason can
// differ from the reason of the request the grant came of, since a session that asks again for
// names it holds a live grant of gets that grant back (reuseLiveGrant) and its new reason goes
// into no request row. A client from before either field sends neither.
type ReleaseCall struct {
	Command []string
	Reason  string
}

// grantUse is one release as its grant.used row and its ReleasedMessage line record it, beside
// the reason of the grant's request, which checkRelease read: the names it released and what its
// caller adds.
type grantUse struct {
	names  []string
	values []audit.ReleasedValue
	// airlock marks the proxy's release (AirlockValues), which starts no command; command and
	// callReason are the session's release's (Values) alone.
	airlock     bool
	incarnation string
	// redact is the release's redactor (audit.NewRedactor of the values it handed out, handedOut),
	// which every text of the row and the line passes through.
	redact audit.Redactor
	// command is the argument vector the session's release starts, as the session sent it.
	command []string
	// callReason is the reason the session's own call gave, as callReasonOf records it: "" when
	// it gave none or gave the grant's own.
	callReason string
}

// event is this release of grantID, which checked read, as its grant.used row, whose detail
// names the reason of the grant's request beside what use records, each text redacted by the
// release's redactor. Its ReleasedMessage line writes the same fields (audit.GrantUsed.Attrs,
// which writes the field list Row writes), redacted alike. A call's reason that
// record.Sanitize may have cut, at its whole length, is held to the rule at the cut
// (audit.Redactor.CutText); the request's own reason was signed whole. The event carries the
// redactor itself too, which redacts the reason and the decision's detail the row's facts freeze
// (audit.FreezeFacts). Its policy revision is the committed revision the release captured its set
// under, none where it captured none.
func (u grantUse) event(grantID string, checked grantRelease) audit.GrantUsed {
	used := audit.GrantUsed{
		EnrollmentID: checked.enrollmentID, RequestID: checked.requestID, GrantID: grantID,
		Actor: "session:" + checked.enrollmentID, Names: u.names, Reason: u.redact.Text(checked.reason),
		Redactor: u.redact,
		Values:   u.values,
	}
	if u.airlock {
		used.Incarnation = u.incarnation
	} else {
		redactCall := u.redact.Text
		if utf8.RuneCountInString(u.callReason) == record.MaxReasonRunes {
			redactCall = u.redact.CutText
		}
		used.Session = &audit.SessionRelease{CallReason: redactCall(u.callReason), Command: u.redact.Command(u.command)}
	}
	if checked.set.Head.Revision != 0 {
		used.PolicyRevision = checked.set.Head.RevisionString()
	}
	return used
}

// callReasonOf is the reason a session's call gave (said) as its release records it, beside
// granted, the reason of the request the grant came of: held to a request's own rules by
// record.Sanitize, since nothing refused it before the release and a field of the log must not
// stop one. It answers "" when that leaves nothing or leaves granted itself, so the row and the
// line name a call's reason only where it says something the grant's does not.
func callReasonOf(said, granted string) string {
	if cleaned := record.Sanitize(said, record.MaxReasonRunes); cleaned != granted {
		return cleaned
	}
	return ""
}

// releaseRead is what one caller wants of the shared read. The session's release asks for every
// granted name; the proxy's asks for the names behind the airlock alone, since the session was
// handed the rest at its own release.
type releaseRead struct {
	// airlockOnly leaves every name the airlock does not hold back out of the read: no value of
	// it is read, and none is minted.
	airlockOnly bool
	// narrowing is a release body's github_app field (ValuesNarrowed), nil for none: each name is
	// minted as narrowedServed hands it over, and none is held back by the airlock.
	narrowing *GitHubAppNarrowing
}

// releasedName is one granted name as a release read it.
type releasedName struct {
	name string
	// value is what the store or the minter answered. It is what the session is handed for a
	// name the airlock does not hold back, and goes no further than the loop for one it does,
	// which the session holds placeholders for instead.
	value string
	// valueVersion is the version returned with the stored value read for this name.
	valueVersion string
	// split is how that value takes apart into slots, for a name the airlock holds back: the
	// real value behind each slot, which the proxy swaps into a request, and how the shape the
	// session holds is filled with those slots' placeholders. airlockSplitOf always answers a
	// map, so a nil one is what says the airlock does not hold this name back (behindAirlock).
	split airlockSplit
	// expires is when a minted value stops working, zero for a stored one, and type the policy
	// type that says what the slots are. The proxy holds both beside the values: the first is
	// what it mints again before, the second what says how to spend them.
	expires    time.Time
	secretType string
	// gitHubValue is the GitHub profile's value form (installations, token or app), empty for
	// any other name. It tells the airlock how to split and spend the value and GiveBack
	// whether there are installation tokens to revoke.
	gitHubValue string
	// leftOut is, for a github-app profile, each entry the cut of its permissions to what an
	// installation holds left out, by account (secrets.Minted.LeftOut); nil for any other name
	// and where the cut left nothing out.
	leftOut map[string][]string
	// from is what a minter minted the value from (mintedFromOf), which its MintMessage lines
	// name; zero for a stored value.
	from mintedFrom
}

// behindAirlock reports whether the airlock's rules hold this name back, which is what says
// whether its split was taken.
func (r releasedName) behindAirlock() bool { return r.split.values != nil }

// readRelease reads every name checked found granted — or, for the proxy, the names behind the
// airlock alone — in the grant's own name order, and takes the split of each name the airlock
// holds back, which of a value-token GitHub profile is served its scope's token (release). It runs
// with no transaction open: no Secrets Manager read, no mint and no wait on Current's writer lock
// (RefuseValue) holds the head's share lock. A read that fails after it minted a value for an
// earlier name, or for this one, hands that value to nobody, so it starts each such value's
// give-back (giveBack) before it answers the failure; the give-back runs in the background, and a
// broker that stops first cuts it short and leaves the token to lapse. Each stored value it read is
// checked against the policy as it stands once the reads are done in the transaction that records
// the release (auditGrantUsed, recheckStoredSources), so a retag that lands during the reads never
// releases what the secret stores once it is a type.
func (m *Machine) readRelease(ctx context.Context, grantID string, checked grantRelease, want releaseRead) (_ []releasedName, err error) {
	read := make([]releasedName, 0, len(checked.granted))
	defer func() {
		if err != nil {
			m.giveBack(ctx, read)
		}
	}()
	rules := checked.set.ProxyRules()
	for _, g := range checked.granted {
		// The name's binding, nil for a name whose secret's proxy tag names no kind. Every kind
		// binds at least one host (proxyrules.Validate), so a binding is a name the airlock holds
		// back.
		binding := rules.Lookup(g.name)
		entry := binding
		// A name bound by a dpop block is a capability the broker mints and holds, and never a
		// stored secret's release: it is refused before anything of it is read.
		if entry != nil && entry.Way == proxyrules.WayDPoP {
			return nil, fmt.Errorf("release %s: %w", g.name, ErrMintedOnly)
		}
		// A grant made from a github_app field releases only through that field: its recorded
		// read_only is what cut the token, and a release that dropped the field would hand over
		// the profile's own, wider, value. The session's release refuses it (its caller answers
		// ErrGitHubAppFieldRefused), and so does the proxy's, which holds no such name anyway.
		if want.narrowing == nil && g.gitHubAppField {
			return nil, gitHubAppFieldRefused("the grant of " + g.name + " was made from a github_app field, so its release carries that field")
		}
		if want.narrowing != nil {
			entry = nil
		}
		if entry == nil && want.airlockOnly {
			continue
		}
		served := checked.set.Secrets[g.name]
		if want.narrowing != nil {
			served = narrowedServed(served, *want.narrowing)
		}
		azureAuth := m.azureMintAuth(checked, g, binding, want)
		minted, from, version, err := m.readValue(ctx, grantID, checked.enrollmentID, g, served, checked.repositories, entry != nil, azureAuth)
		if err != nil {
			return nil, err
		}
		// Held for the give-back as soon as it is read, so a split that refuses this value gives
		// it back as well as every value before it.
		read = append(read, releasedName{name: g.name, value: minted.Value, valueVersion: version, expires: minted.Expires, secretType: served.Type(),
			gitHubValue: gitHubValueOf(served), leftOut: minted.LeftOut, from: from})
		released := &read[len(read)-1]
		way := ""
		if entry != nil {
			way = entry.Way
			if released.split, err = airlockSplitOf(way, released.secretType, released.gitHubValue, minted.Value); err != nil {
				return nil, fmt.Errorf("release %s behind the airlock: %w", g.name, err)
			}
		}
		if _, _, mintedType, _ := policy.ParseTypeSource(g.source); mintedType {
			m.logMinted(grantID, checked.enrollmentID, g.name, cmp.Or(way, proxyrules.WayMint), *released)
		}
	}
	return read, nil
}

// azureMintAuth consumes only a release that checkRelease has verified, never a decider marker
// as a substitute for approval-chain verification. It changes neither the tier nor the approver.
func (m *Machine) azureMintAuth(checked grantRelease, g requestedSecret, entry *proxyrules.Binding, want releaseRead) secrets.AzureAuth {
	served := checked.set.Secrets[g.name]
	if served.Type() != policy.TypeAzureLogin || g.decision != policy.Approval {
		return secrets.AzureAuthNone
	}
	if served.Tier == policy.TierHuman {
		return secrets.AzureAuthHumanTier
	}
	if _, eligible := m.judgeKey(checked.set, g.name); !eligible ||
		entry == nil || entry.Way != proxyrules.WayExchange || want.narrowing != nil {
		return secrets.AzureAuthNone
	}
	if g.target.Kind() == "" {
		if _, judged := record.JudgeLogin(checked.decidedBy); judged {
			return secrets.AzureAuthNone
		}
	} else if g.target.Resource.Kind != record.TargetAzureResourceGroup ||
		g.target.Resource.Subscription == "" || g.target.Resource.Name == "" {
		return secrets.AzureAuthNone
	}
	return secrets.AzureAuthScopedAirlock
}

// gitHubValueOf is the served profile's github.value, including app, or empty for a name
// with no GitHub profile.
func gitHubValueOf(served policy.Secret) string {
	if served.Profile == nil || served.Profile.GitHub == nil {
		return ""
	}
	return served.Profile.GitHub.Value
}

// giveBack hands each value in read that a type's minter made back to that type's upstream
// (Machine.GiveBacks), with the value form of the GitHub profile it was minted for
// (gitHubValue), for a release that minted it and hands it to nobody: one that failed, or a
// name the airlock holds back, whose session gets placeholders (heldBack). A stored value, a
// value of a type with no GiveBack, and a scope's token (mintedFrom.scope), which other releases
// of its scope hand out, are left as they are: a release that fails while it holds its scope's
// token revokes nothing another grant spends. It runs in the background, detached from ctx, and
// the release answers at once: nothing the release answers depends on it, and a give-back that
// waited on GitHub, up to its bound for each installation of each value, could hold a session's
// release past the time its client gives the call. Each GiveBack bounds its own revokes; one a
// stopping broker cuts short leaves its token to lapse.
// A GiveBack that panics leaves its value to lapse too, logged (recoverGiveBack), and the
// give-back goes on to the next value: net/http recovers a panic only on a handler's own
// goroutine, so one here would end the broker.
func (m *Machine) giveBack(ctx context.Context, read []releasedName) {
	type minted struct {
		giveBack          GiveBack
		name, value, form string
	}
	var back []minted
	for _, released := range read {
		if giveBack := m.GiveBacks[released.secretType]; giveBack != nil && released.value != "" && released.from.scope == scopeUnused {
			back = append(back, minted{giveBack, released.name, released.value, released.gitHubValue})
		}
	}
	if len(back) == 0 {
		return
	}
	detached := context.WithoutCancel(ctx)
	m.givingBack.Add(1)
	go func() {
		defer m.givingBack.Done()
		for _, each := range back {
			func() {
				defer m.recoverGiveBack(each.name)
				each.giveBack(detached, each.name, each.value, each.form)
			}()
		}
	}()
}

// giveBackPanickedMessage is logged, at ERROR, each time a GiveBack panics (recoverGiveBack),
// followed by name=<the secret's name>, error=<what panicText says of the panic> and stack=<the
// goroutine's stack>, which hold no part of the value it was giving back. That value is left to
// lapse.
const giveBackPanickedMessage = "broker: a give-back of a minted value panicked; the value is left to lapse"

// recoverGiveBack, deferred directly around one value's GiveBack (giveBack), logs a panic there
// (giveBackPanickedMessage) and lets the give-back go on to the next value.
func (m *Machine) recoverGiveBack(name string) {
	if p := recover(); p != nil {
		m.logger().Error(giveBackPanickedMessage, "name", name, "error", panicText(p), "stack", string(debug.Stack()))
	}
}

// panicText is what a log line or an error says of the panic p, from code that may hold a secret
// value or a token: a runtime error's message, which names types and indexes and no data, or else
// the panic value's type alone, since a value a panic was given can be anything that code held.
func panicText(p any) string {
	if err, ok := p.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("a panic of type %T", p)
}

// heldBack is the names in read the airlock holds back whose value nobody holds: a session's
// release reads or mints each one's value only to learn the slots it hands placeholders for, and
// the proxy reads or mints a value of its own when it first carries one (AirlockValues). A scope's
// token (mintedFrom.scope) is not among them, since every release of its scope, the proxy's
// among them, is served it.
func heldBack(read []releasedName) []releasedName {
	var held []releasedName
	for _, released := range read {
		if released.behindAirlock() && released.from.scope == scopeUnused {
			held = append(held, released)
		}
	}
	return held
}

// releasedNames is every name a read answered, in the grant's own name order: what the
// grant.used row records as having left the broker.
func releasedNames(read []releasedName) []string {
	names := make([]string, len(read))
	for i, released := range read {
		names[i] = released.name
	}
	return names
}

// releasedVersions names the store version read for each name the session received, never a
// placeholder. The store supplied each version in the same call as its value.
func releasedVersions(read []releasedName) []audit.ReleasedValue {
	count := 0
	for _, released := range read {
		if !released.behindAirlock() {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	values := make([]audit.ReleasedValue, 0, count)
	for _, released := range read {
		if !released.behindAirlock() {
			values = append(values, audit.ReleasedValue{Name: released.name, ValueVersion: released.valueVersion})
		}
	}
	slices.SortFunc(values, func(a, b audit.ReleasedValue) int { return strings.Compare(a.Name, b.Name) })
	return values
}

// auditGrantUsed writes the one grant.used row a release writes and then its ReleasedMessage
// line, both holding what use records beside the reason of the grant's request (grantUse.event,
// audit.GrantUsed.Attrs). The row says the values did leave the broker, so each caller writes it
// last, once everything that release hands over is minted and recorded.
//
// checkRelease found the grant live before the reads, which can take seconds and may not hold a
// database transaction, so the grant can end while they run. The row is written in a short READ
// COMMITTED transaction that first takes the grant's row for share, which every writer that ends
// or moves the grant waits on before it commits: a revoke and an adoption update the row, and
// every end of the enrollment holding it takes the row (enroll's endEnrollment). Only then does a
// statement of its own read that the grant is unrevoked, unexpired and still held by the
// enrollment checkRelease read, and that the enrollment is unrevoked and its lease live
// (enrollment_lease_live). So a revoke, an end of the enrollment or an adoption that committed
// during the reads, or that commits while the lock is waited on, and a lease that lapsed during the
// reads, answers ErrGrantNotLive and writes no row, and the caller gives back what it minted; a
// writer that comes after the lock waits for this commit. enrollment_lease_live measures the lease
// from now(), the transaction's start, so a lease that lapses only during the lock wait is not
// caught. The grant's expiry is compared with clock_timestamp(), the statement's own moment, so a
// grant that expires while the lock is waited on is not released. It locks no enrollment row: an
// end of a claim's pod hands what it held to a live pod of the claim that no other transaction
// holds (enroll's handOver), and a pod in the middle of a release must stay one it can hand to.
// The line follows the commit, so a release whose row or commit failed logs nothing.
//
// The transaction's first read takes the policy head for share and compares it with the set the
// release captured, needing its shared full validation too (fence): a head that moved while the
// values were read or minted, or an observation PolicyAgeLimit old, writes no row and answers
// errPolicyBehind or policy.ErrPolicyStale, and the caller gives back what it minted before it
// runs again or refuses. Then the stored values are checked against the live policy
// (recheckStoredSources), whose end of the grant commits in this transaction.
func (m *Machine) auditGrantUsed(ctx context.Context, grantID string, checked grantRelease, use grantUse) error {
	used := use.event(grantID, checked)
	// READ COMMITTED, as beginFenced begins every fenced transaction whatever the pool's default: the
	// read after the grant's lock must see what a writer the lock waited for committed, where
	// REPEATABLE READ would fail the lock itself with 40001.
	tx, err := m.beginFenced(ctx, checked.set, true)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := m.recheckStoredSources(ctx, tx, grantID, checked.granted); err != nil {
		return tx.finish(ctx, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from grants where id=$1 for share`, grantID); err != nil {
		return err
	}
	var live bool
	err = tx.QueryRow(ctx, `select g.enrollment_id=e.id and g.revoked_at is null and (g.expires_at is null or g.expires_at > clock_timestamp())
			and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		from grants g, enrollments e where g.id=$1 and e.id=$2`, grantID, checked.enrollmentID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
		return ErrGrantNotLive
	}
	if err != nil {
		return err
	}
	if err := store.AppendAudit(ctx, tx.Tx, used); err != nil {
		return err
	}
	if err := tx.commit(ctx); err != nil {
		return err
	}
	m.logger().Info(ReleasedMessage, used.Attrs()...)
	return nil
}
