// packages/envoy/internal/cipher/requests/release.go
// The one release loop of a grant, which both of its releases run: the session's own (Values,
// machine_read.go) and the proxy's (AirlockValues, airlock.go). It reads or mints each granted
// name - the session's release of a minted name behind the airlock reads its metadata instead
// (airlock_mint.go) - splits the names the airlock holds back into their slots, and writes the one
// grant.used row and the one log line the release writes, with the detail of whichever caller
// wrote it. One loop rather than two, because a fix to the split or to that row must not land in
// one release and not in the other.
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
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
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
// App's id, which a github-app or github-app-kms secret's stored value names (app_id); the account,
// which is the service account a google-service-account, anthropic-federation or userdata token
// is minted as (the stored value's service_account, which must match the deployment's binding of
// the secret), or the one GitHub account a scope of one account mints for; and the
// repositories and permissions of the GitHub scope the mint asked for (gitHubScope), the request's
// target's where it named one. A scope whose value is githubname.ValueApp gives no account,
// repository or permission: the App's JSON Web Token has none, whatever the profile names. None of
// it is a credential: the stored value's key and every token stay out of it. scope is whether the
// value is a scope's token (scope_tokens.go), which the release minted or was served, and so one
// other releases hand out too, which no give-back takes (giveBack).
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
	switch {
	case policy.ActsAsGitHubApp(secretType):
		if json.Unmarshal([]byte(value), &named) == nil {
			from.app = named.AppID
		}
	case secretType == policy.TypeGoogleServiceAccount || secretType == policy.TypeAnthropicFederation || secretType == policy.TypeUserData:
		if json.Unmarshal([]byte(value), &named) == nil {
			from.account = named.ServiceAccount
		}
	}
	return from
}

// logMinted writes one MintMessage line for each slot of a value a minter made for name (its
// split, or the split a release that holds nothing back would take of it, as redact.go takes it),
// with why the release holds it, minted or served its scope's token, and what the release minted
// it from: a GitHub account's slot names that account and the repositories of it alone.
func (m *Machine) logMinted(grantID, enrollmentID, name, way string, released releasedName) {
	split := released.split
	if !released.behindAirlock() {
		split, _ = airlockSplitOf("", released.secretType, released.gitHubValue, released.value)
	}
	from := released.from
	var permissions string
	for _, permission := range slices.Sorted(maps.Keys(from.permissions)) {
		permissions = strings.TrimSpace(permissions + " " + permission + ":" + from.permissions[permission])
	}
	reason := "release-minted"
	if from.scope == scopeServed {
		reason = "release-cache"
	}
	for _, slot := range split.slots() {
		sum := sha256.Sum256([]byte(split.values[slot]))
		account := from.account
		if owner, ok := strings.CutPrefix(slot, SlotGitHubPrefix); ok {
			account = owner
		}
		fields := []any{"enrollment", enrollmentID, "grant", grantID, "secret", name, "way", way, "reason", reason, "type", released.secretType, "slot", slot}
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
// is written, followed by grant=, request=, enrollment= and the fields grantUse.recorded answers,
// which the row's detail holds too: names=<the names it released>, reason=<the reason the grant's
// request gave> and then, for the session's release (Values), call_reason=<the reason the
// session's own call gave, as record.Sanitize leaves it> where that says something the grant's
// reason does not, and command=<the argument vector the session said the release starts, as
// loggedCommand records it: empty from a client from before the field>; or, for the proxy's
// (AirlockValues), airlock=true, since that release starts no command. It is the operator's line
// for what each grant was spent on and why.
//
// What the command does not hold is what loggedCommand redacts (redact.go): each value this
// release handed out of eight bytes or more, each string of eight bytes or more inside a stored
// JSON value, each token inside a minted document, each airlock placeholder, and every credential
// of a shape knownCredential matches, whatever its source. A secret that is none of these — a
// value from another store, a password typed in, a token of a shape not listed — is logged as
// the session typed it. A session passes its secrets in the command's environment, as the exec
// form does, and never on its command line.
const ReleasedMessage = "broker: released a grant"

// ReleaseCall is what a session says of one release of its grant (Values): the command the
// release starts, nil for none, and the reason its own call gave, "" for none. That reason can
// differ from the reason of the request the grant came of, since a session that asks again for
// names it holds a live grant of gets that grant back (reuseLiveGrant) and its new reason goes
// into no request row. A client from before either field sends neither.
type ReleaseCall struct {
	Command  []string
	Reason   string
	PodToken string
}

// grantUse is one release as its grant.used row and its ReleasedMessage line record it, beside
// the reason of the grant's request, which checkRelease read: the names it released and what its
// caller adds.
type grantUse struct {
	names []string
	// airlock marks the proxy's release (AirlockValues), which starts no command; command and
	// callReason are the session's release's (Values) alone.
	airlock bool
	// command is the argument vector the session's release starts, as loggedCommand records it.
	command []string
	// callReason is the reason the session's own call gave, as callReasonOf records it: "" when
	// it gave none or gave the grant's own.
	callReason string
}

// recordedField is one key and value a release records, in its grant.used row's detail and in
// its ReleasedMessage line alike.
type recordedField struct {
	key   string
	value any
}

// recorded is every field this release of a grant whose request gave reason records, in the
// order the line writes them. The row and the line both write exactly these, so a field added
// here reaches both.
func (u grantUse) recorded(reason string) []recordedField {
	fields := []recordedField{{"names", u.names}, {"reason", reason}}
	if u.airlock {
		return append(fields, recordedField{"airlock", true})
	}
	if u.callReason != "" {
		fields = append(fields, recordedField{"call_reason", u.callReason})
	}
	return append(fields, recordedField{"command", u.command})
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
	// it is read, and none is minted. It is the proxy's read, which mints each minted name behind
	// the airlock; without it, the session's release reads such a name's metadata in place of a
	// mint (airlockSlots).
	airlockOnly bool
	// narrowing is a release body's github_app field (ValuesNarrowed), nil for none: each name is
	// minted as narrowedServed hands it over, and none is held back by the airlock.
	narrowing *GitHubAppNarrowing
	// handed is the values a session's release minted for its check and handed this pod's proxy,
	// nil for none: the proxy's read of that generation takes each of them in place of a mint of
	// its own (HandedValues.take).
	handed      *HandedValues
	legacyUntil time.Time
	podToken    string
}

type releaseMintRecipientKey struct{}

type releaseMintRecipient struct {
	enrollment enrollmentRow
	token      string
}

// recipientMintRefusal belongs to the release that started a mint. A release waiting for the
// same scope can try under its own recipient's authority.
type recipientMintRefusal struct{ error }

func (r recipientMintRefusal) Unwrap() error { return r.error }

func recipientMintRefused(err error) bool {
	var refused recipientMintRefusal
	return errors.As(err, &refused)
}

func (m *Machine) withReleaseMintSendCheck(ctx context.Context) context.Context {
	recipient, check := ctx.Value(releaseMintRecipientKey{}).(releaseMintRecipient)
	if !check {
		return m.withLegacyMintSendCheck(ctx)
	}
	return secrets.WithMintSendCheck(ctx, func() error {
		if err := m.checkLegacyOwnerDeadline(ctx); err != nil {
			return err
		}
		if _, _, err := m.verifyReleaseRecipient(ctx, recipient.enrollment, recipient.token); err != nil {
			return recipientMintRefusal{err}
		}
		return m.checkLegacyOwnerDeadline(ctx)
	})
}

// releasedName is one granted name as a release read it.
type releasedName struct {
	name string
	// value is what the store or the minter answered. It is what the session is handed for a
	// name the airlock does not hold back, and goes no further than the loop for one it does,
	// which the session holds placeholders for instead.
	value string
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
	// scopes is, for a GitHub name, the installation each account's token is of, by account
	// (secrets.Minted.Scopes); nil for any other name.
	scopes map[string]secrets.TokenScope
	// from is what a minter minted the value from (mintedFromOf), which its MintMessage lines
	// name; zero for a stored value.
	from mintedFrom
	// checkMinted marks a value a session's release minted for a check that must mint
	// (mintForCheck), which it hands this pod's proxy once the release is recorded (handOff).
	checkMinted bool
	reservation googleTokenReservation
}

// behindAirlock reports whether the airlock's rules hold this name back, which is what says
// whether its split was taken.
func (r releasedName) behindAirlock() bool { return r.split.values != nil }

// takeSplit takes the split of r's value, minted as token or read as stored, for a name the
// airlock holds back by way: the slots and the shape the session holds (airlockSplitOf), and the
// installation of a bare token's one slot (airlockSplit.identify). A value the split refuses is the
// release's refusal of r.
func (r *releasedName) takeSplit(way string, token secrets.Minted) error {
	split, err := airlockSplitOf(way, r.secretType, r.gitHubValue, token.Value)
	if err != nil {
		return fmt.Errorf("release %s behind the airlock: %w", r.name, err)
	}
	split.identify(r.gitHubValue, token.Installations)
	r.split = split
	return nil
}

// readRelease reads every name checked found granted — or, for the proxy, the names behind the
// airlock alone — in the grant's own name order, and takes the split of each name the airlock
// holds back: the session's release of a minted name behind the airlock reads its metadata and
// mints nothing (airlockSlots), and the proxy's read takes a name a session's release handed it
// (want.handed) in place of a mint, and is otherwise served its scope's token where the name is of
// a value-token GitHub profile (release). The read holds no policy-head lock. A read that fails
// after it minted a value for an earlier name, or for this one, hands that value
// to nobody, so it starts each such value's give-back (giveBack) before it answers the failure; the
// give-back runs in the background, and a broker that stops first cuts it short and leaves the
// token to lapse. Each stored value it read is checked against the policy as it stands once the
// reads are done in the transaction that records the release (auditGrantUsed,
// recheckStoredSources), so a retag that lands during the reads never releases what the secret
// stores once it is a type.
func (m *Machine) readRelease(ctx context.Context, grantID string, checked grantRelease, want releaseRead) (_ []releasedName, err error) {
	ctx = withLegacyOwnerDeadline(ctx, want.legacyUntil)
	if want.podToken != "" && (checked.enr.managedRecipient || !want.legacyUntil.IsZero()) {
		ctx = context.WithValue(ctx, releaseMintRecipientKey{}, releaseMintRecipient{checked.enr, want.podToken})
	}
	read := make([]releasedName, 0, len(checked.granted))
	defer func() {
		if err != nil {
			m.giveBack(ctx, read)
		}
	}()
	rules := checked.set.ProxyRules()
	person := m.releasePerson(checked.enr)
	for _, g := range checked.granted {
		// The name's binding, nil for a name whose secret's proxy tag names no kind. Every kind
		// binds at least one host (proxyrules.Validate), so a binding is a name the airlock holds
		// back.
		entry := rules.Lookup(g.name)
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
		reservation, err := m.reserveGoogleToken(ctx, g.name, served, grantID)
		if err != nil {
			err = m.readFailed(grantID, checked.enrollmentID, g.name, err)
			if errors.Is(err, ErrAccountTokenLive) {
				err = m.endTokenRefusedGrant(ctx, checked, grantID, err)
			}
			return nil, err
		}
		if entry != nil {
			// The value a session's release minted for its check and handed this pod's proxy:
			// this read of the generation it is spends it, while the policy it was minted under
			// is the live one.
			if handed, ok := want.handed.take(g.name, checked.set.Version); ok {
				read = append(read, handed)
				continue
			}
		}
		if entry != nil && !want.airlockOnly {
			if m.legacyOwnerEnded(want.legacyUntil) {
				m.dropGoogleTokenReservation(ctx, reservation)
				return nil, ErrGrantNotLive
			}
			released, handled, err := m.airlockSlots(ctx, grantID, checked, g, served, entry.Way, person)
			if handled {
				// Held for the give-back first: a check's value whose split failed is answered
				// with that failure, and goes back with every value before it.
				read = append(read, released)
				if err != nil {
					return nil, err
				}
				continue
			}
		}
		if m.legacyOwnerEnded(want.legacyUntil) {
			m.dropGoogleTokenReservation(ctx, reservation)
			return nil, ErrGrantNotLive
		}
		minted, from, err := m.readValue(ctx, grantID, checked.enrollmentID, g, served, entry != nil, person)
		if err != nil {
			if !secrets.MintUnanswered(err) {
				m.dropGoogleTokenReservation(ctx, reservation)
			}
			return nil, err
		}
		// Held for the give-back as soon as it is read, so a split that refuses this value gives
		// it back as well as every value before it.
		read = append(read, releasedName{name: g.name, value: minted.Value, expires: minted.Expires, secretType: served.Type(),
			gitHubValue: gitHubValueOf(served), leftOut: minted.LeftOut, scopes: minted.Scopes, from: from, reservation: reservation})
		released := &read[len(read)-1]
		way := ""
		if entry != nil {
			way = entry.Way
			if err := released.takeSplit(way, minted); err != nil {
				return nil, err
			}
		}
		if _, _, mintedType, _ := policy.ParseTypeSource(g.source); mintedType {
			m.logMinted(grantID, checked.enrollmentID, g.name, cmp.Or(way, proxyrules.WayMint), *released)
		}
	}
	return read, nil
}

type googleTokenReservation struct {
	account string
	id      string
	// committed is that PostgreSQL acknowledged the reservation's COMMIT, so its row is there.
	committed bool
}

const readGoogleTokenHold = `select expires_at, released from google_account_live_tokens
	where account = $1 and expires_at > statement_timestamp()`

// googleTokenLockKey is the advisory lock of the account $1, which a transaction that reserves it
// holds from before its insert until it ends.
const googleTokenLockKey = `hashtextextended('broker-google-token:' || $1, 0)`

func googleTokenHold(row pgx.Row) error {
	var expiry time.Time
	var released bool
	err := row.Scan(&expiry, &released)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read active Google token expiry: %w", err)
	case released:
		return fmt.Errorf("%w until %s", ErrAccountTokenLive, expiry.UTC().Format(time.RFC3339Nano))
	default:
		return fmt.Errorf("%w until %s", ErrAccountTokenPending, expiry.UTC().Format(time.RFC3339Nano))
	}
}

// reserveGoogleToken holds name's Google account for its release, served being the policy's
// Secret for name: nothing for a name bound to no account; a read of the account's live token
// record for an untagged one, which refuses the release while a token of the account lives
// (ErrAccountTokenLive) or a mint of it is reserved (ErrAccountTokenPending); and a one-minute
// reservation for a one-live-token one, which the release makes the live record once it hands the
// token over. Before either, a google-service-account name whose minting source
// (Machine.GoogleMintSources) names an account reads that account's record the same way, since
// its mint calls IAM with a token of that account: a live token or a reserved mint of the source
// account refuses the release, tagged or not.
//
// The reservation's transaction holds the account's lock, which refuses every other reservation of
// the account, so it takes boundGoogleTokenHold's limits. The minute runs from the start of the
// insert, and the insert and the wait for the COMMIT each last at most 15 seconds, so a transaction
// whose COMMIT never arrives ends within that minute.
func (m *Machine) reserveGoogleToken(ctx context.Context, name string, served policy.Secret, grantID string) (googleTokenReservation, error) {
	account := served.GoogleAccount
	if account == "" {
		return googleTokenReservation{}, nil
	}
	if source := m.GoogleMintSources[name]; source != "" && served.Type() == policy.TypeGoogleServiceAccount {
		if err := googleTokenHold(m.Store.Pool.QueryRow(ctx, readGoogleTokenHold, source)); err != nil {
			return googleTokenReservation{}, err
		}
	}
	if !served.OneLiveToken {
		return googleTokenReservation{}, googleTokenHold(m.Store.Pool.QueryRow(ctx, readGoogleTokenHold, account))
	}
	reservation := googleTokenReservation{account: account, id: uuid.NewString()}
	inserted := false
	err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := boundGoogleTokenHold(ctx, tx); err != nil {
			return err
		}
		var locked bool
		if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(`+googleTokenLockKey+`)`, account).Scan(&locked); err != nil {
			return fmt.Errorf("lock Google service account mint: %w", err)
		}
		if !locked {
			if err := googleTokenHold(tx.QueryRow(ctx, readGoogleTokenHold, account)); err != nil {
				return err
			}
			return ErrAccountTokenPending
		}
		if err := googleTokenHold(tx.QueryRow(ctx, readGoogleTokenHold, account)); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `insert into google_account_live_tokens (account, grant_id, reservation_id, released, expires_at)
			values ($1, $2, $3, false, statement_timestamp() + interval '1 minute')
			on conflict (account) do update set grant_id = excluded.grant_id, reservation_id = excluded.reservation_id,
				released = excluded.released, expires_at = excluded.expires_at
			where google_account_live_tokens.expires_at <= statement_timestamp()`, account, grantID, reservation.id)
		if err != nil {
			return err
		}
		if inserted = tag.RowsAffected() == 1; inserted {
			return nil
		}
		if err := googleTokenHold(tx.QueryRow(ctx, readGoogleTokenHold, account)); err != nil {
			return err
		}
		return ErrAccountTokenPending
	})
	if err != nil {
		// With the row inserted the error is the COMMIT's, which leaves its outcome unknown: the
		// server may hold the account for a mint that will not begin.
		if inserted {
			m.dropGoogleTokenReservation(ctx, reservation)
		}
		return googleTokenReservation{}, err
	}
	reservation.committed = true
	return reservation, nil
}

// boundGoogleTokenHold has PostgreSQL itself end tx, a transaction that locks an account or its row,
// once one of its statements has run for 15 seconds or it has waited 15 seconds for the next one,
// whatever becomes of this process or its connection: a COMMIT that never arrives would otherwise
// hold the account for as long as the server keeps the session. Both settings are local to tx, and
// both exist on a server older than PostgreSQL 17, which has no transaction_timeout. Neither ends a
// COMMIT that has arrived, since PostgreSQL turns statement_timeout off for it: while the server's
// disk or a synchronous standby holds that COMMIT up, a release of the account is refused.
func boundGoogleTokenHold(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '15s', true), set_config('idle_in_transaction_session_timeout', '15s', true)`); err != nil {
		return fmt.Errorf("bound the hold of a Google service account: %w", err)
	}
	return nil
}

type googleAccountTokenReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// checkGoogleAccountBundle refuses names, one request's, where two of them use one Google account
// that a one-live-token secret protects or that a live token or a reserved mint holds
// (ErrDuplicateGoogleAccount). duplicate is then the first of the two.
func checkGoogleAccountBundle(ctx context.Context, db googleAccountTokenReader, set *policy.Set, names []string, requester func() (policy.Requester, error)) (duplicate string, err error) {
	if len(names) < 2 {
		return "", nil
	}
	first := make(map[string]string)
	for _, name := range names {
		served := set.Secrets[name]
		account := served.GoogleAccount
		if account == "" {
			continue
		}
		other := first[account]
		if other == "" {
			first[account] = name
			continue
		}
		if !served.OneLiveToken && !set.Secrets[other].OneLiveToken {
			err := googleTokenHold(db.QueryRow(ctx, readGoogleTokenHold, account))
			switch {
			case err == nil:
				continue
			case !errors.Is(err, ErrAccountTokenPending) && !errors.Is(err, ErrAccountTokenLive):
				return "", err
			}
		}
		caller, err := requester()
		if err != nil {
			return "", err
		}
		left, err := set.Evaluate(other, caller)
		if err != nil {
			return "", err
		}
		right, err := set.Evaluate(name, caller)
		if err != nil {
			return "", err
		}
		if left.Outcome != policy.Deny && right.Outcome != policy.Deny {
			return other, fmt.Errorf("%w: %s and %s; request one at a time, each once no token of the account is live", ErrDuplicateGoogleAccount, other, name)
		}
	}
	return "", nil
}

// dropGoogleTokenReservation deletes reservation's row, whether or not its release has confirmed
// it. Without PostgreSQL's answer to the reservation's COMMIT it takes the account's lock first, so
// a COMMIT that the server has yet to apply ends before the delete reads: without the wait the
// delete would find no row and the COMMIT would leave one. A committed reservation's row is there
// to delete, so its delete waits for no other holder of that lock. It runs after ctx is cancelled
// too, under its own bound, and a row it cannot delete lapses at its expiry. That bound ends the
// broker's wait alone, so the transaction takes boundGoogleTokenHold's limits as well.
func (m *Machine) dropGoogleTokenReservation(ctx context.Context, reservation googleTokenReservation) {
	if reservation.id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	// READ COMMITTED, whatever the pool's default, so the delete reads what the transaction it
	// waited for left.
	err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := boundGoogleTokenHold(ctx, tx); err != nil {
			return err
		}
		if !reservation.committed {
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+googleTokenLockKey+`)`, reservation.account); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `delete from google_account_live_tokens where account = $1 and reservation_id = $2`,
			reservation.account, reservation.id)
		return err
	})
	if err != nil {
		m.logger().Warn("broker: could not clear an undelivered Google token reservation", "error", err)
	}
}

func (m *Machine) endTokenRefusedGrant(ctx context.Context, checked grantRelease, grantID string, reason error) error {
	tx, err := m.beginFenced(ctx, checked.set, false)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked int
	err = tx.QueryRow(ctx, `select 1 from grants where id = $1 and enrollment_id = $2 for update`, grantID, checked.enrollmentID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrGrantNotLive
	}
	if err != nil {
		return err
	}
	return tx.finish(ctx, m.endGrant(ctx, tx, grantID, reason))
}

func (m *Machine) confirmGoogleToken(ctx context.Context, tx pgx.Tx, grantID string, released releasedName) error {
	reservation := released.reservation
	if reservation.id == "" {
		return nil
	}
	now := m.clock().Now()
	if !released.expires.After(now) || released.expires.After(now.Add(time.Hour+time.Minute)) {
		return fmt.Errorf("%w: Google token expiry %s is outside the mint window at broker time %s",
			ErrMintFailed, released.expires.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano))
	}
	expiry := released.expires.Truncate(time.Microsecond)
	if expiry.Before(released.expires) {
		expiry = expiry.Add(time.Microsecond)
	}
	var held int
	err := tx.QueryRow(ctx, `select 1 from google_account_live_tokens where account = $1 and reservation_id = $2 for update nowait`,
		reservation.account, reservation.id).Scan(&held)
	switch {
	case store.IsLockNotAvailable(err):
		return errGoogleTokenBusy
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	updated, err := tx.Exec(ctx, `update google_account_live_tokens set released = true, expires_at = $4
		where account = $1 and grant_id = $2 and reservation_id = $3 and not released
			and expires_at > statement_timestamp() and $4 > statement_timestamp()`,
		reservation.account, grantID, reservation.id, expiry)
	if err != nil {
		return err
	}
	if updated.RowsAffected() != 1 {
		return fmt.Errorf("%w: the mint reservation or token expired before release", ErrMintFailed)
	}
	return nil
}

var errGoogleTokenBusy = errors.New("a writer holds a reserved Google account's row")

func (m *Machine) awaitGoogleTokens(ctx context.Context, read []releasedName) error {
	for _, released := range read {
		reservation := released.reservation
		if reservation.id == "" {
			continue
		}
		err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := boundGoogleTokenHold(ctx, tx); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select 1 from google_account_live_tokens where account = $1 and reservation_id = $2 for update`,
				reservation.account, reservation.id)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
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
// (gitHubValue), for a release that minted it and hands it to nobody: one that failed, a value
// minted for a check that no pod's proxy took (handOff), and a hand-off the proxy did not spend
// (HandedValues.GiveBack). A stored value, a name a session's release read the metadata of and
// minted nothing for, a value of a type with no GiveBack, and a scope's token (mintedFrom.scope),
// which other releases of its scope hand out, are left as they are: a release that fails while it
// holds its scope's token revokes nothing another grant spends. It runs in the background,
// detached from ctx, and the release answers at once: nothing the release answers depends on it,
// and a give-back that waited on GitHub, up to its bound for each installation of each value,
// could hold a session's release past the time its client gives the call. Each GiveBack bounds
// its own revokes; one a stopping broker cuts short leaves its token to lapse.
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
		m.dropGoogleTokenReservation(ctx, released.reservation)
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

// releasedNames is every name a read answered, in the grant's own name order: what the
// grant.used row records as having left the broker.
func releasedNames(read []releasedName) []string {
	names := make([]string, len(read))
	for i, released := range read {
		names[i] = released.name
	}
	return names
}

var errPolicyHeadBusy = errors.New("a policy writer holds the policy head")

const (
	releaseFactAge    = 10 * time.Second
	releaseCheckTries = 3
)

// ReleaseLateMessage is logged, at ERROR, once for each release whose grant.used row committed but
// whose COMMIT answered after the moment its checks held to (auditGrantUsed): releaseFactAge after
// the start of its last recipient check, or the end of the grant, of the session's lease or of the
// legacy owner's hard deadline, if that came first, by the broker's clock. Its fields are those of
// ReleasedMessage, and audit_id=<the grant.used row's id>. That release hands nothing over and gives
// back what it minted, so the row it names stands for a release that delivered nothing.
const ReleaseLateMessage = "broker: a release committed its grant.used row after the moment its checks held to and hands nothing over"

var (
	errReleaseMoved      = errors.New("a row the recipient check rested on changed before its fence")
	errReleaseLate       = errors.New("the recipient check ended after the moment its facts held to")
	errEnrollmentRowBusy = errors.New("a writer holds the enrollment's row")
	errPersonKeyBusy     = errors.New("a writer holds the sign-in key of the recipient's person")
)

func (m *Machine) beginReleaseFenced(ctx context.Context, set *policy.Set) (*fencedTx, error) {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	fenced := false
	defer func() {
		if !fenced {
			_ = tx.Rollback(ctx)
		}
	}()
	var held int
	if err = boundReleaseFence(ctx, tx); err == nil {
		err = tx.QueryRow(ctx, `select 1 from policy_head where singleton for share skip locked`).Scan(&held)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = errPolicyHeadBusy
	}
	if err == nil {
		err = m.fence(ctx, tx, set, true)
	}
	if err != nil {
		return nil, err
	}
	fenced = true
	return &fencedTx{Tx: tx, m: m}, nil
}

func boundReleaseFence(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('lock_timeout', '10ms', true), set_config('statement_timeout', $1, true)`,
		strconv.FormatInt(releaseFactAge.Milliseconds(), 10))
	return err
}

func (m *Machine) awaitPolicyHead(ctx context.Context) error {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = store.SharePolicyHead(ctx, tx)
	return err
}

func lockTimedOut(err error) bool {
	var failed interface{ SQLState() string }
	return errors.As(err, &failed) && failed.SQLState() == "55P03"
}

func statementTimedOut(err error) bool {
	var failed interface{ SQLState() string }
	return errors.As(err, &failed) && failed.SQLState() == "57014"
}

func (m *Machine) awaitAuditLocks(ctx context.Context, read []releasedName) error {
	locks := []string{
		`lock table policy_head in row share mode`,
		`lock table policy_revisions in access share mode`,
		`lock table grants in row share mode`,
		`lock table enrollments in row share mode`,
		`lock table broker_serving in access share mode`,
		`lock table person_signins in access share mode`,
		`lock table replaced_person_subjects in access share mode`,
		`lock table audit in row exclusive mode`,
	}
	if slices.ContainsFunc(read, func(released releasedName) bool { return released.reservation.id != "" }) {
		locks = append(locks, `lock table google_account_live_tokens in row exclusive mode`)
	}
	for _, lock := range locks {
		err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, lock)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type releaseVersions struct {
	grants      map[string]string
	enrollments map[string]string
	persons     []recipientPerson
}

type recipientPerson struct{ person, issuer, subject string }

const enrollmentFacts = `(to_jsonb(e) - 'lease_expires_at')::text`

func readReleaseVersions(ctx context.Context, q rowQuerier, grants map[string]string) (releaseVersions, error) {
	held := releaseVersions{grants: map[string]string{}, enrollments: map[string]string{}}
	for _, id := range slices.Sorted(maps.Keys(grants)) {
		var version, enrollment string
		err := q.QueryRow(ctx, `select xmin::text, enrollment_id::text from grants where id=$1`, id).Scan(&version, &enrollment)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && enrollment != grants[id] {
			return releaseVersions{}, ErrGrantNotLive
		}
		if err != nil {
			return releaseVersions{}, err
		}
		held.grants[id] = version
	}
	persons := map[recipientPerson]bool{}
	for _, id := range slices.Sorted(maps.Values(grants)) {
		if _, read := held.enrollments[id]; read {
			continue
		}
		var facts string
		var recipient *podperson.Recipient
		err := q.QueryRow(ctx, `select `+enrollmentFacts+`, e.managed_recipient from enrollments e where e.id=$1`, id).Scan(&facts, &recipient)
		if errors.Is(err, pgx.ErrNoRows) {
			return releaseVersions{}, ErrGrantNotLive
		}
		if err != nil {
			return releaseVersions{}, err
		}
		held.enrollments[id] = facts
		if recipient != nil && !recipient.IsEngineering() {
			persons[recipientPerson{recipient.Owner, recipient.OwnerIssuer, recipient.OwnerSubject}] = true
		}
	}
	held.persons = slices.SortedFunc(maps.Keys(persons), func(a, b recipientPerson) int {
		return cmp.Or(cmp.Compare(a.person, b.person), cmp.Compare(a.issuer, b.issuer), cmp.Compare(a.subject, b.subject))
	})
	return held, nil
}

func (m *Machine) holdPersons(ctx context.Context, tx pgx.Tx, held releaseVersions) error {
	reads := oauthstore.WithTx(ctx, tx)
	for _, p := range held.persons {
		locked, err := store.TryLockPersonShared(ctx, tx, p.person)
		if err != nil {
			return err
		}
		if !locked {
			return errPersonKeyBusy
		}
		subject, err := m.Store.LiveVerifiedSubject(reads, p.person, p.issuer)
		if err != nil {
			return err
		}
		replaced, err := m.Store.PersonSubjectReplaced(reads, p.person, p.issuer, p.subject)
		if err != nil {
			return err
		}
		if subject == "" || subject != p.subject || replaced {
			return podperson.ErrManagedPodUnverified
		}
	}
	return nil
}

func holdEnrollments(ctx context.Context, tx pgx.Tx, held releaseVersions) (bool, error) {
	same := true
	for _, id := range slices.Sorted(maps.Keys(held.enrollments)) {
		var facts string
		err := tx.QueryRow(ctx, `select `+enrollmentFacts+` from enrollments e where e.id=$1 for share nowait`, id).Scan(&facts)
		switch {
		case store.IsLockNotAvailable(err):
			return false, errEnrollmentRowBusy
		case errors.Is(err, pgx.ErrNoRows):
			return false, ErrGrantNotLive
		case err != nil:
			return false, err
		}
		same = same && facts == held.enrollments[id]
	}
	return same, nil
}

func holdGrants(ctx context.Context, tx pgx.Tx, grants map[string]string, held releaseVersions) (bool, error) {
	ids := slices.Sorted(maps.Keys(grants))
	same := true
	for _, id := range ids {
		var version string
		err := tx.QueryRow(ctx, `select xmin::text from grants where id=$1 for share nowait`, id).Scan(&version)
		switch {
		case store.IsLockNotAvailable(err):
			return false, errGrantRowBusy
		case errors.Is(err, pgx.ErrNoRows):
			return false, ErrGrantNotLive
		case err != nil:
			return false, err
		}
		same = same && version == held.grants[id]
	}
	for _, id := range ids {
		if err := grantReleaseLive(ctx, tx, id, grants[id]); err != nil {
			return false, err
		}
	}
	return same, nil
}

func (m *Machine) liveUntil(ctx context.Context, tx pgx.Tx, grants map[string]string, legacyUntil, deadline time.Time) (time.Time, error) {
	var legacy *time.Time
	if !legacyUntil.IsZero() {
		legacy = &legacyUntil
	}
	var left *float64
	err := tx.QueryRow(ctx, `select extract(epoch from min(least(g.expires_at, $2::timestamptz,
			case when e.lease_expires_at > clock_timestamp() then e.lease_expires_at end)) - clock_timestamp())::float8
		from grants g join enrollments e on e.id = g.enrollment_id where g.id = any($1::text[]::uuid[])`,
		slices.Sorted(maps.Keys(grants)), legacy).Scan(&left)
	now := m.clock().Now()
	if err != nil {
		return time.Time{}, err
	}
	if left != nil {
		if until := now.Add(time.Duration(*left * float64(time.Second))); until.Before(deadline) {
			return until, nil
		}
	}
	return deadline, nil
}

func (m *Machine) awaitEnrollmentWriters(ctx context.Context, grants map[string]string) error {
	for _, enrollment := range slices.Compact(slices.Sorted(maps.Values(grants))) {
		err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select 1 from enrollments where id=$1 for share`, enrollment); err != nil {
				return err
			}
			for _, id := range slices.Sorted(maps.Keys(grants)) {
				if grants[id] != enrollment {
					continue
				}
				if err := grantReleaseLive(ctx, tx, id, enrollment); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Machine) awaitPersonKeys(ctx context.Context, held releaseVersions) error {
	for _, p := range held.persons {
		err := pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			return store.LockPersonShared(ctx, tx, p.person)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Machine) checkThenFence(ctx context.Context, grants map[string]string, read []releasedName, verify func(context.Context) error, fence func(context.Context, releaseVersions, time.Time) error) error {
	ids := slices.Sorted(maps.Keys(grants))
	var err error
	for try := 1; ; try++ {
		for _, id := range ids {
			if err := m.awaitGrantWriters(ctx, id, grants[id]); err != nil {
				return err
			}
		}
		var held releaseVersions
		held, err = m.checkOnce(ctx, grants, verify, fence)
		if !checkAgain(ctx, err) {
			return err
		}
		if try == releaseCheckTries {
			break
		}
		if err := m.awaitFenceWriters(ctx, err, grants, held, read); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: the recipient check and its fence did not agree in %d tries, the last for this reason: %v", podperson.ErrClusterUnavailable, releaseCheckTries, err)
}

func (m *Machine) checkOnce(ctx context.Context, grants map[string]string, verify func(context.Context) error, fence func(context.Context, releaseVersions, time.Time) error) (releaseVersions, error) {
	deadline := m.clock().Now().Add(releaseFactAge)
	held, err := readReleaseVersions(ctx, m.Store.Pool, grants)
	if err != nil {
		return held, err
	}
	checking, cancel := m.clock().WithDeadline(ctx, deadline)
	err = verify(checking)
	cut := checking.Err() != nil
	cancel()
	switch {
	case ctx.Err() != nil:
		return held, ctx.Err()
	case err != nil && !cut:
		return held, err
	case cut || !m.clock().Now().Before(deadline):
		return held, errReleaseLate
	}
	return held, fence(ctx, held, deadline)
}

func checkAgain(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	for _, again := range []error{errReleaseMoved, errReleaseLate, errGrantRowBusy, errEnrollmentRowBusy, errPersonKeyBusy, errPolicyHeadBusy, errGoogleTokenBusy} {
		if errors.Is(err, again) {
			return true
		}
	}
	return lockTimedOut(err) || statementTimedOut(err)
}

func (m *Machine) awaitFenceWriters(ctx context.Context, err error, grants map[string]string, held releaseVersions, read []releasedName) error {
	switch {
	case errors.Is(err, errEnrollmentRowBusy):
		return m.awaitEnrollmentWriters(ctx, grants)
	case errors.Is(err, errPersonKeyBusy):
		return m.awaitPersonKeys(ctx, held)
	case errors.Is(err, errPolicyHeadBusy):
		return m.awaitPolicyHead(ctx)
	case errors.Is(err, errGoogleTokenBusy):
		return m.awaitGoogleTokens(ctx, read)
	case lockTimedOut(err):
		return m.awaitAuditLocks(ctx, read)
	}
	return nil
}

// auditGrantUsed writes the one grant.used row a release writes and then its ReleasedMessage
// line, both holding the fields use records beside the reason of the grant's request
// (grantUse.recorded). The row says the values did leave the broker, so each caller writes it
// last, once everything that release hands over is minted and recorded.
//
// It is the fence of the release's last check of its recipient (auditRelease). held is what the
// release read, holding nothing, just before that check began (readReleaseVersions): the version
// of the grant's row, the enrollment's row without its lease's end, which a renewal moves at each
// call, and the person a managed Pod's recipient names. deadline is releaseFactAge after the check
// began, the age past which no fact the check read is trusted; once it has passed, this begins
// nothing and answers errReleaseLate.
//
// The row is written in one short READ COMMITTED transaction whose first statement sets
// lock_timeout to 10 milliseconds and statement_timeout to releaseFactAge (boundGoogleTokenHold
// sets the second to its own bound where the release reserved a Google account), and which waits
// for no row's lock. It takes, in this order: the policy head for share, comparing it with the set
// the release captured and needing its shared full validation too (fence), so a head that moved
// while the values were read or minted, or an observation PolicyAgeLimit old, answers
// errPolicyBehind or policy.ErrPolicyStale; the sign-in key of the person a managed Pod's
// recipient names, for share (store.TryLockPersonShared), under which it reads again that the
// person's live verified sign-ins agree on the recipient's provider subject and that the subject
// was not replaced, answering podperson.ErrManagedPodUnverified otherwise, since every writer of
// those rows takes that key first (store.LockPerson); the enrollment's row for share; the stored
// values checked against the live policy (recheckStoredSources), whose end of the grant commits in
// this transaction; and the grant's row for share. With those held it reads that the grant is
// unrevoked, unexpired and still held by the enrollment the release read, and that the enrollment
// is unrevoked and its lease live by enrollment_lease_live's rule (grantReleaseLive), answering
// ErrGrantNotLive otherwise, and then that the grant's row and the enrollment's are the ones held
// names, answering errReleaseMoved otherwise, so a write that committed during the check sends
// the release back to check again. Then it takes each reserved Google account's row for update and
// confirms its token. A row or a key another transaction holds answers errPolicyHeadBusy,
// errPersonKeyBusy, errEnrollmentRowBusy, errGrantRowBusy or errGoogleTokenBusy, and a table lock
// it cannot take in 10 milliseconds SQLSTATE 55P03, each with nothing written; the caller waits for
// that writer outside any transaction and checks the recipient again, at most releaseCheckTries
// times in all, and then answers podperson.ErrClusterUnavailable.
//
// It reads how long the grant, the lease and legacyUntil, the legacy owner's hard deadline (zero
// for a release of no legacy Pod), have left by clock_timestamp(), and holds the release to the
// first of their ends and deadline by the broker's clock (liveUntil). It inserts the row only
// where the grant and its enrollment are live and legacyUntil is ahead at the insert's own moment
// (auditLiveUse), and then rolls back, answering ErrGrantNotLive or errReleaseLate, once the legacy
// owner's deadline has passed by the clock legacyOwnerEnded reads or the moment it holds to has.
//
// Its COMMIT is the release's moment of authority: a revoke or an end that commits before it
// refuses the release, and one that commits after it does not take back what the release hands
// over. Once the COMMIT has answered it reads only clocks: a COMMIT that answered after the moment
// the release holds to, after the legacy owner's deadline or after ctx ended hands nothing over,
// answers podperson.ErrClusterUnavailable, or ErrGrantNotLive past the legacy owner's deadline,
// and logs ReleaseLateMessage with the committed row's id, and the caller gives back what it
// minted. The released line follows the commit otherwise, so a release whose row or commit failed
// logs nothing.
func (m *Machine) auditGrantUsed(ctx context.Context, grantID string, checked grantRelease, use grantUse, read []releasedName, legacyUntil time.Time, held releaseVersions, deadline time.Time) error {
	fields := use.recorded(checked.reason)
	if revision := revisionText(checked.set.Head.Revision); revision != "" {
		fields = append(fields, recordedField{"policy_revision", revision})
	}
	detail := make(auditDetail, len(fields))
	attrs := make([]any, 0, 8+2*len(fields))
	attrs = append(attrs, "grant", grantID, "request", checked.requestID, "enrollment", checked.enrollmentID)
	for _, field := range fields {
		detail[field.key] = field.value
		attrs = append(attrs, field.key, field.value)
	}
	if !m.clock().Now().Before(deadline) {
		return errReleaseLate
	}
	tx, err := m.beginReleaseFenced(ctx, checked.set)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if m.legacyOwnerEnded(legacyUntil) {
		return ErrGrantNotLive
	}
	if slices.ContainsFunc(read, func(released releasedName) bool { return released.reservation.id != "" }) {
		if err := boundGoogleTokenHold(ctx, tx); err != nil {
			return err
		}
	}
	if err := m.holdPersons(ctx, tx.Tx, held); err != nil {
		return err
	}
	sameEnrollments, err := holdEnrollments(ctx, tx.Tx, held)
	if err != nil {
		return err
	}
	if err := m.recheckStoredSources(ctx, tx, grantID, checked.granted); err != nil {
		return tx.finish(ctx, err)
	}
	grants := map[string]string{grantID: checked.enrollmentID}
	sameGrants, err := holdGrants(ctx, tx.Tx, grants, held)
	if err != nil {
		return err
	}
	if !sameEnrollments || !sameGrants {
		return errReleaseMoved
	}
	for _, released := range read {
		if err := m.confirmGoogleToken(ctx, tx, grantID, released); err != nil {
			return err
		}
	}
	until, err := m.liveUntil(ctx, tx.Tx, grants, legacyUntil, deadline)
	if err != nil {
		return err
	}
	used, err := auditLiveUse(ctx, tx.Tx, grantID, checked, detail, legacyUntil)
	if err != nil {
		return err
	}
	if m.legacyOwnerEnded(legacyUntil) {
		return ErrGrantNotLive
	}
	if !m.clock().Now().Before(until) {
		return errReleaseLate
	}
	if err := tx.commit(ctx); err != nil {
		return err
	}
	if late := m.releaseLate(ctx, legacyUntil, until); late != nil {
		m.logger().Error(ReleaseLateMessage, append(attrs, "audit_id", used)...)
		return late
	}
	m.logger().Info(ReleasedMessage, attrs...)
	return nil
}

func (m *Machine) releaseLate(ctx context.Context, legacyUntil, until time.Time) error {
	switch {
	case m.legacyOwnerEnded(legacyUntil):
		return fmt.Errorf("%w: the legacy owner's hard deadline passed before the release's commit answered", ErrGrantNotLive)
	case ctx.Err() != nil, !m.clock().Now().Before(until):
		return fmt.Errorf("%w: the release's commit answered after the moment its checks held to", podperson.ErrClusterUnavailable)
	}
	return nil
}

var errGrantRowBusy = errors.New("a writer holds the grant's row")

func (m *Machine) awaitGrantWriters(ctx context.Context, grantID, enrollmentID string) error {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from grants where id=$1 for share`, grantID); err != nil {
		return err
	}
	return grantReleaseLive(ctx, tx, grantID, enrollmentID)
}

// AirlockHandoffLive is the proxy's last check of a request before the credential leaves with it:
// grants maps each grant of the request to the enrollment that holds it, and verify checks the
// request's recipient. It runs as a release's last check does (auditRelease), at most
// releaseCheckTries times. Each try waits for every writer that holds the row of a grant of
// grants, such as a revoke that has not committed, one grant at a time in a transaction of its
// own (awaitGrantWriters), so it never holds one grant's row while it waits for another's; reads,
// holding nothing, the versions its fence compares (readReleaseVersions); runs verify under a
// deadline releaseFactAge after the try began; and then fences (grantsUnheldLive). A verify that
// answered after that deadline, and a fence that met a row or a key a writer held, a row that
// changed since the try began or a passed deadline, send it to wait for that writer holding
// nothing and to try again; after the last try it answers podperson.ErrClusterUnavailable.
// Otherwise it answers verify's error, or ErrGrantNotLive unless every grant is unrevoked,
// unexpired by the database's clock and still held by its enrollment, and that enrollment is
// unrevoked with a live lease. It writes nothing. The fence can still wait for a connection of the
// pool, so a caller whose verify reads a clock reads it again once this answers.
func (m *Machine) AirlockHandoffLive(ctx context.Context, grants map[string]string, verify func(context.Context) error) error {
	return m.checkThenFence(ctx, grants, nil, func(context.Context) error { return nil }, func(ctx context.Context, held releaseVersions, deadline time.Time) error {
		return m.grantsUnheldLive(ctx, grants, held, deadline, verify)
	})
}

// grantsUnheldLive is a hand-over's fence: in one READ COMMITTED transaction that waits for no
// row's lock (grantsUnheld), it takes, as auditGrantUsed does and in its order, the sign-in key of
// each person held names, reading that person's sign-ins again, each enrollment's row and each
// grant's row for share, and reads each grant as grantReleaseLive does. A row or a key a writer
// holds answers its busy error, a row that changed since held was read errReleaseMoved, and a
// COMMIT that answered once deadline, or the end of a grant or of its lease, had passed by the
// broker's clock errReleaseLate.
func (m *Machine) grantsUnheldLive(ctx context.Context, grants map[string]string, held releaseVersions, deadline time.Time, verify func(context.Context) error) error {
	if !m.clock().Now().Before(deadline) {
		return errReleaseLate
	}
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	until, err := m.grantsUnheld(ctx, tx, grants, held, deadline)
	if err != nil {
		return err
	}
	if err := verify(ctx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if !m.clock().Now().Before(until) {
		return errReleaseLate
	}
	return nil
}

// grantsUnheld is grantsUnheldLive's reads in tx, bounded as a release's fence is
// (boundReleaseFence). It answers the moment the grants and their leases end by the broker's
// clock, or deadline where that comes first.
func (m *Machine) grantsUnheld(ctx context.Context, tx pgx.Tx, grants map[string]string, held releaseVersions, deadline time.Time) (time.Time, error) {
	if err := boundReleaseFence(ctx, tx); err != nil {
		return time.Time{}, err
	}
	if err := m.holdPersons(ctx, tx, held); err != nil {
		return time.Time{}, err
	}
	sameEnrollments, err := holdEnrollments(ctx, tx, held)
	if err != nil {
		return time.Time{}, err
	}
	sameGrants, err := holdGrants(ctx, tx, grants, held)
	if err != nil {
		return time.Time{}, err
	}
	if !sameEnrollments || !sameGrants {
		return time.Time{}, errReleaseMoved
	}
	return m.liveUntil(ctx, tx, grants, time.Time{}, deadline)
}

const grantAndLeaseLive = `g.enrollment_id=e.id and g.revoked_at is null and (g.expires_at is null or g.expires_at > clock_timestamp())
	and e.revoked_at is null and (e.lease_expires_at > clock_timestamp() or coalesce(e.lease_expires_at > broker_outage_since(clock_timestamp()), false))`

func grantReleaseLive(ctx context.Context, q rowQuerier, grantID, enrollmentID string) error {
	var live bool
	err := q.QueryRow(ctx, `select `+grantAndLeaseLive+` from grants g, enrollments e where g.id=$1 and e.id=$2`, grantID, enrollmentID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
		return ErrGrantNotLive
	}
	return err
}

func auditLiveUse(ctx context.Context, tx pgx.Tx, grantID string, checked grantRelease, detail auditDetail, legacyUntil time.Time) (int64, error) {
	var until *time.Time
	if !legacyUntil.IsZero() {
		until = &legacyUntil
	}
	var id int64
	err := tx.QueryRow(ctx, `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
		select 'grant.used', e.id, $3::uuid, g.id, $4::text, $5::jsonb from grants g, enrollments e
		where g.id=$1 and e.id=$2 and `+grantAndLeaseLive+` and ($6::timestamptz is null or $6::timestamptz > clock_timestamp())
		returning id`, grantID, checked.enrollmentID, checked.requestID, sessionActor(checked.enrollmentID), detail, until).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrGrantNotLive
	}
	return id, err
}
