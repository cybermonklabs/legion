// packages/envoy/internal/cipher/requests/machine_read.go
// machine_read.go holds requests.Machine's read-model methods: queries the API's GET handlers
// and the value-release path use, as opposed to machine_state.go's write/decision/transition
// methods.
package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// MintFailedMessage is logged, at ERROR, each time a type secret's minter fails a release,
// followed by name=<the secret's name>, type=<its type>, class=<secrets.MintErrorClass of the
// error>, attempts=<secrets.MintAttempts of the error: the attempts the upstream call the mint
// failed at made, 1 to 3, and 0 for a failure that was no call's> and error=<the minter's
// message>, which never holds the stored value or a token. The session's answer is 502
// MINT_FAILED; this line is the operator's. A mint whose release's caller went away before it
// failed (context.Canceled) writes no line: that is the caller's leaving and no failure of the
// upstream or of the broker, the call it cut short is counted cancelled in
// broker_mint_attempts_total, and the route answers 503 REQUEST_ENDED. A minter's refusal of the
// stored value (secrets.ErrMintStoredValue, class stored-value) writes this line whoever waits,
// since the minter makes it before any call and it holds for every release of that value. A mint
// whose release passed its request bound (context.DeadlineExceeded) waited on an upstream too
// slow to answer: it writes this line, of class upstream.
const MintFailedMessage = "broker: mint failed"

// TrailingLineEndingRemovedMessage is logged, at INFO, in release, each time the line-ending rule
// (policy.TrimLineEnding) changed a value the broker read from the store, followed by
// name=<the secret's name> and nothing else: no grant, which release is given none of, and no
// part of any value. It is the operator's line for reading which secrets the rule reaches.
const TrailingLineEndingRemovedMessage = "broker: a stored value's trailing line ending was removed"

// NarrowingRefusedMessage is logged, at WARN, each time a GitHub profile's scope is refused for
// what it names (secrets.ErrMintNarrowingRefused: its permissions cut to what an installation
// holds leave none, or GitHub's 422 to its token request), which happens in two places. A
// release's refusal is one (422 PROFILE_MINT_REFUSED), which carries grant=, enrollment=,
// name=<the profile's name> and error=. Create's check before an approval is the other
// (profile_check.go): every refusal it makes before anybody is asked to approve the request,
// which carries enrollment=, name= and error= and no grant= key at all, since no grant exists and
// the refusal is why none will. Neither case holds a value or a token in any key. A refused
// scope the profiles file or the caller fixes, not a mint failure the operator acts on in the App.
const NarrowingRefusedMessage = "broker: narrowing refused"

// ProfilePermissionLeftOutMessage is logged, at WARN, when a release of a GitHub profile starts
// leaving an entry out: the cut of the profile's permissions to what an installation holds
// (secrets.Minted.LeftOut) leaves out an entry this machine has not logged as left out for that
// profile and account. It is followed by name=<the profile's name>, account=<the account> and
// permission=<the entry: the permission, or the permission and the level the installation does
// not hold, as permission:level>. It is a line of a change and not of a release (noteLeftOut):
// the releases after it that leave the same entry out write nothing, until one that no longer
// does writes ProfilePermissionNoLongerLeftOutMessage. A broker process starts having logged
// nothing, so it writes this line again at its first release that leaves the entry out. The token
// was released without it, and every release's answer names it (Release.GitHubLeftOut), whether
// or not that release wrote this line. The App's owner grants it on that account, or the profiles
// file stops asking for it.
const ProfilePermissionLeftOutMessage = "broker: a profile's permission was left out, since the installation does not hold it"

// ProfilePermissionNoLongerLeftOutMessage is logged, at INFO, once when an entry
// ProfilePermissionLeftOutMessage was logged for stops being left out: a release of the profile
// mints for that account and the cut no longer leaves the entry out, since the installation holds
// it now or the profile no longer asks for it. A release that asks for less than the profile, as
// a read-only github_app field does (narrowedServed), says nothing of an entry it did not ask
// for. It is followed by the same name=, account= and permission= as that line. The machine
// forgets the entry, so a release that leaves it out again writes ProfilePermissionLeftOutMessage
// again.
const ProfilePermissionNoLongerLeftOutMessage = "broker: a profile's permission is no longer left out"

// PendingLeftOutMessage is logged, at WARN, once for each pending record PendingForApprover
// leaves out of an approver's list because its signed record does not verify for this broker:
// most often "aud does not match", from a request signed for another BROKER_PUBLIC_URL, after
// the public URL changed while it waited or when a second broker shares this database. It names
// the record id and the reason. Every other record of the list is listed and can be decided. An
// expired record a list that asks for states leaves out is not logged (PendingForApprover says
// why).
// A request whose record is signed for another broker address stays off every list here, and
// Create ends it on its session's next ask of this broker for one of its names that writes a
// request, pending or decided at once, or that a live grant answers, whatever its age beside a
// request of this broker (RequestEndedBrokerMovedMessage), while its deadline has not passed. An
// ask Create refuses before it writes a request ends nothing, and a request that no valid ask
// reaches before its deadline is expired by the sweep.
const PendingLeftOutMessage = "broker: a pending request's record does not verify for this broker; it is left out of the pending list"

// GrantLeftOutMessage is logged, at WARN, once for each per-key grant GrantsForApprover leaves
// out of a person's grant list because its request's record does not verify for this broker
// (ErrGrantChainInvalid): most often "aud does not match", from a request signed for another
// BROKER_PUBLIC_URL, after the public URL changed or when a second broker shares this database.
// It names the grant, its record id and the reason. Every other grant of the list is listed and
// can be revoked. It is written again only for a grant left out again past the later of the
// grant's expiry and leftOutRetention after the last list that left it out (leaveOutGrant).
const GrantLeftOutMessage = "broker: a per-key grant's record does not verify for this broker; it is left out of the grant list"

// RequestEndedBrokerMovedMessage is logged, at INFO, once for each pending request Create ends
// because its record is signed for another broker address (signedForAnotherBroker): its session
// asked a broker of another BROKER_PUBLIC_URL that shares this database, or this broker before
// its public URL changed, and asks again here, where no person and no judge could decide the
// request it left waiting (PendingLeftOutMessage). It is written once the transaction that ended
// the request has committed, beside the request.cancelled grant-log line of the same end, so a
// Create that rolls back or whose commit fails writes none. It carries request=<the ended
// request's id>, record_id=<its credential-request record's id>, new_request=<the request the
// session is referred to now: the one Create made, granted, denied or pending, the oldest pending
// request of this broker it kept and coalesced onto or refused the ask with ErrRequestPending
// for, or, for an ask a live grant answered (reuseLiveGrant), the request of that grant> and
// enrollment=<the enrollment that asked>, and nothing else. Each is an id, so the line holds no
// secret value, no token and no request object.
const RequestEndedBrokerMovedMessage = "broker: a pending request's record is signed for another broker address; it is ended, and its session's new request replaces it"

// GrantChainInvalidMessage is logged, at WARN, each time a release finds that a grant's whole
// approval chain no longer verifies (ErrGrantChainInvalid, chainVerdict), in one of three
// places, which at= names: values, the session's own release (Values), which the session is
// answered GRANT_CHAIN_INVALID for; airlock, the airlock proxy's read of the values it swaps in
// (AirlockValues), which the proxy answers the same; and reuse, Create's check of a live grant it
// would hand back for the same names (reuseLiveGrant), which passes that grant over for the next
// newest and, with none left, asks afresh. Most often the grant's record was signed for another
// BROKER_PUBLIC_URL ("aud does not match"): a broker of another address that shares this database
// made the grant, or this broker did before its public URL changed, and the grant's session asks
// here now, its enrollment having adopted the grant (enroll.go, adopt). So these lines count each
// release such a session was refused and each such grant its next ask passed over. It carries
// grant=<the grant's id>, record_id=<the credential-request record its chain rests on>,
// enrollment=<the enrollment that holds the grant: the grant's own>, at= and reason=<the error's
// text, which names the link of the chain that failed>, and nothing else: no secret value, no
// token and no request object. A database failure inside the chain check (grantAuthority: reading
// the grant, its record or its decisions) writes no such line, since it is no failed chain, and
// the release answers that error as it is. ApplyDecision's refusal of a record whose chain is
// broken is a decision and no release, and writes none either.
const GrantChainInvalidMessage = "broker: a grant's approval chain does not verify; it releases nothing"

// GrantApproverLapsedMessage is logged, at WARN, each time a release or a reuse refuses a grant a
// member of a group approver decided because the record's group does not admit that decider now
// (record.ApproverNotAdmittedError, which ChainVerifier.Verify alone answers; noteLapsedApprover):
// the group is stale or was never read, a lapsed grant, which writes no GrantChainInvalidMessage
// beside it; or the group is fresh and does not list the decider, which is a broken chain too and
// writes that line beside this one. It carries grant=, record_id=, secret=<the grant's names,
// comma-joined>, decider=<the login that decided>, group=<the group's address>, reason=decider is
// not a member now and at= (values, airlock or reuse), and nothing else: no value and no token.
const GrantApproverLapsedMessage = "group approval lapsed"

// noteLapsedApprover writes GrantApproverLapsedMessage for grant grantID, whose chain rests on
// recordID and which holds granted, refused at at, when err holds a
// record.ApproverNotAdmittedError, fresh or not, and writes nothing for any other error.
func (m *Machine) noteLapsedApprover(grantID, recordID, at string, granted []requestedSecret, err error) {
	var lapsed record.ApproverNotAdmittedError
	if !errors.As(err, &lapsed) {
		return
	}
	names := make([]string, len(granted))
	for i, g := range granted {
		names[i] = g.name
	}
	m.logger().Warn(GrantApproverLapsedMessage, "grant", grantID, "record_id", recordID, "secret", strings.Join(names, ","),
		"decider", lapsed.Login, "group", lapsed.Group, "reason", "decider is not a member now", "at", at)
}

// lapseOf is the error a release's or a reuse's lapsed line reads (noteLapsedApprover) when the
// policy's re-check refused the grant with refused: where the grant is refused (ErrGrantNotLive or
// ErrGrantChainInvalid) and its chain read a lapse, a group approval whose decider the record's
// group cannot admit now, that lapse, since the line follows the record's group whoever the policy
// routes the name to now; and refused otherwise, a database error among them.
func lapseOf(chain chainRead, refused error) error {
	if chain.err != nil && (errors.Is(refused, ErrGrantNotLive) || errors.Is(refused, ErrGrantChainInvalid)) {
		return chain.err
	}
	return refused
}

// Release is one release of a grant: the values the session may hold, when the grant expires,
// when the grant holds a name behind the airlock, how to reach the proxy that holds the rest,
// for each github-app profile whose permissions the cut to what an installation holds left
// something out of, each entry it left out, by profile name and account (secrets.Minted.LeftOut),
// and the target the grant's request signed, as record.Target.Locations builds it back from what
// request_secrets recorded.
type Release struct {
	Values        map[string]string
	Expires       *time.Time
	Airlock       *AirlockRelease                // nil when no granted name is behind the airlock
	GitHubLeftOut map[string]map[string][]string // nil when no cut left anything out
	// Locations is the grant's target as its request signed it, nil for a grant with no target.
	// A request that signs a target names one secret alone (record.validateDetails), so one
	// granted name holds it.
	Locations []string
}

// grantRelease is a live grant as checkRelease found it: the enrollment that holds it, the
// request it came of and the reason that request gave, when it expires, the names it was
// granted, and the policy snapshot its re-checks were made against, which the reads that follow
// mint from.
type grantRelease struct {
	enrollmentID, requestID, reason string
	expires                         *time.Time
	lifetime                        *int
	granted                         []requestedSecret
	set                             *policy.Set
	// facts are what Dispatch answered for this release, kept so the airlock's own reads
	// (channelLimit) ask it nothing a second time; enr is the enrollment they were read for, so
	// channelLimit can read them again once they aged past the bound.
	facts projectFacts
	enr   enrollmentRow
}

// checkRelease is every check a release of a grant makes before it reads a value, shared by
// Values and AirlockValues so that what the broker proxies and what it hands over are held to
// one rule. It re-checks the enrollment and the grant, re-verifies the grant's whole approval
// chain (chainVerdict, which logs a chain that fails, and noteLapsedApprover, which logs
// a group approval whose decider the group does not admit now), and — when the policy has
// changed since the grant's request was decided, any granted name is a service's
// (anyServiceOwned: the policy's version does not cover which service BROKER_SERVICES' accounts
// prove), any granted name carries a requesters tag (anyListed: an entry naming a service
// matches by those same accounts, and one naming a group by the group's members), any granted
// name is a group's (anyGroupOwned: the version does not cover the group's members), or the
// grant is a person's pod's (personPodGrant: the policy's version does not cover which person
// BROKER_POD_OPERATORS maps the pod's account to) — that the current policy still allows the
// session, with the names its operator withheld from it, every granted name under the login that
// decided it, or, for a grant the model judge decided, under the judge the name's tags still give
// it (stillAllowed), and that no granted name's max-grant is now shorter than the lifetime the
// grant's request signed (overMaxGrant). On every release, whatever the version says, no granted
// name's profile may differ from the one its request recorded as decided under, which ends the
// grant for good.
//
// For a person's pod, the session is the pod as requester reads it now. When the setting no
// longer maps the pod's account to its person, an automatic grant the pod got as that person is
// refused (ErrGrantNotLive) but not ended, so it releases again when the entry comes back; a
// per-key grant is ended for good by that refusal of its automatic companion, as by every refusal
// of one of its keys a fresh read cannot lift (perKeyRefusalEnds). A
// grant a person approved still releases. A grant whose requesters tag no longer names the person
// ends for good (errRequesterNotListed); one whose requesters tag names a group the broker has not
// read in the last two hours is refused and not ended (policy.ReasonRequesterGroupUnread), and
// releases again once a read lists the person.
//
// A session whose person Dispatch calls a restricted member (restrictedOperator, asked before
// anything is re-checked) has its grant ended for good there and then, before any name is
// re-checked (restrictedMember, errRestrictedMember): such a person's agents are released no
// secret, whoever approved the grant and whenever it was made, whatever its names now are. While
// that cannot be asked of Dispatch, the release is refused (*projectaccess.MemberKindUncheckable)
// and the grant left as it is, for the next release to try.
//
// owner, when it is not empty, is the enrollment the caller proved, which must be the grant's own
// (ErrNotYours). AirlockValues passes none: a proxy connection proves its grant by holding one of
// that grant's placeholders, which AirlockConnection checked, and the session it belongs to is
// what the row answers rather than what the caller claims. The release's audit (auditGrantUsed)
// passes none either: its own read under the grant's lock has held the grant to the enrollment
// its preflight found.
//
// at is the release GrantChainInvalidMessage names when the chain fails: "values" from Values and
// "airlock" from AirlockValues. The line's enrollment is the grant's own, read here, which is the
// owner the caller proved wherever it proved one.
//
// The checks run in two steps (preflight). The reads on the pool and of Dispatch, outside any
// transaction, come first: the grant's rows, the chain (grantAuthority), what
// Dispatch says of the session's person and the grant's projects, and the session's own rows
// (releaseFacts). They decide nothing. checkRelease then decides on them inside the release's
// fenced transaction, after its head compare (fence): the grant's eligibility read again there,
// the chain's verdict, the restricted member's end and every policy re-check under set, the one
// set the release captured, with every grant end committed under that fence. A process behind the
// committed head so decides nothing and ends nothing under its old set, and the chain's verdict
// is the captured set's: the chain reads set's effective judge tier and cap (grantAuthority), and
// passes a key set does not serve, which the policy pass then pauses (noLongerServed), so a value
// refusal that publishes a set of the same revision between the capture and the chain check
// pauses a judged grant rather than ending it.
func (m *Machine) checkRelease(ctx context.Context, tx *fencedTx, set *policy.Set, read releaseReads, grantID, owner, at string) (grantRelease, error) {
	// The grant's eligibility as it stands under the fence: the row the reads before it found,
	// still live, still the caller's and still held by the enrollment Dispatch was asked about.
	var enrollmentID string
	var live bool
	err := tx.QueryRow(ctx, `select g.enrollment_id, `+grantAndEnrollmentLive("g", "e")+` from grants g join enrollments e on e.id=g.enrollment_id where g.id=$1`, grantID).
		Scan(&enrollmentID, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return grantRelease{}, ErrGrantNotLive
	}
	if err != nil {
		return grantRelease{}, err
	}
	if owner != "" && owner != enrollmentID {
		return grantRelease{}, ErrNotYours
	}
	if !live || enrollmentID != read.enrollmentID {
		return grantRelease{}, ErrGrantNotLive
	}
	if read.chain.err != nil && !errors.Is(read.chain.err, record.ErrApproverNotAdmittedNow) {
		return grantRelease{}, m.chainVerdict(ctx, tx, set, grantID, read.enrollmentID, at, read.granted, read.chain)
	}
	// The grant's names, once the grant is the caller's and its chain verifies, so a refusal of
	// the release from here on names them (answer.Recorder.NoteSecrets).
	recorder := answer.FromContext(ctx)
	for _, g := range read.granted {
		recorder.NoteSecrets(g.name)
	}
	if read.restricted {
		return grantRelease{}, m.endGrant(ctx, tx, grantID, restrictedMember())
	}
	// Dispatch's project answers keep their own bound at their use (atDecision), which the head
	// compare does not cover: answers that aged past it while the release waited for this
	// transaction decide nothing, and end nothing (factsHeld).
	if read.recheck {
		if err := m.factsHeld(read.facts); err != nil {
			return grantRelease{}, err
		}
	}
	if err := m.checkGrantedAuthority(ctx, tx, grantID, set, read.granted, read.lifetime, read.requester, read.recheck); err != nil {
		m.noteLapsedApprover(grantID, read.chain.recordID, at, read.granted, lapseOf(read.chain, err))
		return grantRelease{}, err
	}
	if read.chain.err != nil {
		return grantRelease{}, m.chainVerdict(ctx, tx, set, grantID, read.enrollmentID, at, read.granted, read.chain)
	}
	checked := read.grantRelease
	checked.set = set
	return checked, nil
}

// releaseReads is what a release reads before its fenced transaction (releaseFacts), on the pool
// and of Dispatch. It decides nothing on its own; checkRelease decides on it under the fence.
type releaseReads struct {
	// grantRelease is the grant as the reads found it: its enrollment, request, reason, expiry,
	// names, Dispatch's facts and the enrollment they were read for. checkRelease answers it
	// with the captured set once every check passed.
	grantRelease
	// policyVersion, decidedBy and lifetime are the grant's request's rules_version, decider and
	// lifetime, which no later write changes.
	policyVersion, decidedBy string
	lifetime                 *int
	// chain is what the chain check read (grantAuthority): the record the grant rests on and its
	// refusal, nil when the chain verifies. A refusal asks Dispatch nothing more.
	chain chainRead
	// restricted is whether Dispatch calls the session's person a restricted member.
	restricted bool
	// recheck is whether the policy re-checks every granted name under the captured set, and
	// requester the session as it reads then: its own rows, read before Dispatch was asked, with
	// the facts Dispatch answered.
	recheck   bool
	requester policy.Requester
}

// releaseFacts is a release's reads before its fenced transaction, in this order, under set, the
// set the release captured: the grant's row and its
// names on the pool, answering ErrGrantNotLive for a grant no row has or that is not live and
// ErrNotYours for another session's; the chain (grantAuthority), whose refusal ends the reads; whether
// Dispatch calls the session's person a restricted member (restrictedOperator), which ends them
// when it does; and, where set re-checks the grant (checkRelease), the session's own rows on the
// pool and then the facts Dispatch holds of the grant's projects (projectFacts). A read that
// fails, Dispatch's among them, answers its error, which decides nothing about the grant. Nothing
// here holds a transaction, so no wait on the pool or on Dispatch holds the head's share lock or a
// second connection.
//
// answered is nil for the release's preflight. The release's audit (auditGrantUsed) passes the
// grant as its preflight checked it, and asks Dispatch nothing of the person's member kind: it
// reads the rows again and takes Dispatch's answers from answered, which the preflight read for
// the same session and names (the audit refuses the release when the names differ) and whose check
// found no restricted member (checkRelease ends such a person's grant), while those answers are
// younger than projectaccess.CacheTTL (projectaccess.Stale), so a Dispatch that answered the
// preflight and hangs after cannot hold the audit past the release's deadline. Answers that aged
// past it while the values were read or minted are asked afresh (projectFacts), within the
// release's own deadline, rather than refuse the release on an age the session did not cause.
func (m *Machine) releaseFacts(ctx context.Context, set *policy.Set, grantID, owner string, answered *grantRelease) (releaseReads, error) {
	var r releaseReads
	var live bool
	enr := &r.enr
	err := m.Store.Pool.QueryRow(ctx, `select g.enrollment_id, g.expires_at, `+grantAndEnrollmentLive("g", "e")+`,
		g.request_id, r.reason, r.rules_version, coalesce(r.decided_by, ''), r.lifetime_seconds, e.kind, e.operator, e.subject, e.issuer, c.service, c.host, e.projects
		from grants g join enrollments e on e.id=g.enrollment_id join requests r on r.id=g.request_id
		left join launcher_credentials c on c.id = e.launcher_credential_id where g.id=$1`, grantID).
		Scan(&r.enrollmentID, &r.expires, &live, &r.requestID, &r.reason, &r.policyVersion, &r.decidedBy, &r.lifetime, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Service, &enr.Host, &enr.Projects)
	if errors.Is(err, pgx.ErrNoRows) {
		return releaseReads{}, ErrGrantNotLive
	}
	if err != nil {
		return releaseReads{}, err
	}
	enr.ID = r.enrollmentID
	if owner != "" && owner != r.enrollmentID {
		return releaseReads{}, ErrNotYours
	}
	if !live {
		return releaseReads{}, ErrGrantNotLive
	}
	if r.granted, err = requestedSecrets(ctx, m.Store.Pool, r.requestID); err != nil {
		return releaseReads{}, err
	}
	r.chain.recordID, r.chain.keyed, r.chain.err = m.grantAuthority(ctx, grantID, set, r.granted, true)
	if r.chain.err != nil && !errors.Is(r.chain.err, record.ErrApproverNotAdmittedNow) {
		return r, nil
	}
	// One policy snapshot serves both the grant re-check and the minters' name, tier and owners.
	// A grant of a project-tagged name is re-checked on every release as a service's is: whether
	// its project is private, and whether the session's person may still see it, are Dispatch's
	// and not in the policy version (anyProjectTagged), so they are read here, on the pool and
	// outside any transaction (projectFacts), before the names are re-evaluated. A grant holding
	// a project-channels name is read every time too (anyChannelLimited): which channels its
	// credential may post to is Dispatch's as well, and the airlock hands the pod that list.
	if answered == nil {
		if r.restricted, err = m.restrictedOperator(ctx, *enr); err != nil || r.restricted {
			return r, err
		}
	}
	names := make([]string, len(r.granted))
	for i, g := range r.granted {
		names[i] = g.name
	}
	r.recheck = r.policyVersion != set.Version || anyServiceOwned(set, r.granted) || anyListed(set, r.granted) || anyGroupOwned(set, r.granted) || anyProjectTagged(set, r.granted) || anyChannelLimited(set, names) || personPodGrant(*enr) || slices.ContainsFunc(r.granted, func(g requestedSecret) bool { return g.scoped })
	if r.recheck {
		// The session's own rows are read before Dispatch is asked, so that nothing stands between
		// Dispatch's answers and the rule that decides on them: projectFacts answers facts younger
		// than projectaccess.CacheTTL as it returns (atDecision), and they are decided on then.
		own, err := m.requester(ctx, m.Store.Pool, *enr, projectFacts{})
		if err != nil {
			return releaseReads{}, err
		}
		if answered != nil && !projectaccess.Stale(m.Projects, answered.facts.asked) {
			r.facts = answered.facts
		} else if r.facts, err = m.projectFacts(ctx, *enr, names, set); err != nil {
			return releaseReads{}, err
		}
		r.requester = r.facts.requester(own)
	}
	return r, nil
}

// preflight is a release's checks of grantID under set, the set the release captured:
// releaseFacts' reads, and then checkRelease in the release's fenced transaction, an approval's
// or release's (fence's aged), which commits before the release reads or mints any value, so no
// Secrets Manager call and no wait on Current's writer lock is made under the head's share lock.
// A grant end checkRelease writes commits there while the release answers ErrGrantNotLive; a
// fence that finds the head ahead of set answers errPolicyBehind, or policy.ErrPolicyStale, with
// nothing committed.
func (m *Machine) preflight(ctx context.Context, set *policy.Set, grantID, owner, at string) (grantRelease, error) {
	read, err := m.releaseFacts(ctx, set, grantID, owner, nil)
	if err != nil {
		return grantRelease{}, err
	}
	tx, err := m.beginFenced(ctx, set, true)
	if err != nil {
		return grantRelease{}, err
	}
	defer tx.Rollback(ctx)
	checked, err := m.checkRelease(ctx, tx, set, read, grantID, owner, at)
	return checked, tx.finish(ctx, err)
}

// chainVerdict is a release's or a reuse's answer, in its fenced transaction tx, to the chain's
// refusal chain.err of grantID, which enrollmentID holds, of the record chain.recordID: the chain
// check (grantAuthority) read it before tx, on the pool, and decided nothing on it. A chain that
// fails, ErrGrantChainInvalid and only that, writes GrantChainInvalidMessage naming at, the
// release ("values", "airlock") or "reuse", with the error's text as its reason; any other error,
// a database failure inside the check among them, writes nothing, since it is no failed chain. A
// group approval whose decider the group does not admit now writes GrantApproverLapsedMessage
// (noteLapsedApprover). It answers the chain's refusal, which each caller refuses or passes over.
// ApplyDecision, which also answers ErrGrantChainInvalid, is a decision and no release, and does
// not come through here.
//
// A whole request's chain that fails because a key the judge decided is one its effective judge
// tier and cap no longer admit (record.JudgeTagRefusal: judge tier removed, or effective max-grant
// lowered below the grant's lifetime) also ends the grant for good, in tx (endJudgedGrant), after
// its head compare: the release, and every release after it, is refused, and restoring the tier or
// cap does not revive it, as a lowered max-grant does not. A per-key grant's chain that fails, for
// that reason or any other, ends the grant for good in tx the same way (endGrant). The caller still
// answers the chain's refusal, which names the tier/cap refusal. A process behind the head never
// reaches here, so it ends no grant on a tier or cap the committed head no longer holds.
//
// A key set does not serve at all is no tier or cap taken away: a secret deleted before a restore,
// metadata the load refuses, or a value it cannot read pauses a person's grant (noLongerServed),
// and a judged one too. The chain check passes such a key (grantAuthority, tolerating a name set
// does not serve), so no refusal of it reaches here, and the policy pass that follows pauses the
// grant, which releases again once the key is served with a tier and cap that admit it.
func (m *Machine) chainVerdict(ctx context.Context, tx *fencedTx, set *policy.Set, grantID, enrollmentID, at string, granted []requestedSecret, chain chainRead) error {
	chainErr := chain.err
	if errors.Is(chainErr, ErrGrantChainInvalid) {
		var refusal record.JudgeTagRefusal
		if errors.As(chainErr, &refusal) && set.Secrets[refusal.Name].PersonApprovesEveryRelease() {
			return m.endGrant(ctx, tx, grantID, judgedAdminSecret(refusal.Name))
		}
		m.logger().Warn(GrantChainInvalidMessage, "grant", grantID, "record_id", chain.recordID, "enrollment", enrollmentID, "at", at, "reason", chainErr.Error())
		if chain.keyed {
			if ended := m.endGrant(ctx, tx, grantID, fmt.Errorf("%w: %s", ErrGrantNotLive, chainErr)); !errors.Is(ended, ErrGrantNotLive) {
				return ended
			}
		} else if ended := m.endJudgedGrant(ctx, tx, grantID, chainErr); ended != nil {
			return ended
		}
	}
	m.noteLapsedApprover(grantID, chain.recordID, at, granted, chainErr)
	return chainErr
}

// endJudgedGrant ends grantID for good in tx (endGrant) when chainErr, the chain's refusal of it,
// is a key's effective judge tier or cap refusing the judge's approval (record.JudgeTagRefusal), recording the
// refusal's own words as the reason, and answers nil once it is ended or when chainErr is no such
// refusal. It answers an error only when the end itself fails (a database error), which the
// release returns in place of the chain's refusal.
func (m *Machine) endJudgedGrant(ctx context.Context, tx *fencedTx, grantID string, chainErr error) error {
	var refusal record.JudgeTagRefusal
	if !errors.As(chainErr, &refusal) {
		return nil
	}
	reason := fmt.Errorf("%w: %s's effective judge tier and cap no longer admit this grant the model judge made: %s", ErrGrantNotLive, refusal.Name, refusal.Error())
	if err := m.endGrant(ctx, tx, grantID, reason); !errors.Is(err, ErrGrantNotLive) {
		return err
	}
	return nil
}

// Values releases the values of a live grant to its own enrollment, and when the grant expires:
// nil for a grant that lasts until its session ends. Every call runs checkRelease's whole set of
// re-checks and then the release loop both releases of a grant run (readRelease, release.go). A
// stored secret releases the source the policy serves its name from, which is its frozen source
// or one its frozen source counts as (readSource). A type secret reads that same stored source
// and passes its value to the type's minter, with the scope of the profile it is served as
// (mintRequest). It holds no pooled connection across a Secrets Manager read: the grant's names
// are read into memory before the first value is fetched.
//
// A granted name the airlock's rules name is released as placeholders instead of as its value:
// its value is read or minted exactly as every other name's is, which is what says the value
// exists and which slots it fills, and is then discarded, a minted one given back to its upstream
// once the release is recorded (giveBack, heldBack), since the proxy mints a value of its own
// (AirlockValues). Such a name is left out of Values altogether — a CLI from before the airlock
// finds it missing and runs nothing, rather than running the command with a placeholder it does
// not understand — and what the session needs to reach it is Release.Airlock.
//
// call is what the session says of this release: the command it starts and the reason its own
// call gave. The release records both, with the reason of the grant's request, in its grant.used
// row and its ReleasedMessage line (auditGrantUsed); nothing else reads them, and they decide
// nothing about the release.
//
// The release decides under the one policy set it captures at its start, and only while that set
// is the committed head's: its preflight's fenced transaction (preflight), which commits any
// grant end its re-checks make, and the transaction that writes its grant.used row
// (auditGrantUsed) each read the head for share first and compare it with that set, and each
// needs the head's shared full validation to be younger than PolicyAgeLimit. A head that moved
// ahead gives back what the release minted, takes the release's one catch-up load and runs the
// release again under the set it publishes (fenced); still behind, or an observation that old, is
// policy.ErrPolicyStale, and nothing is released.
//
// Before checkRelease's owner check, a session that does not hold the grant is refused as for a
// grant id no grant has, ErrGrantNotLive and only that, when the grant touches a private project
// it cannot see, and ErrProjectAccessUnavailable when Dispatch could not say
// (hideGrantFromSession): so ErrNotYours says only that a grant exists in a project the caller
// sees. The session that holds the grant is checkRelease's alone, which ends a grant of a private
// project the session no longer names for good.
func (m *Machine) Values(ctx context.Context, grantID, enrollmentID string, call ReleaseCall) (Release, error) {
	return m.values(ctx, grantID, enrollmentID, call, nil)
}

// values is Values, and with narrowing, a release body's github_app field, ValuesNarrowed
// (github_app.go): the grant's one name is minted as narrowedServed hands it over, outside the
// airlock, and answered under the name of the stored secret it is a profile of. An App's JSON
// Web Token is never handed to the session; only the proxy puts it into an upstream call.
func (m *Machine) values(ctx context.Context, grantID, enrollmentID string, call ReleaseCall, narrowing *GitHubAppNarrowing) (Release, error) {
	return fenced(ctx, m, func(ctx context.Context) (Release, error) {
		return m.valuesUnder(ctx, m.Policy.Get(), grantID, enrollmentID, call, narrowing)
	})
}

// valuesUnder is one run of values under set, the set it captured.
func (m *Machine) valuesUnder(ctx context.Context, set *policy.Set, grantID, enrollmentID string, call ReleaseCall, narrowing *GitHubAppNarrowing) (Release, error) {
	if err := m.hideGrantFromSession(ctx, grantID, enrollmentID); errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrGrantNotLive
	} else if err != nil {
		return Release{}, err
	}
	checked, err := m.preflight(ctx, set, grantID, enrollmentID, "values")
	if err != nil {
		return Release{}, err
	}
	asked := ""
	if narrowing != nil {
		if asked, err = m.narrowedRelease(ctx, checked, *narrowing); err != nil {
			return Release{}, err
		}
	}
	read, err := m.readRelease(ctx, grantID, checked, releaseRead{narrowing: narrowing})
	if err != nil {
		return Release{}, err
	}
	values := map[string]string{}
	splits := map[string]airlockSplit{}
	var leftOut map[string]map[string][]string
	for _, released := range read {
		if released.leftOut != nil {
			if leftOut == nil {
				leftOut = map[string]map[string][]string{}
			}
			leftOut[released.name] = released.leftOut
		}
		if released.behindAirlock() {
			// The real value goes no further than the loop that read it: the session is given
			// the placeholders airlockRelease mints for the slots the split found.
			splits[released.name] = released.split
			continue
		}
		if released.gitHubValue == githubname.ValueApp {
			m.giveBack(ctx, read)
			return Release{}, fmt.Errorf("release %s: only Cipher's proxy puts the App's JSON Web Token into a call", released.name)
		}
		if narrowing != nil {
			values[asked] = released.value
			continue
		}
		values[released.name] = released.value
	}
	release := Release{Values: values, Expires: checked.expires, GitHubLeftOut: leftOut, Locations: grantLocations(checked.granted)}
	if len(splits) > 0 {
		if release.Airlock, err = m.airlockRelease(ctx, grantID, checked.expires, splits, checked.set.ProxyRules()); err != nil {
			m.giveBack(ctx, read)
			return Release{}, err
		}
	}
	// A release with no command, every release from a client from before the field among them,
	// collects and parses nothing for a redaction it would not make.
	command := []string{}
	if len(call.Command) > 0 {
		command = loggedCommand(call.Command, handedOut(read, release.Airlock))
	}
	use := grantUse{names: releasedNames(read), command: command, callReason: callReasonOf(call.Reason, checked.reason)}
	if err := m.auditGrantUsed(ctx, grantID, checked, use); err != nil {
		// The row is what says the values left the broker, and a release whose row failed hands
		// nothing over, so what it minted is given back.
		m.giveBack(ctx, read)
		return Release{}, err
	}
	m.giveBack(ctx, heldBack(read))
	if narrowing != nil {
		m.logGitHubAppAnswer(ctx, "release", asked, checked.granted[0].name, checked.enr, *narrowing, "grant", grantID)
	}
	return release, nil
}

// grantLocations is the target granted names recorded, as the request signed it
// (record.Target.Locations), and nil when none recorded one. Only a request of one name signs a
// target, so the first name that holds one holds the grant's.
func grantLocations(granted []requestedSecret) []string {
	for _, g := range granted {
		if g.target.Account != "" {
			return g.target.Locations()
		}
	}
	return nil
}

// readValue is one granted name's value and, for a minted type, when that value stops working and
// what it was minted from (mintedFrom), with the refusals every release answers: a name the store
// no longer holds (ErrSecretNotInStore), a profile's scope the minter refused, which is logged as
// a refused scope and handed back as it is, and any other failure named with the secret.
func (m *Machine) readValue(ctx context.Context, grantID, enrollmentID string, g requestedSecret, served policy.Secret) (secrets.Minted, mintedFrom, error) {
	minted, from, err := m.release(ctx, g, served)
	if errors.Is(err, secretstore.ErrNotFound) {
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("%w: %s", ErrSecretNotInStore, g.name)
	}
	if errors.Is(err, secrets.ErrMintNarrowingRefused) {
		m.logger().Warn(NarrowingRefusedMessage, "grant", grantID, "enrollment", enrollmentID, "name", g.name, "error", err)
	}
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("read %s: %w", g.name, err)
	}
	return minted, from, nil
}

// recheckStoredSources checks every name of grantID that releases its stored value (a source no
// type froze) against the policy as it stands after the release read the store, since the policy
// the release checked before its reads can be replaced while they run: a retag to a type, reread
// as a read starts, makes the read return what the secret stores as that type (a GitHub App key,
// or a Google refresh token stored once the reread served the type). A name now served from a
// source its frozen one does not count as (sourceRule.counts), a type's included, ends the grant
// for good, in tx, the transaction that would write the grant.used row, after its head compare
// (endGrant), as it does before the reads; a name the policy no longer serves pauses it, as before
// the reads. Either way the release releases none of the values it read. A reread that moved the
// source committed a new revision, which that head compare finds first, so the release then runs
// again and ends the grant in its preflight. A minted name needs no such check: its minter returns
// only a token.
func (m *Machine) recheckStoredSources(ctx context.Context, tx *fencedTx, grantID string, granted []requestedSecret) error {
	now := m.Policy.Get()
	rule := m.sourceRule()
	for _, g := range granted {
		if _, _, minted, _ := policy.ParseTypeSource(g.source); minted {
			continue
		}
		current, served := now.Secrets[g.name]
		if !served {
			return noLongerServed(g.name)
		}
		if !rule.counts(g.source, current.Source) {
			return m.endGrant(ctx, tx, grantID, sourceMoved(g.name))
		}
	}
	return nil
}

// noLongerServed is the refusal of a granted name the current policy does not serve: a pause,
// since a value stored later serves it again.
func noLongerServed(name string) error {
	return fmt.Errorf("%w: %s is no longer an agent secret", ErrGrantNotLive, name)
}

// sourceMoved is the refusal of a granted name the current policy serves from a source its grant's
// frozen one does not count as (sourceRule.counts), which ends the grant for good
// (errSourceMoved). Its text does not change: a deployment's checks read it in the broker's log.
func sourceMoved(name string) error {
	return fmt.Errorf("%w: %w: %s is now served from another source than this grant's", ErrGrantNotLive, errSourceMoved, name)
}

// sourceRule is the one rule of whether a grant's frozen source, the source its request froze
// for a name (requestedSecret.source), counts as the source the policy serves that name from now
// (policy.Secret.Source). Every compare of the two calls counts: the re-check of a release and of
// Create's reuse of a live grant (stillAllowed), the re-check after a release's reads
// (recheckStoredSources), and the release's read itself (readSource). prefix and second are the
// prefixes every source of the store begins with under BROKER_SECRETS_PREFIX and under
// BROKER_SECRETS_SECOND_PREFIX (Machine.SourcePrefix and Machine.SecondSourcePrefix, which the
// store answers: secretstore.Config.SourcePrefixes); with second empty the rule counts equal
// sources alone, which is every broker that does not set it.
type sourceRule struct{ prefix, second string }

// sourceRule is the rule this machine holds a frozen source to.
func (m *Machine) sourceRule() sourceRule {
	return sourceRule{prefix: m.SourcePrefix, second: m.SecondSourcePrefix}
}

// counts reports whether frozen counts as served. Equal sources count. With a second prefix set,
// two more count, the two a deployment's move of its store to another prefix makes, which keeps
// the part of a source after the prefix and its type: a stored frozen source that is served with
// the configured prefix replaced by the second, and a minted one (policy.TypeSource) of served's
// type whose store source is served's so replaced. A profile's source is its source secret's, so a
// moved profile counts by the same two cases. Every other frozen source does not count: one of
// another type, one that differs after the prefix, one under a prefix that is neither of the two,
// a stored source against a minted one or the reverse, and one under the configured prefix where
// the policy serves the second's, since the policy lists under the configured prefix alone. Such a
// source no longer names the secret the policy decides about, so its grant ends (sourceMoved).
//
// The two prefixes are the store's source prefixes, so a store whose sources carry a lead of their
// own before the secret's name (the memory store's memory:<name>) is compared from where its name
// begins, whatever the prefix spells: the rule never looks for a prefix inside a source.
func (r sourceRule) counts(frozen, served string) bool {
	if frozen == served {
		return true
	}
	if r.prefix == "" || r.second == "" {
		return false
	}
	frozenType, frozenStore, frozenMinted, err := policy.ParseTypeSource(frozen)
	if err != nil {
		return false
	}
	servedType, servedStore, servedMinted, err := policy.ParseTypeSource(served)
	if err != nil || frozenMinted != servedMinted || frozenType != servedType {
		return false
	}
	rest, under := strings.CutPrefix(servedStore, r.prefix)
	return under && rest != "" && frozenStore == r.second+rest
}

// readSource is the type and the store source a release of g reads, and whether it mints, all
// from the source the policy serves g's name from (served.Source): the secret the policy loader
// listed under BROKER_SECRETS_PREFIX and checked for its key, whose version a refusal of its value
// is keyed on (policy.Set.ValueVersion), and never g's frozen source, which under a second prefix
// names a secret no listing checked and which can hold another value while a move runs. It reads
// it only where the frozen source counts as the policy's (sourceRule.counts), and refuses the name
// as moved where it does not, ending nothing: checkRelease's re-check has already held the two to
// the rule wherever the policy's version moved, and a version that did not move serves the very
// source the request froze, so this refuses nothing a release could otherwise reach.
func (m *Machine) readSource(g requestedSecret, served policy.Secret) (secretType, source string, minted bool, err error) {
	// The frozen source is read first, so a row holding one no policy built — mint: with no type
	// or no store source — is named as malformed rather than as a source that moved
	// (TestAMalformedMintedSourceIsNamedAndReleasesNothing).
	if _, _, _, err := policy.ParseTypeSource(g.source); err != nil {
		return "", "", false, fmt.Errorf("secret %s: %w", g.name, err)
	}
	if !m.sourceRule().counts(g.source, served.Source) {
		return "", "", false, sourceMoved(g.name)
	}
	secretType, source, minted, err = policy.ParseTypeSource(served.Source)
	if err != nil {
		return "", "", false, fmt.Errorf("secret %s: %w", g.name, err)
	}
	return secretType, source, minted, nil
}

// profileChanged is the refusal of a granted name whose fingerprint is not the one its request
// recorded (requestedSecret.profileDigest against policy.Secret.ProfileDigest), which ends the
// grant for good: at its release (checkRelease) and at Create's reuse of it (reuseLiveGrant). A
// profile's fingerprint holds its entry and, beside it, tags of its source key
// (policy.Profiles.servedDigest), so where such a tag can be what moved the refusal names it beside
// the entry: either may be what moved, and the fingerprint does not say which. The proxy tag can
// be, where it is the source's tag and not the profile's own proxy string that puts the profile
// behind its kind, since the kind is in the fingerprint; so can the tier and max-grant of a
// judge profile, where the live policy still serves it as judge tier or the judge decided the
// grant. The scopes tag of a google-service-account source is in the fingerprint when its profile
// has no google block of its own. A stored secret served by its own name behind the proxy has
// its own proxy tag in its fingerprint; a google-service-account one has
// its own scopes tag in it, behind the proxy or not. The proxy-narrowed tag, which a fingerprint
// behind the proxy holds too, is never named: a change of it refuses the name
// (policy.ReasonProxyNarrowedProfiles, policy.ReasonProfileAllowNotNarrowed) rather than serve it
// with another fingerprint.
func profileChanged(set *policy.Set, name, decidedBy string) error {
	served := set.Secrets[name]
	const changed = "%w: %s's profile changed since this grant was decided"
	scoped := served.Type() == policy.TypeGoogleServiceAccount
	if served.Profile == nil {
		var own []string
		if served.Proxy != "" {
			own = append(own, policy.TagProxy)
		}
		if scoped {
			own = append(own, policy.TagScopes)
		}
		switch {
		case served.Proxy != "":
			return fmt.Errorf(changed+": its entry in the profiles file, or its own %s tag", ErrGrantNotLive, name, strings.Join(own, " or "))
		case scoped:
			return fmt.Errorf(changed+": its own %s tag", ErrGrantNotLive, name, policy.TagScopes)
		}
		return fmt.Errorf(changed, ErrGrantNotLive, name)
	}
	var tags []string
	if served.Proxy != "" && served.Profile.ProxyKind == "" {
		tags = append(tags, policy.TagProxy)
	}
	_, judgeKey := set.JudgeSeconds(name)
	if _, judged := record.JudgeLogin(decidedBy); judgeKey || judged {
		tags = append(tags, policy.TagTier, policy.TagMaxGrant)
	}
	if scoped && served.Profile.Google == nil {
		tags = append(tags, policy.TagScopes)
	}
	if len(tags) == 0 {
		return fmt.Errorf(changed, ErrGrantNotLive, name)
	}
	return fmt.Errorf(changed+": its entry in the profiles file, or the %s tag of its source key %s", ErrGrantNotLive, name, strings.Join(tags, " or "), served.Profile.Source)
}

// requesterNotListed is the refusal of a granted name whose requesters tag no longer names the
// session's person or its pod's service, which ends the grant for good (errRequesterNotListed).
func requesterNotListed(name string) error {
	return fmt.Errorf("%w: %w: %s no longer lists this requester", ErrGrantNotLive, errRequesterNotListed, name)
}

// restrictedMember is the refusal of a whole grant to a session whose person Dispatch calls a
// restricted member, which ends the grant for good (errRestrictedMember) before any of its names
// is re-checked: a release (checkRelease), a reuse (reuseLiveGrant) and an airlock connection
// (AirlockConnection) alike.
func restrictedMember() error {
	return fmt.Errorf("%w: %w: this grant is released to no restricted member's session", ErrGrantNotLive, errRestrictedMember)
}

// judgedAdminSecret is the refusal of a granted name the live policy tags as an administrator's
// (policy.TagAdmin) on a grant the model judge decided, which ends the grant for good
// (errJudgedAdminSecret).
func judgedAdminSecret(name string) error {
	return fmt.Errorf("%w: %w: %s is an administrator's secret or an Anthropic federation secret, and a person approves every release of one", ErrGrantNotLive, errJudgedAdminSecret, name)
}

// release is one granted name's value, and when that value stops working for a type whose
// minter says. Both read the source the policy serves the name from (readSource), never the
// frozen source itself, which is that source or one that counts as it. A stored secret reads that
// source and ignores the rest of the policy metadata; it carries no expiry, since nothing but a
// new stored version ends it. A type source reads that source's store source (on Secret Manager
// its deletion verdict is cached for 30 s, as for every secret), then passes that value and the
// name, tier, the scope in effect of the GitHub profile it is served as (the target its request
// recorded, else the profile's own: gitHubScope) and its Google OAuth scopes from the policy
// snapshot Values checked to the minter (mintRequest). Either value is spent by the one
// line-ending rule (policy.TrimLineEnding): the
// stored value a session is handed, and the input the minter is given, are read by the one rule,
// and each value the rule changed is logged as TrailingLineEndingRemovedMessage with the secret's
// name. A token a minter makes is never touched; the rule reaches the stored value alone.
// An Azure login also requires this name's grant decision to be approval, never automatic.
// Every release carries each entry the cut of a GitHub profile's permissions left out
// (secrets.Minted.LeftOut), and the log holds only the changes of what is left out (noteLeftOut):
// ProfilePermissionLeftOutMessage when an entry starts being left out, and
// ProfilePermissionNoLongerLeftOutMessage when it stops. A broker process starts having logged
// none.
// A minter's refusal of the profile's scope itself (secrets.ErrMintNarrowingRefused) is returned
// as it is, for Values to log as a refused scope, and is no mint failure. A minter that refuses the
// stored value itself (secrets.ErrMintStoredValue, its secrets.ParseValue) also has the policy
// refuse the secret as value-malformed (policy.Current.RefuseValue), at the version the live
// policy listed when this release read the value and under the type it was decoded
// under, so the grants of it pause until a new value is stored; a retag since leaves the secret
// to the decode of its new type. The failure line and this release's answer are every
// other mint failure's. That refusal is made before any call and holds for every release of the
// value, so it keeps its line and refuses the value whoever waits: a release whose caller went
// away meanwhile refuses it all the same, under the release's bound and not its caller's
// cancellation (withoutCaller). A deleted secret stops releasing once the policy drops it:
// `agent-secrets secret delete` rereads the name at once.
func (m *Machine) release(ctx context.Context, g requestedSecret, served policy.Secret) (secrets.Minted, mintedFrom, error) {
	secretType, source, minted, err := m.readSource(g, served)
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	if !minted {
		stored, err := m.Secrets.Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			return secrets.Minted{}, mintedFrom{}, err
		}
		return secrets.Minted{Value: m.trimmedValue(stored, g.name)}, mintedFrom{}, nil
	}
	if secretType == policy.TypeAzureLogin && g.decision != policy.Approval {
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("%w: %w: Azure login requires a person's approval", ErrMintFailed, secrets.ErrMintRefused)
	}
	mint := m.Minters[secretType]
	if mint == nil {
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("secret %s is a minted type %q, but this broker has no token minter for it", g.name, secretType)
	}
	// The scope in effect of the GitHub profile the name is served as: its request's target's, or
	// the profile's own. Create refused a target the profile cannot serve (checkTarget), and an
	// edit of the profile since ends the grant (checkRelease), so a refusal here is one no release
	// reaches; it is answered rather than minted, since a scope it cannot build is never widened.
	scope, err := gitHubScope(g.name, served, g.target)
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	// The version the policy lists for the value this release reads, which a refusal of that
	// value below is keyed on: a load that lists a newer one meanwhile decodes that one itself.
	version := m.Policy.Get().ValueVersion(g.name)
	value, err := m.Secrets.Read(ctx, source, secretstore.ReadOptions{})
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	spend := m.trimmedValue(value, g.name)
	token, err := mint(ctx, mintRequest(g.name, secretType, served, spend, scope))
	if errors.Is(err, secrets.ErrMintNarrowingRefused) {
		return secrets.Minted{}, mintedFrom{}, err
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, secrets.ErrMintStoredValue) {
			// The release's caller went away first, so this failure is its leaving, not the
			// upstream's: it writes no line. A refusal of the stored value is not one: the minter
			// made it before any call, and the value is as bad whoever waits.
			return secrets.Minted{}, mintedFrom{}, fmt.Errorf("%w: %w", ErrMintFailed, err)
		}
		// The minter's error names its class and why, never the stored value or a token, so the
		// line is safe to log; the session sees the same words as MINT_FAILED.
		m.logger().Error(MintFailedMessage, "name", g.name, "type", secretType, "class", secrets.MintErrorClass(err), "attempts", secrets.MintAttempts(err), "error", err)
		if errors.Is(err, secrets.ErrMintStoredValue) {
			refusal, stop := withoutCaller(ctx)
			m.Policy.RefuseValue(refusal, g.name, version, secretType, err)
			stop()
		}
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("%w: %w", ErrMintFailed, err)
	}
	if scope != nil {
		m.noteLeftOut(g.name, scope, token)
	}
	return token, mintedFromOf(secretType, spend, scope), nil
}

// withoutCaller is ctx's values and deadline without the cancellation its caller's leaving
// brings, for what the broker does for itself whoever waits, still held to the request's bound:
// policy.Current.RefuseValue marks nothing on a context that has ended.
func withoutCaller(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if end, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, end)
	}
	return detached, func() {}
}

// noteLeftOut logs what one release of the GitHub profile name, which minted token for scope,
// changed of the entries this machine has logged as left out (Machine.permissionsLeftOut), and
// records the change; a release that changes nothing writes nothing. For each account the
// release minted for (token.Accounts), an entry token.LeftOut names that is not logged is logged as
// ProfilePermissionLeftOutMessage, and a logged entry it no longer names as
// ProfilePermissionNoLongerLeftOutMessage, unless the release did not ask for what the entry
// names (asksFor) while the profile, as the live policy serves it, still does: a read-only
// github_app field asks for less than the profile (narrowedServed), and its release is no news of
// what it did not ask for, so it and the profile's own releases do not log one entry by turns. An
// account the release minted nothing for keeps what it has. The lines are written under the
// lock, in the order the changes are recorded.
func (m *Machine) noteLeftOut(name string, scope *secrets.GitHubScope, token secrets.Minted) {
	m.permissionsLeftOutMu.Lock()
	defer m.permissionsLeftOutMu.Unlock()
	logged := m.permissionsLeftOut[name]
	if len(token.LeftOut) == 0 && len(logged) == 0 {
		return
	}
	// The profile's own permissions are read once, and only for a logged entry the release no
	// longer names and did not ask for.
	var profile map[string]string
	profileRead := false
	for _, account := range token.Accounts {
		left := token.LeftOut[account]
		was := logged[account]
		var started, stopped []string
		for _, entry := range left {
			if !slices.Contains(was, entry) {
				started = append(started, entry)
			}
		}
		for _, entry := range was {
			if slices.Contains(left, entry) {
				continue
			}
			if !asksFor(scope.Permissions, entry) {
				if !profileRead {
					profile, profileRead = profilePermissions(m.Policy.Get(), name), true
				}
				if asksFor(profile, entry) {
					continue
				}
			}
			stopped = append(stopped, entry)
		}
		if len(started) == 0 && len(stopped) == 0 {
			continue
		}
		for _, entry := range started {
			m.logger().Warn(ProfilePermissionLeftOutMessage, "name", name, "account", account, "permission", entry)
		}
		for _, entry := range stopped {
			m.logger().Info(ProfilePermissionNoLongerLeftOutMessage, "name", name, "account", account, "permission", entry)
		}
		next := slices.Clone(left)
		for _, entry := range was {
			if !slices.Contains(left, entry) && !slices.Contains(stopped, entry) {
				next = append(next, entry)
			}
		}
		if len(next) == 0 {
			delete(logged, account)
			continue
		}
		slices.Sort(next)
		if logged == nil {
			if m.permissionsLeftOut == nil {
				m.permissionsLeftOut = map[string]map[string][]string{}
			}
			logged = map[string][]string{}
			m.permissionsLeftOut[name] = logged
		}
		logged[account] = next
	}
	if len(logged) == 0 {
		delete(m.permissionsLeftOut, name)
	}
}

// asksFor reports whether permissions ask for what entry, an entry of secrets.Minted.LeftOut,
// names: "<permission>:<level>" is the permission at that level, and "<permission>" the
// permission at any level.
func asksFor(permissions map[string]string, entry string) bool {
	permission, level, leveled := strings.Cut(entry, ":")
	asked, ok := permissions[permission]
	return ok && (!leveled || asked == level)
}

// profilePermissions is the permissions set serves name's GitHub profile with, nil where set
// serves name as no GitHub profile.
func profilePermissions(set *policy.Set, name string) map[string]string {
	served, ok := set.Secrets[name]
	if !ok || served.Profile == nil || served.Profile.GitHub == nil {
		return nil
	}
	return served.Profile.GitHub.Permissions
}

// mintRequest is the input one granted name's release gives its minter: the name, the stored
// secret the value was read from (the profile's source, else the name itself), by which the
// deployment binds a minted type (BROKER_SERVICE_ACCOUNT_SECRETS, BROKER_AZURE_LOGIN_SECRET), the
// type tag its minters count their attempts under, the stored value as the line-ending rule
// spends it, the scope in effect of the GitHub profile the name is served as (gitHubScope), and,
// from the policy snapshot the release was checked against, the tier and the Google OAuth scopes
// (the profile's google block, else its source's scopes tag). Create's check builds its request
// here too and sets Check on it (checkMint), which is the whole worth of the check: it asks GitHub
// about the same profile, with the same scope, as the release it stands for.
func mintRequest(name, secretType string, served policy.Secret, value string, scope *secrets.GitHubScope) secrets.MintRequest {
	source := name
	if served.Profile != nil {
		source = served.Profile.Source
	}
	return secrets.MintRequest{
		Name:         name,
		Source:       source,
		Type:         secretType,
		HumanTier:    served.Tier == policy.TierHuman,
		Value:        value,
		GoogleScopes: served.ScopeURLs(),
		GitHub:       scope,
	}
}

// trimmedValue answers the value release spends for a stored value it has just read
// (policy.TrimLineEnding), and writes the operator's line
// (TrailingLineEndingRemovedMessage) naming the secret each time the rule changed it. Both of
// release's reads pass through it, so the value a session is handed and the input a minter is
// given are read by the one rule and logged alike.
func (m *Machine) trimmedValue(value, name string) string {
	spend, changed := policy.TrimLineEnding(value)
	if changed {
		m.logger().Info(TrailingLineEndingRemovedMessage, "name", name)
	}
	return spend
}

// requestedSecret is one name a request asked for that the policy did not deny when the request
// was made: the secret it froze (source), the decision the policy gave it then, the fingerprint
// of the profile it was served as then (profileDigest, from the column airlock_digest; "" for a
// stored secret served by its own name behind no kind), the hosts and headers of the kind it was
// behind then (kind, from the column airlock_kind; nil for none), and the target the request
// narrowed that profile to (target, the zero record.Target for none).
type requestedSecret struct {
	name, source, decision, profileDigest string
	kind                                  *kindReach
	target                                record.Target
	// actor is this key's actual scoped actor (a login for a human), or the
	// legacy whole-request decider. scoped never uses a parent summary actor.
	actor    string
	approver string
	scoped   bool
	// gitHubAppField is true for a name of a request an earlier agent-secrets made with a
	// github_app field, and gitHubAppReadOnly what that field's read_only said, nil for every
	// other name. A release that carries the field is answered only for such a grant, with the
	// same read_only (narrowedRelease); one that carries none is refused for it, so dropping the
	// field widens nothing (readRelease); and a live grant is reused only for a request of the
	// same kind and read_only (sameGitHubAppField).
	gitHubAppField    bool
	gitHubAppReadOnly *bool
}

// requestedSecrets reads request requestID's names that the policy did not deny, in name order:
// what a granted request's grant releases (Values, reuseLiveGrant), and what a pending request
// waits to have approved (currentPolicyAdmits, and Create's join of a pending request), since one
// denied name denies the whole request.
func requestedSecrets(ctx context.Context, q querier, requestID string) ([]requestedSecret, error) {
	rows, err := q.Query(ctx, `select name, source, decision, airlock_digest, airlock_kind, coalesce(target_account, ''), target_repositories, github_app_field, github_app_read_only
		from request_secrets where request_id=$1 and decision <> 'deny' order by name collate "C"`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var requested []requestedSecret
	for rows.Next() {
		var g requestedSecret
		var kind []byte
		if err := rows.Scan(&g.name, &g.source, &g.decision, &g.profileDigest, &kind, &g.target.Account, &g.target.Repositories, &g.gitHubAppField, &g.gitHubAppReadOnly); err != nil {
			return nil, err
		}
		if g.kind, err = kindReachOf(kind); err != nil {
			return nil, err
		}
		requested = append(requested, g)
	}
	return requested, rows.Err()
}

// sameTarget reports whether every name of requested was recorded with target (the zero
// record.Target for none): whether a grant, or a pending request, of requested serves a request
// of that target. A request names a target only for its one name (record.VerifyRequestObject), so
// a request of several names records none on any of them.
func sameTarget(requested []requestedSecret, target record.Target) bool {
	return !slices.ContainsFunc(requested, func(g requestedSecret) bool { return !g.target.Equal(target) })
}

// sameGitHubAppField reports whether requested, a grant's names, were
// asked for the way narrowing says (nil for a request with no github_app field): the same kind of
// request, and for a narrowed one the same read_only. A --target request never takes a narrowed
// request's grant, whose release hands a token past the airlock, and a narrowed one never takes a
// --target grant.
func sameGitHubAppField(requested []requestedSecret, narrowing *GitHubAppNarrowing) bool {
	return !slices.ContainsFunc(requested, func(g requestedSecret) bool {
		if narrowing == nil {
			return g.gitHubAppField
		}
		return !g.gitHubAppField || g.gitHubAppReadOnly == nil || *g.gitHubAppReadOnly != narrowing.ReadOnly
	})
}

// neededADecision answers, for a request's names as requestedSecrets reads them, which ones the
// policy wanted approved when the request was made: the keys the judge decided of a request it
// held, where every other name is one the session got at once (record.MayJudge).
func neededADecision(requested []requestedSecret) func(string) bool {
	return func(name string) bool {
		return slices.ContainsFunc(requested, func(g requestedSecret) bool { return g.name == name && g.decision == policy.Approval })
	}
}

// stillAllowed re-checks one granted name against a policy newer than the one its request was
// decided under, or against the group reader's members now for a group's name. The policy must
// still serve the name and still let this requester have it: a deny refuses; so does a name
// granted automatically that the current policy wants approved, since no human ever approved it;
// and so does a name the current policy wants approved by someone decidedBy, the login that
// decided the request, is not (record.MayDecide, with the set's group reader). A group-approved
// record whose group does not admit its decider now is the chain check's to refuse and log
// (record.ChainVerifier.Verify, noteLapsedApprover), so the refusal here never carries the typed
// lapse (record.ApproverNotAdmittedError) and writes no lapsed line of the policy's group: where
// the group the policy names now was not read in two hours, it only matches
// record.ErrApproverNotAdmittedNow, so a per-key grant is paused on it rather than ended
// (perKeyRefusalEnds), and a fresh read says which it is. So
// an approval keeps its grant while the secret stays the approver's, or becomes shared, whose
// approver is anyone, or once the policy gives this requester the secret without asking; and a
// secret handed to a person stops every grant of it that person must approve and did not. A name
// withheld from the session that its request got automatically, every name served from the
// source of a withheld name among them (policy.Set.Withholds), is judged as an approval by
// decidedBy too: the withhold ended every grant that got such a name without asking (withhold),
// so a live one was approved after it, by someone the withheld name let approve it
// (currentPolicyAdmits), and an automatic grant, which no one decided, never passes. A grant whose
// frozen source does not count as the one the policy now serves the name from (sources, the one
// rule of that: sourceRule.counts; the broker moved between stores with no second prefix to carry
// the grant, or, on AWS, the secret was replaced by another of the same name, which gets a new
// ARN; a Secret Manager source is the resource name, which a recreated secret keeps) is not live
// either: the frozen source no longer names the secret the policy decides about, so the session
// asks again. A name whose requesters tag no longer lists this requester is not live either, and
// ends the grant for good (errRequesterNotListed): that list is who may ask for the secret at
// all, so a grant made before it dropped them must not go on releasing while they are off it. A
// name whose requesters tag names a group not read in the last two hours is not live while it is
// so, and the grant is not ended (policy.ReasonRequesterGroupUnread): the list may still name the
// person, and a fresh read says so.
// A grant the model judge decided — record.JudgeLogin reads a judge actor off its decidedBy — is
// held to the name's effective judge tier and cap instead of to that login, and to the admin tag over both: the
// secret must not be an administrator's now, and its effective judge tier and cap must still give the name a judge bound of
// at least the seconds the grant was given (judgeStillDecides, which set and lifetime carry here).
// No judge login goes through record.MayDecide, which refuses every one of them.
func stillAllowed(set *policy.Set, sources sourceRule, name, frozenSource, frozenDecision, decidedBy string, lifetime *int, requester policy.Requester) error {
	d, err := set.Evaluate(name, requester)
	if errors.Is(err, policy.ErrUnknownSecret) {
		return noLongerServed(name)
	}
	if err != nil {
		return err
	}
	if !sources.counts(frozenSource, set.Secrets[name].Source) {
		return sourceMoved(name)
	}
	_, judged := record.JudgeLogin(decidedBy)
	if judged && frozenDecision == policy.Approval {
		if err := judgeStillDecides(set, name, lifetime); err != nil {
			return err
		}
	}
	switch {
	case d.Outcome == policy.Deny && d.Reason == policy.ReasonRequesterNotListed:
		return requesterNotListed(name)
	case d.Outcome == policy.Deny && d.Reason == policy.ReasonRequesterGroupUnread:
		// Paused, not ended: the list may still name this person, which a fresh read will say.
		return fmt.Errorf("%w: %w: %s's requesters name a group whose members were not read in the last two hours", ErrGrantNotLive, ErrRequestersGroupUnread, name)
	case projectDeny(d):
		return projectNotNamed(name)
	case d.Outcome == policy.Deny:
		return fmt.Errorf("%w: %s", ErrGrantNotLive, noLongerAllows(name))
	case d.Outcome != policy.Approval:
		return nil
	case frozenDecision == policy.Automatic && !set.Withholds(requester, name):
		if group, _, fresh, ok := record.GroupStanding(set.Groups(), d.Approver, requester.Operator); ok && !fresh {
			return fmt.Errorf("%w: %w: %s", ErrGrantNotLive, record.ErrApproverNotAdmittedNow, record.ApproverNotAdmittedError{Group: group, Login: requester.Operator})
		}
		return fmt.Errorf("%w: the current policy requires approval for %s", ErrGrantNotLive, name)
	case judged:
		return judgeStillDecides(set, name, lifetime)
	case !record.MayDecide(record.KindAgentSecret, d.Approver, "", decidedBy, set.Groups()):
		// Keep a stale owner group temporary while the remaining names are checked, with the
		// lapse's words and not its type, so no lapsed line names the policy's group. A fresh
		// non-member remains the chain's permanent refusal.
		if err := record.CheckDecider(record.KindAgentSecret, d.Approver, "", decidedBy, set.Groups()); err != nil {
			var lapse record.ApproverNotAdmittedError
			if errors.As(err, &lapse) && !lapse.Fresh {
				return fmt.Errorf("%w: %w: %s", ErrGrantNotLive, record.ErrApproverNotAdmittedNow, lapse)
			}
		}
		return fmt.Errorf("%w: %s now needs its owner's approval, which this grant does not have", ErrGrantNotLive, name)
	}
	return nil
}

// judgeStillDecides is stillAllowed's arm for a grant the model judge decided: the secret must
// not be one a person approves every release of under the live policy (an administrator's, or an
// Anthropic federation secret: policy.Secret.PersonApprovesEveryRelease), and its effective judge tier and cap must
// still give name a judge of at least lifetime, the seconds the grant was given. The judge's
// authority is that effective tier and cap and not a person's, so this arm reads them where the person's arm
// reads a login: a secret handed to another person ends a grant that person must approve and did
// not, and leaves a judged one alone, no person's approval being what it rested on, while judge
// tier removed from the secret, or a cap lowered below what this grant holds, refuses it. A release meets
// that refusal first in the chain check, which ends the grant for good there (record.MayJudge and
// endJudgedGrant for a whole request, the keyed chain and endGrant for a per-key grant:
// chainVerdict); this arm holds a caller that re-checks a grant without the chain to the same
// rule. The effective tier and max-grant are in the policy version, so the release reaches
// this arm whenever either moves.
//
// The admin tag is read first, because it outranks whatever the judge tier and cap say: the admin tag's
// promise is that a person approves every release of the credential (policy.TagAdmin), and a
// release is exactly what this is deciding, so an owner who tags a secret an administrator's
// after the judge decided it stops the releases a model approved rather than only the next
// decision (judge's admin check, currentPolicyAdmits). The refusal ends the grant for good
// (errJudgedAdminSecret): the session asks again, and the judge then refuses it at decision time.
// A person's own grant of an admin secret is untouched, this arm being a judged grant's alone — a
// person approved it, which is all the tag asks.
//
// A grant with no lifetime — one that lasts until its session ends — is not live under a judge
// decider: record.MayJudge refuses a record that names no lifetime, since an unbounded grant is
// exactly what the judge's seconds are there to bound, so the judge made no such grant and no
// such grant is its.
func judgeStillDecides(set *policy.Set, name string, lifetime *int) error {
	if set.Secrets[name].PersonApprovesEveryRelease() {
		return judgedAdminSecret(name)
	}
	bound, ok := set.JudgeSeconds(name)
	switch {
	case lifetime == nil:
		return fmt.Errorf("%w: %w: %s was granted until its session ends, which the judge never decides", ErrGrantNotLive, errJudgeAuthority, name)
	case !ok:
		return fmt.Errorf("%w: %w: %s is not judge tier now", ErrGrantNotLive, errJudgeAuthority, name)
	case !record.JudgeAllowsLifetime(bound, *lifetime):
		return fmt.Errorf("%w: %w: %s's max-grant admits at most %d seconds, short of this grant's %d", ErrGrantNotLive, errJudgeAuthority, name, bound, *lifetime)
	}
	return nil
}

// errSourceMoved is stillAllowed's refusal of a name served from a source its grant's frozen one
// does not count as (sourceRule.counts): a type changed or removed, a secret replaced on AWS, the
// broker moved between stores with no second prefix to carry the grant. Values ends such a grant
// for good (endGrant).
var errSourceMoved = errors.New("source moved")

// errRequesterNotListed is stillAllowed's refusal of a granted name the secret's requesters tag
// no longer lists this requester on: the list was narrowed after the grant was made. Values and
// reuseLiveGrant end such a grant for good (endGrant), so putting the person back on the list
// never brings back a grant they held while they were off it; they ask again instead.
var errRequesterNotListed = errors.New("requester not listed")

// errRestrictedMember is the refusal of a grant to a session whose person Dispatch calls a
// restricted member (restrictedMember): a grant such a session got before the broker asked, from
// a broker that did not ask or while Dispatch called the person something else. A release, a
// reuse and an airlock connection end it for good (endGrant), so nothing that person's agents
// hold is released again.
var errRestrictedMember = errors.New("restricted member")

// errJudgedAdminSecret is judgeStillDecides's refusal of a judged grant of a secret a person now
// approves every release of under the live policy (policy.Secret.PersonApprovesEveryRelease): one
// tagged as an administrator's (policy.TagAdmin) after the model judge decided the request, or one
// retagged to the anthropic-federation type. Values and reuseLiveGrant end such a grant for good
// (endGrant), so taking the tag off again never brings back a grant no person approved; the
// session asks again, as a new request, which the judge refuses while the tag stands.
var errJudgedAdminSecret = errors.New("judged administrator's secret")

// JudgePolicy answers what the live policy says about name for the enrollment that asked,
// whether that name is withheld from its session, by any withheld name of the same source
// (policy.Set.Withholds), and whether a person approves every release of the secret
// (policy.Secret.PersonApprovesEveryRelease: an administrator's, or an Anthropic federation
// secret): the policy question the broker's model judge asks before its per-key claims and results.
//
// It re-reads everything now rather than taking what the request froze. The policy comes from
// m.Policy.Get(), the snapshot a request made minutes ago may no longer have been decided under,
// and the requester from the database through the same m.requester Create decides with, so the
// person the session acts for, the service its account still proves and the names its operator
// has taken back from it are read exactly as a decision reads them, rather than a second time in
// words of this method's own.
//
// The withheld flag is answered beside the decision because Evaluate folds a withheld name into
// its outcome — a withheld agent-tier name comes back as an approval rather than as automatic —
// so the two are not one answer: the judge decides no name its session's operator withheld,
// whatever the policy would otherwise give it.
//
// The third flag is answered beside it for the same sort of reason and off the same snapshot:
// Evaluate folds an admin tag, and a federation type, into nothing at all — such a secret is human
// tier and comes back as the ordinary approval its owner makes — so the outcome alone cannot tell
// a credential a person approves every release of from any other the owner approves. The judge
// decides none of them, whatever seconds a rules file gives it for the name, and the one snapshot
// both answers come off is what keeps the tag and the outcome from being read a policy apart.
//
// An enrollment that is no longer live (revoked, or its lease lapsed) is an error carrying
// pgx.ErrNoRows, never a decision: the judge's check fails and the request waits for its person,
// where a silent approval would grant a credential to a box that has gone. The session's person is
// asked of Dispatch first (restrictedOperator), so a restricted member's request is answered
// deny, restricted-member, before the judge spends a model call on it, and one Dispatch cannot
// be asked about is the *projectaccess.MemberKindUncheckable it returns, which decides nothing.
func (m *Machine) JudgePolicy(ctx context.Context, enrollmentID, name string) (policy.Decision, bool, bool, error) {
	enr, err := m.enrollment(ctx, enrollmentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return policy.Decision{}, false, false, fmt.Errorf("enrollment %s is no longer live: %w", enrollmentID, err)
		}
		return policy.Decision{}, false, false, err
	}
	set := m.Policy.Get()
	// The session's own rows first, so nothing stands between Dispatch's answers and the
	// evaluation that decides on them (projectFacts, atDecision).
	own, err := m.requester(ctx, m.Store.Pool, enr, projectFacts{})
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	// What Dispatch holds of the session's person and of a tagged name is read under the judge's
	// bound on Dispatch on the machine's clock, whatever ctx the caller passed (judgeDispatch):
	// these are the judge's first reads of Dispatch, and they share the judge's Dispatch phase
	// when the judge asks.
	reads, cancel := m.judgeDispatch(ctx)
	restricted, err := m.restrictedOperator(reads, enr)
	if err != nil {
		cancel()
		return policy.Decision{}, false, false, err
	}
	facts, err := m.projectFacts(reads, enr, []string{name}, set)
	cancel()
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	own.Restricted = restricted
	requester := facts.requester(own)
	decision, err := set.Evaluate(name, requester)
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	return decision, set.Withholds(requester, name), set.Secrets[name].PersonApprovesEveryRelease(), nil
}

// getRequestQuery is Get's read of request $1 with its record's approver and its unrevoked grant,
// which it reads by request_id through grants_request. A request has at most one grant (insertGrant
// writes one, once, for the request it decides), so `limit 1` picks among at most that one.
const getRequestQuery = `select r.id, r.state, r.enrollment_id, r.lifetime_seconds, r.decided_at, r.decided_by, r.decision_detail, r.record_id, cr.approver,
		(select g.id::text from grants g where g.request_id=r.id and g.revoked_at is null limit 1),
		r.state='pending' and coalesce(r.judge_until > now(), false) and (r.decision_mode='legacy' or not exists (select 1 from request_secrets k where k.request_id=r.id and k.key_result='pending' and k.key_controller='person'))
		from requests r left join credential_requests cr on cr.id = r.record_id where r.id=$1`

// Get reads one request by id. Its Approver is the approver column of its credential-request
// record, the column PendingForApprover lists the record by, so the request names exactly the
// person whose list shows it; a request with no record has none. JudgeDeciding is whether the
// judge holds it now: pending, with its judge_until ahead. Its GrantID is the request's unrevoked
// grant (getRequestQuery).
func (m *Machine) Get(ctx context.Context, id string) (Request, error) {
	var r Request
	var enrollmentID string
	err := m.Store.Pool.QueryRow(ctx, getRequestQuery, id).
		Scan(&r.ID, &r.State, &enrollmentID, &r.LifetimeSeconds, &r.DecidedAt, &r.DecidedBy, &r.Detail, &r.RecordID, &r.Approver, &r.GrantID, &r.JudgeDeciding)
	if err != nil {
		return Request{}, err
	}
	rows, err := m.Store.Pool.Query(ctx, `select name, decision from request_secrets where request_id=$1 order by name`, id)
	if err != nil {
		return Request{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var d SecretDecision
		if err := rows.Scan(&d.Name, &d.Decision); err != nil {
			return Request{}, err
		}
		r.Secrets = append(r.Secrets, d)
	}
	return r, rows.Err()
}

// OwnerAndState reads whose request requestID is, its state, and whether the model judge holds it
// (pending with judge_until ahead), in one statement. The owner is the owner of the enrollment
// the request hangs off now (Machine.owner). A caller may read and cancel the request when its own
// enrollment has the same owner (EnrollmentOwner). So a request is any enrollment's of the
// person, the Legion claim or the machine that made it, and an enrollment with no owner's alone.
// A person's pod shares its person's owner only while BROKER_POD_OPERATORS maps its account to
// that person. It reads the request's enrollment as it stands, which an adoption rewrites, so a
// request that moved with its session belongs to whoever it moved to. GET /v1/requests/{id}
// checks it before it answers, and its held read reads it again at each step while the request is
// pending. A request with no row is pgx.ErrNoRows.
func (m *Machine) OwnerAndState(ctx context.Context, requestID string) (owner, state string, judging bool, err error) {
	owner, err = m.scanOwner(m.Store.Pool.QueryRow(ctx, `select `+ownerColumns("e")+`, r.state,
		coalesce(r.state = 'pending' and r.judge_until > now() and (r.decision_mode = 'legacy' or not exists (select 1 from request_secrets k where k.request_id=r.id and k.key_result='pending' and k.key_controller='person')), false)
		from requests r join enrollments e on e.id = r.enrollment_id where r.id=$1`, requestID), &state, &judging)
	return owner, state, judging, err
}

// EnrollmentOwner is OwnerAndState's owner for an enrollment (Machine.owner). A caller's proof
// names a live enrollment, so pgx.ErrNoRows means it ended under the call.
func (m *Machine) EnrollmentOwner(ctx context.Context, enrollmentID string) (string, error) {
	return m.scanOwner(m.Store.Pool.QueryRow(ctx, `select `+ownerColumns("e")+` from enrollments e where e.id=$1`, enrollmentID))
}

// ownerColumns is the one SQL text of the columns of the enrollment aliased alias that
// Machine.owner reads: the owner it records, its id, kind, operator and subject. OwnerAndState,
// EnrollmentOwner and Cancel select these columns first, and scanOwner reads them.
func ownerColumns(alias string) string {
	return alias + `.owner, ` + alias + `.id::text, ` + alias + `.kind, ` + alias + `.operator, ` + alias + `.subject`
}

// scanOwner scans row, whose first columns are ownerColumns, and answers the owner that
// Machine.owner computes from them. It scans the columns after them into rest.
func (m *Machine) scanOwner(row pgx.Row, rest ...any) (string, error) {
	var recorded *string
	var enr enrollmentRow
	if err := row.Scan(append([]any{&recorded, &enr.ID, &enr.Kind, &enr.Operator, &enr.Subject}, rest...)...); err != nil {
		return "", err
	}
	return m.owner(recorded, enr), nil
}

// owner is whose requests enrollment enr makes, which OwnerAndState, EnrollmentOwner and Cancel
// compare. It is the owner that the enrollment records (recorded: enrollments.owner, enroll's
// ownerKey), or 'enrollment:<id>' for an enrollment that records none. No other enrollment's
// owner can spell that text. A person's pod records its person's owner, but it has that owner
// only while BROKER_POD_OPERATORS maps its account to that person (unmappedPersonPod, the test
// that requester reads too). After the setting drops the account, or maps it to another person,
// the pod's owner is 'enrollment:<id>'. The pod then reads and cancels its own requests alone,
// and its person reads none of them. The setting is in Go, so the owner is computed here and not
// in SQL.
func (m *Machine) owner(recorded *string, enr enrollmentRow) string {
	if recorded == nil || m.unmappedPersonPod(enr) {
		return "enrollment:" + enr.ID
	}
	return *recorded
}

// SessionID answers a request row's own optional session_id — an override supplied in the
// request body at Create time, distinct from the enrollment's own session_id — for
// wake.Envoy's notification target. main.go's waker tries this first and discards its error, so
// a null session_id or a request id that no longer exists both answer ("", nil); only a genuine
// Postgres failure is a non-nil error.
func (m *Machine) SessionID(ctx context.Context, id string) (string, error) {
	var sessionID *string
	err := m.Store.Pool.QueryRow(ctx, `select session_id from requests where id=$1`, id).Scan(&sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if sessionID == nil {
		return "", nil
	}
	return *sessionID, nil
}

// Grant is a live grant's public summary, for GET /v1/enrollments/self. It follows the same query
// pattern as OwnerAndState and enrollment above.
type Grant struct {
	// The grant's id, which the values and revoke routes take.
	ID string `json:"grant_id"`
	// The request it answered.
	RequestID string `json:"request_id"`
	// The login that approved it; null for a grant the policy gave automatically.
	Approver *string `json:"approver"`
	// When it expires; null for a grant that lasts until its session ends.
	ExpiresAt *time.Time `json:"expires_at"`
}

// liveGrantsQuery is LiveGrants' statement: enrollment $1's live grants (grantUnexpiredIndexed).
var liveGrantsQuery = `select id, request_id, approver, expires_at from grants g
		where enrollment_id=$1 and revoked_at is null and ` + grantUnexpiredIndexed("g") + ` order by expires_at nulls last, created_at`

// LiveGrants lists this enrollment's own live (not revoked, not expired) grants, soonest to
// expire first and those that last until the session ends last.
// The lookup is the grants row's own enrollment_id, which an adoption rewrites, so a grant that
// followed its session to another box is listed under the enrollment the session proves now and
// under no other.
func (m *Machine) LiveGrants(ctx context.Context, enrollmentID string) ([]Grant, error) {
	rows, err := m.Store.Pool.Query(ctx, liveGrantsQuery, enrollmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []Grant
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.ID, &g.RequestID, &g.Approver, &g.ExpiresAt); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// grantUnexpiredIndexed is the SQL predicate that grant alias's expiry has not passed, written as
// grants_enrollment_live_expiry (store/migrations/0056_grants_live_expiry.up.sql) keys a grant's
// expiry: a grant with no expiry, which lasts until its session ends, reads as expiring at
// infinity. Every read and state transition that asks whether a grant is live now writes it beside
// revoked_at is null, but the read of the broker's live grants (grantsForApproverQuery). The
// planner matches an expression index only to the same expression, so this text and the
// migration's are the same, and an enrollment's live grants are one range of that index, where
// `expires_at is null or expires_at > now()` cannot be one index condition.
//
// The broker's live grants are read through grants_live_expiry
// (store/migrations/0057_grants_request_and_live_expiry.up.sql), which keys the plain column so
// that no read writing this text can match it: an index on this expression alone is one the
// planner took to read every live grant of the broker and filter it by enrollment (the migration
// says when).
func grantUnexpiredIndexed(alias string) string {
	return "coalesce(" + alias + ".expires_at, 'infinity'::timestamptz) > now()"
}

// grantAndEnrollmentLive is the SQL predicate that grant alias g and its enrollment alias e are
// both live: the grant not revoked and unexpired (grantUnexpiredIndexed), and the enrollment not
// revoked and its lease not lapsed. A grant's release and every read of the proxy port ask it
// alike.
func grantAndEnrollmentLive(g, e string) string {
	return g + ".revoked_at is null and " + grantUnexpiredIndexed(g) + " and " + e + ".revoked_at is null and enrollment_lease_live(" + e + ".lease_expires_at)"
}

// insertGrant writes a grant that lasts lifetimeSeconds from now, or, when nil, until its session
// ends: a null expires_at, which endEnrollment's revoke alone ends.
func insertGrant(ctx context.Context, tx pgx.Tx, requestID, enrollmentID, approver string, lifetimeSeconds *int) (string, error) {
	id := uuid.NewString()
	_, err := tx.Exec(ctx, `insert into grants (id, request_id, enrollment_id, approver, expires_at)
		values ($1,$2,$3,$4, now() + make_interval(secs => $5))`,
		id, requestID, enrollmentID, nullable(approver), lifetimeSeconds)
	return id, err
}

type pendingRequestRow struct {
	ID       string
	Lifetime *int
	Names    []string
	// RecordBody and RecordCreatedAt are the request's credential-request record: its canonical
	// body and when it was written, which is what signedForAnotherBroker verifies it against.
	// They are pointers because the left join reads NULL in both for a request with no record,
	// which pgx scans into no string and no time.Time.
	RecordBody      *string
	RecordCreatedAt *time.Time
	// Keyed is whether the request is a per-key decision (requests.decision_mode), whose record
	// is a keyed body (requestedIdentifiers).
	Keyed bool
}

// pendingRequests returns every pending request of the enrollment for any name sorted names
// shares whose deadline has not passed (requestBeforeDeadline), oldest first, with its names, its
// lifetime and its credential-request record. Create holds every requested name's advisory lock
// before it asks (lockPendingNames), so no other Create of the enrollment can pass the lookup and
// open another record for one of those names, and one read sees every overlapping request there
// is. endBesideReusedGrant first reads straight on the pool, under no lock, only to tell whether
// any request is signed for another broker address, and ends what a second read under those locks
// finds.
// A request past its deadline, though the sweep has not ended it yet, is neither kept, ended
// nor in the way: every decision of it answers ErrExpired, so a session coalesced onto it would
// wait on an answer that can never come, its approver seeing only a request nobody can approve,
// and one refused over it (ErrRequestPending) could ask again only once the sweep had run. The new
// request opens a record of its own instead, listed pending beside the expired one, and the sweep
// expires the old one, whichever broker address its record is signed for.
// It reads the requests row's own enrollment_id, so a card that moved with its session is found
// under the enrollment holding it now: the moved session coalesces onto the card a person is
// already holding rather than opening a second one, and the box it moved off, which holds the
// card no longer, is refused nothing.
// It reads each request's credential-request record beside it, so Create can tell each one
// signed for another broker address (signedForAnotherBroker) and end it, and keep every other one
// (endSignedForAnotherBroker). The record is a left join, so a request with no record is still
// found. The order is the request's created_at and then its id, a total order, so two
// transactions that end the same requests take their row locks in one order.
// It reads every row and closes them before it returns: a caller that ends requests does so in
// the same transaction, and a pgx transaction runs no statement while rows of its connection are
// open.
func pendingRequests(ctx context.Context, q querier, enrollmentID string, sorted []string) ([]pendingRequestRow, error) {
	rows, err := q.Query(ctx, `select req.id, req.lifetime_seconds, array_agg(s.name order by s.name),
			cr.body, cr.created_at, req.decision_mode = 'per-key'
		from requests req join request_secrets s on s.request_id=req.id
		left join credential_requests cr on cr.id = req.record_id
		where req.enrollment_id=$1 and req.state='pending' and `+requestBeforeDeadline+` and exists (
			select 1 from request_secrets matching where matching.request_id=req.id and matching.name = any($2)
		) group by req.id, req.lifetime_seconds, req.created_at, req.decision_mode, cr.id, cr.body, cr.created_at order by req.created_at, req.id`, enrollmentID, sorted)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRequestRow, error) {
		var p pendingRequestRow
		err := row.Scan(&p.ID, &p.Lifetime, &p.Names, &p.RecordBody, &p.RecordCreatedAt, &p.Keyed)
		return p, err
	})
}

// sameLifetime answers whether a and b are the same lifetime, nil (until the session ends) only
// beside nil.
func sameLifetime(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// signedForAnotherBroker reports whether pending request p's record is signed for another broker
// address: its request object does not verify for this broker, by the check PendingForApprover
// lists a record by (requestedIdentifiers), because its aud names neither Machine.Audience's
// origin nor, for a machine login, Machine.EdgeAudience's (record.VerifyStoredRequestObject,
// record.ErrAudienceMismatch). Such a request can be decided by no person and no judge here: no
// approver's list shows it and the judge was never handed it. A request with no record, a body
// that does not parse and every other refusal (a signature, a time) answer false, so Create keeps
// such a request and applies the one-pending-request rule to it: the broker's move is the one
// reason it ends one.
func (m *Machine) signedForAnotherBroker(p pendingRequestRow) bool {
	if p.RecordBody == nil || p.RecordCreatedAt == nil {
		return false
	}
	_, _, _, err := m.requestedIdentifiers(*p.RecordBody, p.Keyed, *p.RecordCreatedAt)
	return errors.Is(err, record.ErrAudienceMismatch)
}

// querier is what a read takes to run inside a transaction or straight on the pool.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// liveMatch is one row matchingRequests answers: a request whose names are exactly the ones asked
// for, the live grant the row named beside it, and the names' target and GitHub-field columns
// (granted: requestedSecret's target, gitHubAppField and gitHubAppReadOnly alone, of each name the
// policy did not deny), which sameTarget and sameGitHubAppField read.
type liveMatch struct {
	requestID, grantID string
	granted            []requestedSecret
}

// matchedName is one name's target and GitHub-field columns as reuseLookupQuery's scopes
// aggregate writes them.
type matchedName struct {
	Account           string   `json:"account"`
	Repositories      []string `json:"repositories"`
	GitHubAppField    bool     `json:"github_app_field"`
	GitHubAppReadOnly *bool    `json:"github_app_read_only"`
}

// matchingRequests runs query (whose rows are a request id, that request's own live grant's id,
// that request's secret names and the target and GitHub-field columns of each of them the policy
// did not deny, with $1 bound to enrollmentID, $2 to lifetime, the asked lifetime, and $3 to
// named, whether the signed request names that lifetime) and answers every request whose names
// are exactly sorted, each with the grant its row named, in the query's own order, or none. Names
// are compared as sets of whole strings, never as one joined string, so a name containing a
// separator cannot pass for two names. The grant's id is read beside the request's rather than
// looked up again because reuseLiveGrant ends exactly the grant this row matched when the policy
// no longer allows it.
// It reads every row and closes them before it returns, so no connection is held open while the
// caller checks each match, which reads and writes on connections of its own.
// Which column $1 is compared against is the query's own; reuseLookupQuery names both the grants
// row's and the requests row's own enrollment_id, the columns an adoption rewrites.
func matchingRequests(ctx context.Context, q querier, query, enrollmentID string, lifetime *int, named bool, sorted []string) ([]liveMatch, error) {
	rows, err := q.Query(ctx, query, enrollmentID, lifetime, named)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []liveMatch
	for rows.Next() {
		var match liveMatch
		var names []string
		var scopes []matchedName
		if err := rows.Scan(&match.requestID, &match.grantID, &names, &scopes); err != nil {
			return nil, err
		}
		sort.Strings(names)
		if !slices.Equal(names, sorted) {
			continue
		}
		match.granted = make([]requestedSecret, len(scopes))
		for i, s := range scopes {
			match.granted[i] = requestedSecret{target: record.Target{Account: s.Account, Repositories: s.Repositories},
				gitHubAppField: s.GitHubAppField, gitHubAppReadOnly: s.GitHubAppReadOnly}
		}
		matches = append(matches, match)
	}
	return matches, rows.Err()
}

// reuseLookupQuery is the statement reuseLiveGrant hands matchingRequests: the live grants (not
// revoked, not expired) of enrollment $1, newest first, each with its request, where that request
// is $1's too and is granted, and the grant answers the asked lifetime $2, and with that request's
// secret names and the target and GitHub-field columns of each name the policy did not deny, as
// requestedSecrets reads them. A grant answers $2 when its request asked for that very lifetime,
// as a reuse always answered, however little of it is left. When the signed request names no
// lifetime ($3 false, so $2 is Create's default), a grant that covers $2 answers it too: one with
// no expiry, lasting until its session ends, or, where $2 is a lifetime, one that lasts at least
// that long from now. So an ask for no lifetime (until the session ends) is covered only by a
// grant with no expiry or by one whose request asked for no lifetime either. An ask whose signed
// request names a lifetime (agent-secrets --ttl) is answered by the equal lifetime alone: the
// answer is the grant's own request, whose lifetime the deployed client compares with its --ttl,
// and it ends a grant whose lifetime differs, or refuses a reused one (cmd/cipher's
// grantedLifetime), so a grant that covered such an ask would be ended or refused rather than
// used. It reads the live grants alone (grantUnexpiredIndexed), then each grant's request by
// requests' primary key, and that request's names by request_secrets'. A request with no
// request_secrets row answers no row (n.names is not null), as a join of request_secrets would.
// It is built once, rather than on each call, since grantUnexpiredIndexed is spliced into it.
//
// The lateral over requests ends in `offset 0`, which keeps the planner from pulling it up into a
// plain join of the statement. Pulled up, the generic plan a prepared statement settles on reads
// every request of the enrollment through requests_enrollment and hashes them against the
// grants, which is the read of every request this statement exists to avoid.
var reuseLookupQuery = `select r.id, g.id::text, n.names, n.scopes from grants g
	cross join lateral (
		select r.id from requests r
		where r.id=g.request_id and r.enrollment_id=$1 and r.state='granted' and (
			r.lifetime_seconds is not distinct from $2 or (not $3 and (g.expires_at is null or ($2::int is not null and g.expires_at >= now() + make_interval(secs => $2))))
		)
		offset 0
	) r
	cross join lateral (select array_agg(s.name) names,
			jsonb_agg(jsonb_build_object('account', coalesce(s.target_account, ''), 'repositories', s.target_repositories,
				'github_app_field', s.github_app_field, 'github_app_read_only', s.github_app_read_only)) filter (where s.decision <> 'deny') scopes
		from request_secrets s where s.request_id=r.id) n
	where g.enrollment_id=$1 and g.revoked_at is null and ` + grantUnexpiredIndexed("g") + ` and n.names is not null
	order by g.created_at desc`

// reuseLiveGrant answers Create's own "request (or reuse the live grant)" contract: an exact
// name-set match (never a subset or superset — the same matching rule coalescing uses for pending
// requests) of the same target (the zero record.Target for none: a grant
// releases its own request's scope, so a grant of another target, or of none, is no candidate,
// sameTarget), whose grant answers the asked lifetime (reuseLookupQuery: the lifetime Create would
// write on a new request, after its default, which the grant's own request asked for, or, where
// the signed request names no lifetime, named false, which the grant covers), against a still-live
// grant (not revoked, not expired) under this enrollment is returned as-is, with its own expiry,
// with no new request row and no new record, as long as
// the policy it was decided under is still current, no granted name is a service's
// (anyServiceOwned: the policy's version does not cover which service BROKER_SERVICES' accounts
// prove), no granted name carries a requesters tag (anyListed: an entry naming a service
// matches by those same accounts, and one naming a group by the group's members), no granted name
// is a group's (anyGroupOwned: the version does not cover the group's members), no granted name
// is tagged with a project (anyProjectTagged: whether it is private is Dispatch's) and the grant
// is no person's pod's (personPodGrant: the policy's version does not cover which person
// BROKER_POD_OPERATORS maps the pod's account to), or the current policy still allows it to the
// session (stillAllowed, the check Values makes, which holds a judged grant to the judge its
// name's tags still give it, over the grant's own lifetime, and refuses one whose secret the
// policy now tags as an administrator's), and its whole approval chain still verifies
// (grantAuthority and chainVerdict, the check Values makes, the chain read first). A caller that already
// holds a live grant for these exact names never re-asks a human who already approved it, a policy
// tightened since then is never bypassed by reuse, and neither is a chain that no longer verifies.
// Every exact match is a candidate, newest grant first, and each gets those checks in turn. A
// candidate whose chain fails, or whose group approval has lapsed, is passed over for the next,
// and logged (GrantChainInvalidMessage, GrantApproverLapsedMessage, at=reuse). A grant a
// requesters group not read in the last two hours pauses (policy.ReasonRequesterGroupUnread)
// answers no reusable grant and is not ended, as Values leaves it. A session's next enrollment
// adopts its earlier enrollment's live grants (enroll.go, adopt), so a session that moved here
// from a broker of another BROKER_PUBLIC_URL sharing this
// database can hold that broker's grant, whose chain fails here ("aud does not match"), and,
// after its first grant here, a newer one of this broker for the same names. Without the order,
// Postgres may answer the old grant first on any call, which would ask a person or the judge
// again on each until the old grant expired. Newest first,
// the grant the session was given last is the one handed back, and an older one is checked, and
// its failed chain logged, only when every newer one was passed over. Every other outcome stops
// at that candidate, as with one: a policy end (below) answers no reusable grant, a grant no
// longer live answers none, and any other error is returned. With no candidate left there is
// none, and Create asks afresh.
// A grant whose secret no longer lists this requester, and a judged grant of a secret a person now
// approves every release of (an administrator's, or an Anthropic federation secret), are not
// merely passed over: each is ended for good here, as
// Values ends it (errRequesterNotListed, errJudgedAdminSecret), and Create goes on to ask for
// the names afresh — the denied request that tells the session why, where the list dropped it,
// and the card the tag's own person answers, where the tag ended it. A session whose person
// Dispatch calls a restricted member (enrollmentRow.Restricted, which Create asked before this)
// has the grant ended before any name is re-checked (restrictedMember), and Create goes on to the
// denied request that names restricted-member.
// An automatic grant a person's pod got as that person is not ended once BROKER_POD_OPERATORS no
// longer maps the pod's account to that person, but its re-check refuses it (ErrGrantNotLive),
// which answers no reusable grant, so Create asks for the names afresh. The grant is reusable
// again when the entry comes back. The exception is a grant whose secret's requesters tag names
// the person: the secret no longer lists the requester, so the grant is ended for good, as the
// paragraph above says (errRequesterNotListed).
// A grant whose own lifetime is over a max-grant added or lowered since its request was decided
// is ended for good here too, as its release ends it (checkRelease, overMaxGrant): an ask that
// names no lifetime can take a default shorter than the grant holds, and so pass Create's
// max-grant check, which reads the asked lifetime alone.
// A grant of which a granted name's profile is not the one its request recorded is ended for
// good here too, whatever the policy's version, as its release ends it, in the release's order:
// after that name's re-check, so a name the policy merely stops serving still only pauses the
// grant (checkRelease, profileChanged). It was decided under the old entry, and handing it back
// would answer Create with a grant whose first release fails. Create goes on to ask for the names
// afresh under the entry served now, and putting the old entry back does not revive the grant.
// No live grant holds a withheld name, or a profile of a withheld source, nobody approved: the
// withhold ended each one (withhold).
// The lookup (reuseLookupQuery) keeps a grant only where both its grants row and its requests row
// name the caller's enrollment. An adoption rewrites both rows in one transaction (enroll's
// moveHeld), so a session that enrolled on another box gets back the grant that moved with it
// instead of asking a person a second time for names it already holds
// (TestTheMovedSessionAsksAgainAndGetsTheSameGrantBack). No writer leaves the two rows naming
// different enrollments: insertGrant is given the request's own enrollment (Create, and
// ApplyDecision, whose attempt is abandoned when the request moved under it), and a grant whose own
// row names another enrollment than the caller's is one its release refuses the caller anyway
// (checkRelease, ErrNotYours).
//
// Reuse runs under set, the set Create captured, in two steps, as a release does (checkRelease).
// The chain of each candidate of the asked target and GitHub field (sameTarget and
// sameGitHubAppField, on the lookup's columns) is checked first, on the pool, where the chain
// check always ran (grantAuthority), and decides nothing on its own; a candidate of another target or
// field is passed over in the transaction before its chain's verdict (reuseUnder), so its chain is
// never checked. Dispatch's answers (enr.Restricted, facts) came before it, in Create. Then one
// fenced transaction (beginFenced) reads the head for share and
// compares it with set before anything else, and holds that lock through the lookup, the
// candidates' rows, the chain's verdict on each (chainVerdict) and every re-check, so every grant
// end, a judge tier/cap end included, commits under it, and a reuse answers only under the committed
// head. A grant the lookup finds there that the chain check did not read, one made in between, is
// passed over, and the ask is answered as if it were not there. A reuse writes no request, record
// or decision, and leaves the grant's request with the revision it was decided under. A head
// that moved ahead of set answers errPolicyBehind, or policy.ErrPolicyStale, with nothing
// committed (Create's fenced). The chain check reads set's effective judge tier and cap (grantAuthority), so the head
// compare that finds the head equal to set holds the chain to the committed head too, and the
// chain's verdict reads the set the chain read.
func (m *Machine) reuseLiveGrant(ctx context.Context, enr enrollmentRow, sorted []string, lifetime *int, named bool, set *policy.Set, target record.Target, facts projectFacts, narrowing *GitHubAppNarrowing) (Request, bool, error) {
	read, err := matchingRequests(ctx, m.Store.Pool, reuseLookupQuery, enr.ID, lifetime, named, sorted)
	if err != nil || len(read) == 0 {
		return Request{}, false, err
	}
	chains := make(map[string]chainRead, len(read))
	if !enr.Restricted {
		for _, match := range read {
			if !sameTarget(match.granted, target) || !sameGitHubAppField(match.granted, narrowing) {
				continue
			}
			var c chainRead
			c.granted, err = requestedSecrets(ctx, m.Store.Pool, match.requestID)
			if err != nil {
				return Request{}, false, err
			}
			c.recordID, c.keyed, c.err = m.grantAuthority(ctx, match.grantID, set, c.granted, true)
			chains[match.grantID] = c
		}
	}
	tx, err := m.beginFenced(ctx, set, false)
	if err != nil {
		return Request{}, false, err
	}
	defer tx.Rollback(ctx)
	requestID, err := m.reuseUnder(ctx, tx, enr, sorted, lifetime, named, set, target, facts, narrowing, chains)
	if err := tx.finish(ctx, err); err != nil || requestID == "" {
		return Request{}, false, err
	}
	r, err := m.Get(ctx, requestID)
	if err != nil {
		return Request{}, false, err
	}
	return r, true, nil
}

// chainRead is what the chain check (grantAuthority) read of one grant before the fenced
// transaction of a release or a reuse: the record the grant rests on and the chain's refusal, nil
// where it verifies.
type chainRead struct {
	recordID string
	err      error
	keyed    bool
	granted  []requestedSecret
}

// reuseUnder is reuseLiveGrant's checks in tx, its fenced transaction, over the candidates the
// lookup finds there, newest first, each with the chain check chains read of it: the request the
// first candidate that passes every check rests on, or "" where none does, with the grant ends the
// checks made in tx.
func (m *Machine) reuseUnder(ctx context.Context, tx *fencedTx, enr enrollmentRow, sorted []string, lifetime *int, named bool, set *policy.Set, target record.Target, facts projectFacts, narrowing *GitHubAppNarrowing, chains map[string]chainRead) (string, error) {
	matches, err := matchingRequests(ctx, tx, reuseLookupQuery, enr.ID, lifetime, named, sorted)
	if err != nil {
		return "", err
	}
candidates:
	for _, match := range matches {
		if enr.Restricted {
			if ended := m.endGrant(ctx, tx, match.grantID, restrictedMember()); !errors.Is(ended, ErrGrantNotLive) {
				return "", ended
			}
			return "", nil
		}
		chain, read := chains[match.grantID]
		if !read {
			continue
		}
		granted, err := requestedSecrets(ctx, tx, match.requestID)
		if err != nil {
			return "", err
		}
		if !sameTarget(granted, target) || !sameGitHubAppField(granted, narrowing) {
			continue
		}
		// The grant's own lifetime is its request's, the one every re-check below holds it to, as
		// its release does (checkRelease): the asked lifetime is only what the grant covers.
		var rulesVersion, decidedBy string
		var grantLifetime *int
		if err := tx.QueryRow(ctx, `select rules_version, coalesce(decided_by, ''), lifetime_seconds from requests where id=$1`, match.requestID).Scan(&rulesVersion, &decidedBy, &grantLifetime); err != nil {
			return "", err
		}
		// The chain first, as a release checks it: one that fails, or a group approval that has
		// lapsed, is passed over for the next candidate, its lines written as a release writes
		// them.
		if chain.err != nil && !errors.Is(chain.err, record.ErrApproverNotAdmittedNow) {
			err := m.chainVerdict(ctx, tx, set, match.grantID, enr.ID, "reuse", granted, chain)
			if errors.Is(err, ErrGrantChainInvalid) || errors.Is(err, ErrGrantNotLive) {
				continue candidates
			}
			return "", err
		}
		// The chain read installed each actor's content-addressed authority.
		granted = chain.granted
		recheck := rulesVersion != set.Version || anyServiceOwned(set, granted) || anyListed(set, granted) || anyGroupOwned(set, granted) || anyProjectTagged(set, granted) || personPodGrant(enr) || slices.ContainsFunc(granted, func(g requestedSecret) bool { return g.scoped })
		var requester policy.Requester
		if recheck {
			if requester, err = m.requester(ctx, tx, enr, facts); err != nil {
				return "", err
			}
			// Create read Dispatch's project answers before this transaction: past their bound
			// at this use they decide nothing (factsHeld).
			if err := m.factsHeld(facts); err != nil {
				return "", err
			}
		}
		if err := m.checkGrantedAuthority(ctx, tx, match.grantID, set, granted, grantLifetime, requester, recheck); err != nil {
			// A lapsed group approval's line follows the record's group, as a release's does.
			m.noteLapsedApprover(match.grantID, chain.recordID, "reuse", granted, lapseOf(chain, err))
			if errors.Is(err, ErrGrantNotLive) {
				return "", nil
			}
			return "", err
		}
		if chain.err != nil {
			m.noteLapsedApprover(match.grantID, chain.recordID, "reuse", granted, chain.err)
			continue candidates
		}
		var live bool
		if err := tx.QueryRow(ctx, `select `+grantAndEnrollmentLive("g", "e")+` from grants g join enrollments e on e.id=g.enrollment_id where g.id=$1 and g.enrollment_id=$2`, match.grantID, enr.ID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return "", err
		}
		if !live {
			return "", nil
		}
		return match.requestID, nil
	}
	return "", nil
}

// RecordKind reads a credential-request record's own kind ("agent_secret" or
// "launcher_credential") — the one column api.decideRecord needs before it knows which service
// decides a record id. pgx.ErrNoRows means no such record.
func (m *Machine) RecordKind(ctx context.Context, recordID string) (string, error) {
	var kind string
	err := m.Store.Pool.QueryRow(ctx, `select kind from credential_requests where id=$1`, recordID).Scan(&kind)
	return kind, err
}

// RelayedRecordKind reads the kind for a relayed decision. The broker's own approval page
// uses RecordKind instead, since that page does not decide box-approve requests.
func (m *Machine) RelayedRecordKind(ctx context.Context, recordID string) (string, error) {
	kind, err := m.RecordKind(ctx, recordID)
	if !errors.Is(err, pgx.ErrNoRows) {
		return kind, err
	}
	var found bool
	if err := m.Store.Pool.QueryRow(ctx, `select true from person_signin_approve_requests where id=$1`, recordID).Scan(&found); err != nil {
		return "", err
	}
	return wire.KindPersonSignInApprove, nil
}

// JudgeHolds reports whether the model judge holds the request of a credential-request record now:
// the request is pending and its judge_until lies ahead. It reads that one fact and not the
// record, so api.decideRecord can say JUDGE_DECIDES for a record whose signed request verifies for
// no audience of this broker's, which ReadRecord refuses. A record with no request (a machine
// login) is held by nobody.
func (m *Machine) JudgeHolds(ctx context.Context, recordID string) (bool, error) {
	var held bool
	err := m.Store.Pool.QueryRow(ctx, `select coalesce(bool_or(r.state = 'pending' and r.judge_until > now() and (r.decision_mode = 'legacy' or not exists (select 1 from request_secrets k where k.request_id=r.id and k.key_result='pending' and k.key_controller='person'))), false)
		from requests r where r.record_id=$1`, recordID).Scan(&held)
	return held, err
}

// Session is the two possibly-differing session ids a credential-request record can name, read
// independently: Enrollment is the id the requesting session's own enrollment stated when it
// enrolled (enrollments.session_id — agentbox's --session-id, or the Legion daemon's worker claim
// session), Request is the id the request itself stated as an unsigned override in its body at
// Create time (requests.session_id). Either is empty when that id was never set; a machine login
// (kind launcher_credential, which has no request row and no requesting enrollment) always answers
// both empty. An id outlives its enrollment's revocation: enrollments.session_id is never cleared,
// only revoked_at is set, so the join below still finds it.
type Session struct {
	Request    string
	Enrollment string
}

// PendingSummary is one credential-request record for GET /v1/pending: its id, kind, the plain
// identifiers its request object names (secret names for agent_secret, the single host for
// launcher_credential), when it was requested, the session it names, its state and its deadline,
// the Dispatch scopes a Dispatch sign-in asks for, and the reason its request object signed.
type PendingSummary struct {
	RecordID    string
	Kind        string
	Identifiers []string
	RequestedAt time.Time
	Session     Session
	// State is "pending" for a record a decision may still settle, and "expired" for one whose
	// deadline passed before anybody decided it, which every decision refuses (recordStateSQL).
	State string
	// ExpiresAt is the record's deadline (recordDeadlineSQL): a secret request's
	// requests.pending_expires_at, the column its decision reads, and a machine login's
	// credential_requests.expires_at.
	ExpiresAt time.Time
	// DispatchScopes is the record's own dispatch_scopes column (machine.Service.LoginDevice):
	// nil for a machine login and for a secret request, and for a Dispatch sign-in the scopes it
	// asks for, {} for one that asks none.
	DispatchScopes *[]string
	// Reason is the reason the record's request object signed, verbatim, "" where it signed none.
	Reason       string
	DecisionMode string
	Keys         []wire.KeyDecisionResp
}

// PendingStates is which records PendingForApprover lists. Its zero value asks for no state and
// lists what GET /v1/pending listed before a record had a state: every record still pending by
// what is stored, its deadline passed or not, until the expiry sweep ends it. The approval page
// lists with it, and so does a Dispatch build that sends no state. A set field asks for the
// records of that state alone, as a two-field struct so that no caller can ask for a state that
// does not exist.
type PendingStates struct {
	// Pending lists every record a decision may still settle: nobody has decided it, and its
	// deadline has not passed.
	Pending bool
	// Expired lists every record whose deadline passed before anybody decided it and that nobody
	// has dismissed (Dismiss), before the expiry sweep ends it and after.
	Expired bool
}

// requestBeforeDeadline is the SQL predicate that req, a requests row, has not reached its
// deadline: its pending_expires_at is after now(), the moment the decision compares it with
// (applyDecisionAttempt's `pending_expires_at <= now()`). A request with no pending_expires_at
// has no deadline to pass. Create writes one on every request it leaves pending (insertRequest),
// and has since the first broker, so only a request decided at once has none, and such a request
// has no record; the rule says what a row with none would mean rather than leave it to whichever
// reader meets it. The sweep never expires such a row (requestsPastDeadline) and no decision
// refuses it as expired, so it stays pending. It is a constant over one alias, rather than a
// function of the alias, so the constant statements below can be built from it.
const requestBeforeDeadline = `(req.pending_expires_at is null or req.pending_expires_at > now())`

// recordStateSQL is the one SQL rule for whether a credential-request record is pending, held for
// the model judge or expired, over cr, its credential_requests row, and req, its requests row left
// joined on requests.record_id (none for a machine login). It is 'pending' for a record a person's
// decision may still settle, 'held' for a secret request the model judge holds before its
// deadline, 'expired' for a record whose deadline passed before anybody decided it, and null for
// every other record: one decided, or a secret request cancelled before its deadline, which never
// reached it. Expired is exactly what a decision refuses as expired, with the database's now():
//
//   - A secret request by its request row: 'expired', which the sweep wrote; or 'pending' past its
//     pending_expires_at (requestBeforeDeadline), which applyDecisionAttempt answers ErrExpired
//     before the sweep gets to it, the judge's hold or none; or 'cancelled' at or after that
//     deadline (pending_expires_at <= decided_at), a cancel that came after the deadline had
//     passed, which the requesting session (Cancel) or its enrollment's end writes on any pending
//     request whatever its deadline. Before its deadline, one with judge_until ahead is 'held': it
//     is no person's yet, so no list shows it and Dismiss refuses it as not expired; once the hold
//     ends (handed over, or run out) it is 'pending'.
//   - A machine login by its terminal event: an 'expired' event, which the sweep wrote
//     (machine.Service.ExpirePending); or none, with expires_at passed, which machine's
//     ApplyDecision answers ErrLoginExpired. Nothing cancels a machine login.
//
// The terminal-event predicate is spelled literally, as pendingForApproverQuery's doc comment says
// why, so the subquery reads credential_request_decision. PendingForApprover lists by it, Dismiss
// refuses by it, and ReadRecord reads a record still pending past its deadline as expired by it.
const recordStateSQL = `case cr.kind
		when 'agent_secret' then case
			when req.state = 'pending' and ` + requestBeforeDeadline + ` and req.judge_until > now()
				and (req.decision_mode = 'legacy' or not exists (select 1 from request_secrets k where k.request_id=req.id and k.key_result='pending' and k.key_controller='person')) then 'held'
			when req.state = 'pending' and ` + requestBeforeDeadline + ` then 'pending'
			when req.state = 'pending' then 'expired'
			when req.state = 'expired' then 'expired'
			when req.state = 'cancelled' and req.pending_expires_at <= req.decided_at then 'expired'
		end
		when 'launcher_credential' then case coalesce((select ev.event from credential_request_events ev
				where ev.record_id = cr.id and ev.event in ('approved','denied','expired','cancelled')), '')
			when 'expired' then 'expired'
			when '' then case when cr.expires_at <= now() then 'expired' else 'pending' end
		end
	end`

// recordDeadlineSQL is the deadline of the record cr whose requests row is req, as recordStateSQL
// reads it: a secret request's pending_expires_at, the column its decision compares, and a machine
// login's own expires_at. Create writes the two columns of a secret request from one value
// (createPending), so the record's own expires_at stands in for a request row with none.
const recordDeadlineSQL = `coalesce(req.pending_expires_at, cr.expires_at)`

// pendingListFrom is the select list, the joins and the approver filter of both of
// PendingForApprover's statements, which differ only in what they keep of the approver's records
// and in their order. The approver scan is credential_requests_approver
// (store/migrations/0011_credential_requests_approver.up.sql) in both: either one reads every
// record of the approver, as the one statement before records had a state already did, and
// keeps those of the states it lists. Each row's state is recordStateSQL's, read once in a
// lateral of its own, so a statement that filters on it, orders by it and answers it reads one
// value. The lateral's `offset 0` keeps the planner from pulling it up into the statement, which
// would copy recordStateSQL into the filter, the select list and the sort key and run a machine
// login's terminal-event read once for each copy.
//
// The two left joins read each row's session: req on requests.record_id, the same column
// requests_record (0008_lookup_indexes.up.sql) already indexes for ReadRecord, and enr on
// credential_requests' own enrollment_id, its primary-key lookup into enrollments. req is also the
// request row recordStateSQL and recordDeadlineSQL read.
//
// A session's move re-points its requests row and not the append-only record, so enr is the
// enrollment that asked and cur the one the request hangs off now. enr is read for its session id,
// and both for the projects their credentials name (credentialColumns, currentCredentialColumns,
// credentialsProjects): an adoption moves a session's rows only to another enrollment of the same
// session id (the carry pair enroll.Create matches on), so that id is the one the enrollment
// holding the request names too, but the projects the two credentials name can differ. Which
// records are pending comes from the requests rows, which move, so a moved card is listed once and
// the box it moved off lists it no more. A request the model judge holds (judge_until ahead) is
// no person's yet: recordStateSQL reads it as neither pending nor expired while its deadline has
// not passed, so neither statement lists it until its hold has ended (handed over, or run out),
// and past its deadline it reads expired, as every request does.
//
// An agent_secret record waiting on $2, record.AnyoneApprover, is read with the person its notify
// column names (responsiblePerson), and PendingForApprover chooses whose list holds it
// (listedInStead for a row whose responsible person is another). A launcher_credential record
// carries no notify, so it is listed for everyone. A record waiting on a group, group:<address>,
// is listed for each of the groups $3 names, the fresh groups the group reader lists the person in
// (Machine.Groups' GroupsOf), in the group form. Each row carries the approver it waits on, so the
// list tells a person's own machine login from a row that waits on them only as one of its
// approvers (approverRow), and its own dispatch_scopes column, which says whether a machine login
// is a Dispatch sign-in and the scopes it asks for (machine.Service.LoginDevice).
const pendingListFrom = `select cr.id, cr.kind, cr.approver, cr.body, cr.created_at, coalesce(req.session_id, ''), coalesce(enr.session_id, ''),
		s.state, ` + recordDeadlineSQL + `, coalesce(cr.notify, ''), cr.dispatch_scopes, ` + credentialColumns + `, ` + currentCredentialColumns + `, coalesce(req.decision_mode,'legacy')
	from credential_requests cr
	left join requests req on req.record_id = cr.id
	left join enrollments enr on enr.id = cr.enrollment_id
	left join enrollments cur on cur.id = req.enrollment_id
	cross join lateral (select ` + recordStateSQL + ` as state offset 0) s
	where cr.id in (
		select owned.id from credential_requests owned
			where owned.approver=$1 or owned.approver=$2 or owned.approver=any($3::text[])
		union
		select r.record_id from request_secrets k join requests r on r.id=k.request_id
			where r.decision_mode='per-key' and k.key_result='pending'
			and (k.key_approver=$1 or k.key_approver=$2 or k.key_approver=any($3::text[]))
			and (k.key_controller='person' or r.judge_until<=now() or r.pending_expires_at<=now())) and `

// credentialColumns are the enrollment's columns namedProjects reads, over a left join aliased
// enr, in the order a scan into enrollmentRow's Kind, Operator, Subject, Issuer and Projects takes
// them (credentialDest). A record no enrollment asked answers an empty kind, which names no
// project.
const credentialColumns = `coalesce(enr.kind, ''), enr.operator, enr.subject, enr.issuer, coalesce(enr.projects, '{}')`

// currentCredentialColumns are credentialColumns over a left join aliased cur: the enrollment a
// request hangs off now, where enr is the one that asked. A record with no request (a machine
// login) answers an empty kind, which names no project.
const currentCredentialColumns = `coalesce(cur.kind, ''), cur.operator, cur.subject, cur.issuer, coalesce(cur.projects, '{}')`

// credentialDest is where a scan of credentialColumns or currentCredentialColumns puts each of
// its columns: e's Kind, Operator, Subject, Issuer and Projects, in that order.
func (e *enrollmentRow) credentialDest() []any {
	return []any{&e.Kind, &e.Operator, &e.Subject, &e.Issuer, &e.Projects}
}

// pendingForApproverQuery is PendingForApprover's statement for a caller that asks for no state
// (PendingStates' zero value): every record of the approver still pending by what is stored,
// newest first, which is exactly the list from before records had a state. An agent_secret record
// is that while its request row is 'pending' and the model judge does not hold it, and a machine
// login while it carries no terminal event, its deadline passed or not, so a record past its
// deadline stays on this list until the expiry sweep ends it, and leaves it then. Each row carries
// its state all the same, so a record past its deadline reads 'expired' here too. It and
// pendingOrExpiredForApproverQuery are pulled out so TestPendingForApproverAvoidsSequentialScans
// (same package) can PREPARE and EXPLAIN the exact statements the pool runs rather than copies
// that could drift from them.
//
// The launcher_credential branch's NOT EXISTS spells its terminal-event predicate literally
// (event in ('approved','denied','expired','cancelled')) rather than binding
// record.TerminalEventNames() as a parameter, and so does recordStateSQL's subquery, which both
// statements read, for the same reason machine.ExpirePending's ON CONFLICT target already does for
// the same index (credential_request_decision, store/migrations/0005_credential_requests.up.sql):
// Postgres can only recognize a partial index from a predicate it can prove implies the index's at
// plan time, which a bound parameter never does once the plan goes generic. The literal makes the
// index provably reachable in every plan shape; whether an unforced planner actually prefers it
// over hashing the far smaller matching set in one pass is then an ordinary cost comparison, which
// is why TestPendingForApproverAvoidsSequentialScans also sets enable_seqscan = off — that is what
// guarantees the index path, not the literal alone. A later change to the terminal event list must
// change these literals too, which TestPendingForApproverTerminalEventsLiteralMatchesTheList pins
// against record.TerminalEventNames().
//
// TestPendingForApproverAvoidsSequentialScans checks credential_requests,
// credential_request_events and credential_request_dismissals for a sequential scan; it pins
// nothing about how Postgres joins in req and enr (a hash join over requests and enrollments,
// measured locally at 5,000 enrollments — free to change with the planner's own cost estimates,
// and not this test's concern).
const pendingForApproverQuery = pendingListFrom + `(
		cr.kind='agent_secret' and req.state='pending' and
			(req.decision_mode='per-key' or req.judge_until is null or req.judge_until <= now())
		or cr.kind='launcher_credential' and not exists (
			select 1 from credential_request_events ev where ev.record_id=cr.id and ev.event in ('approved','denied','expired','cancelled'))
	) order by cr.created_at desc`

// pendingOrExpiredForApproverQuery is PendingForApprover's statement for a caller that asks for
// states, $4 for the pending records and $5 for the expired ones: the records of the approver
// recordStateSQL reads 'pending' while $4 holds, and those it reads 'expired' that have no row in
// credential_request_dismissals (migration 0033) while $5 holds, and, for a per-key request, a
// pending key waiting on the approver (their login, record.AnyoneApprover or one of $3's groups)
// that no dismissal took (request_secrets.key_dismissed_at, Dismiss): one person's dismissal of
// their keys leaves the request on a co-owner's list. The pending rows come first and
// the expired ones after them, each newest first, so a caller that cuts the list into pages from
// the front never pushes a record a person can still decide off its first page to show records
// nobody can.
// TestPendingForApproverAvoidsSequentialScans holds the dismissal's NOT EXISTS to the table's
// primary key, as it holds the rest of this statement to pendingForApproverQuery's indexes, and
// TestNativePendingQueryAvoidsSequentialScansOnRequestSecrets holds its reads of request_secrets,
// the key's EXISTS among them, to an index.
const pendingOrExpiredForApproverQuery = pendingListFrom + `(
		s.state = 'pending' and $4::boolean
		or s.state = 'expired' and $5::boolean and not exists (
			select 1 from credential_request_dismissals d where d.record_id = cr.id)
			and (coalesce(req.decision_mode, 'legacy') = 'legacy' or exists (
				select 1 from request_secrets k where k.request_id = req.id and k.key_result = 'pending' and k.key_dismissed_at is null
				and (k.key_approver=$1 or k.key_approver=$2 or k.key_approver=any($3::text[]))))
	) order by s.state = 'expired', cr.created_at desc`

// PendingForApprover lists the credential-request records — of either kind — that approver is
// asked to decide, and the states they are in: GET /v1/pending's exact contract, which Dispatch
// relays to each person's Inbox. Which records it lists is what states asks for: with no state,
// every record still pending by what is stored, newest first (pendingForApproverQuery); with
// states, the records a decision may still settle and the expired records nobody has dismissed
// (of a per-key request, the keys of approver's nobody has dismissed, each row holding only
// those), as states asks, the pending ones first (pendingOrExpiredForApproverQuery). Either way
// each row says whether it is pending or expired, and when its deadline is, by the one rule a
// decision refuses an expired record by (recordStateSQL), which ReadRecord and Dismiss read as well.
//
// An approver's records are every record naming approver; every record naming a group the group
// reader lists approver in now (Machine.Groups), so each member of a group owner is asked; every
// request for a shared human-tier secret, whose approver is record.AnyoneApprover, that names
// approver as the person responsible for the agent that made it, or names no such person
// (credential_requests.notify, Create's responsiblePerson), so it waits where everyone sees it, or
// names a person who may not see it (listedInStead); and every service's machine login, whose
// approver is record.AnyoneApprover too. A private project's request is on no list of a person
// outside the project (maySeeRecord), and a person Dispatch calls a restricted member, who is no
// approver of a secret or of a service's machine login (restricted_approver.go), has none of those
// rows on their list, whichever of those arms names them; their own machine logins stay on it. Who
// may decide is not this list's to say: anyone signed in decides a shared secret's request from its
// page whether or not it is listed for them (record.MayDecide), within the person rule. A service's
// login a broker from before that rule opened names a person instead and is listed for that person
// alone, though anyone who types its code may decide it (record.MayDecide); it is a service's login
// still, which no person holds as their own, so a restricted member it names has it on no list.
// Whether an agent_secret record is still pending is read from its request
// row: every writer moves the request out of 'pending' together with the record's terminal event
// (endPendingRequests, applyDecisionAttempt), but a request an ended enrollment cancelled
// before endEnrollment wrote that event carries none, so the request row is the truth. A machine
// login has no request row and is pending while it carries no terminal decision event, matching
// credential_request_decision's own partial index — see pendingForApproverQuery's own comment for
// why that match requires a literal predicate, not record.TerminalEventNames() bound as a
// parameter. The approver scan itself is credential_requests_approver
// (store/migrations/0011_credential_requests_approver.up.sql): with 300,000 historical rows and
// no index, this was one sequential scan of the whole table on every 15 s poll tick of every open
// Dispatch tab (336 ms).
//
// A record whose signed request does not verify for this broker — one signed for another
// BROKER_PUBLIC_URL, after the public URL changed while it waited or when a second broker shares
// this database — is left out of the list, and the list goes on. That record can be decided by no
// broker that cannot verify it, and returning its error instead answered 503 to the approval page
// and GET /v1/pending for every request of that approver until the record expired, up to the whole
// pending window. A record left out is logged once (leaveOut), with one exception: an expired
// record left out of a list that asks for states is not logged at all. Such a list reads that
// record until somebody dismisses it, which nobody does to a record no list shows, so a line about
// it would come back every leftOutRetention for as long as the broker runs and say nothing anybody
// can act on. A list with no state reads an expired record only until the sweep ends it, and its
// one line is the one it always wrote. Any other failed read of a record in the database, a
// per-key request's keys among them (scopedPendingSummary), fails the list, which GET /v1/pending
// answers 500: a list without that record would read to the Inbox as nothing waiting.
func (m *Machine) PendingForApprover(ctx context.Context, approver string, states PendingStates) ([]PendingSummary, error) {
	login := record.CanonicalLogin(approver)
	query, args := pendingForApproverQuery, []any{login, record.AnyoneApprover, m.groupApprovers(login, true)}
	byState := states != (PendingStates{})
	if byState {
		query, args = pendingOrExpiredForApproverQuery, append(args, states.Pending, states.Expired)
	}
	rows, err := m.Store.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingSummary
	// seen is what each row's listing reads beside it: for an agent-secret row the credential
	// projects and reason the person rule (maySeeRecord) reads, and the person the record names as
	// responsible (notify); and for every row whether it waits on the reader only as one of its
	// approvers. It is kept beside out and read only once the rows are closed, so no call to
	// Dispatch holds the pooled connection the read does.
	type seen struct {
		sessionProjects []string
		reason          string
		notify          string
		// approverRow is a row that waits on the reader only as one of its approvers
		// (approverRow): every agent-secret row, and every service's machine login.
		approverRow bool
	}
	var reads []seen
	for rows.Next() {
		var id, kind, approverOf, canonical, requestSession, enrollmentSession, state, notify, mode string
		var createdAt, expiresAt time.Time
		var dispatchScopes *[]string
		var asked, current enrollmentRow
		if err := rows.Scan(slices.Concat([]any{&id, &kind, &approverOf, &canonical, &createdAt, &requestSession, &enrollmentSession, &state, &expiresAt, &notify, &dispatchScopes},
			asked.credentialDest(), current.credentialDest(), []any{&mode})...); err != nil {
			return nil, err
		}
		if mode != "per-key" {
			mode = ""
		}
		identifiers, reason, service, err := m.requestedIdentifiers(canonical, mode == "per-key", createdAt)
		if err != nil {
			if !byState || state != "expired" {
				m.leaveOut(id, kind, expiresAt, err)
			}
			continue
		}
		out = append(out, PendingSummary{
			RecordID: id, Kind: kind, Identifiers: identifiers, RequestedAt: createdAt,
			Session: Session{Request: requestSession, Enrollment: enrollmentSession},
			State:   state, ExpiresAt: expiresAt, DispatchScopes: dispatchScopes, Reason: reason, DecisionMode: mode,
		})
		reads = append(reads, seen{sessionProjects: m.credentialsProjects(asked, current), reason: reason, notify: notify, approverRow: approverRow(kind, approverOf, login, service == "")})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// Every agent-secret row here waits on the reader as one of its approvers: by their own login,
	// record.AnyoneApprover or a group; and so does every service's machine login an older broker
	// opened, which waits on record.AnyoneApprover or on a person it named, and is no person's own.
	// A person Dispatch calls a restricted member is no approver of either, so their list holds none
	// of those rows; and while Dispatch cannot say, it holds none either, failing closed for this
	// read alone (listApprovesSecrets). The member kind is asked once the rows are closed, and only
	// when the list holds such a row, so a list of the reader's own machine logins asks Dispatch
	// nothing.
	approves := true
	if slices.ContainsFunc(reads, func(s seen) bool { return s.approverRow }) {
		approves = m.listApprovesSecrets(ctx, login, "pending")
	}
	// Each agent-secret row is listed for the person responsible for it, and for everyone where it
	// names none (responsiblePerson), and in either case only for a reader who may see it: a
	// private project's request is left off the list of everyone outside the project, since its
	// names and its reason are that project's (maySeeRecord). The reader's own rows are read at
	// once, listRowsAtOnce at a time, within the list's clock for them, listOwnRowsBound from here:
	// a request Dispatch cannot answer for, or has not answered for when that clock runs out, is
	// left off, failing closed for that row alone, and logged (logRowUnanswered), and every other
	// row is listed, so one project Dispatch is slow to answer, or never answers, costs the list
	// the rows that name it and no other, up to listRowsAtOnce's bound. A row whose responsible
	// person is someone else is listed only where that person may
	// not see it (listedInStead), within a clock of those rows' own, listFallbackBound
	// from here, so that however many people's rows touch a project, and however slowly Dispatch
	// answers, they cannot keep the list from its caller. Such a row left off because a read
	// failed is logged for itself, naming its responsible person (logFallbackUnread); the rows left
	// off once the clock has run out are counted in one line for the list (logFallbackCut), since
	// each of them is on its responsible person's list wherever that person may see it, which is
	// where it belongs, and a line for each would bury the row a failed read leaves on nobody's
	// list. Those rows are read one after another, beside the reader's own. A per-key request's
	// shared key whose responsible person is someone else is read on the same clock, within the
	// request's own read (scopedPendingSummary): a key that clock left unread is left off, and a
	// request it leaves with no key is counted with those rows (errFallbackCut). A list whose caller
	// went away (an Inbox tab or a page closed) is read by nobody, so the rows it leaves off then
	// are neither counted nor logged: its clocks did not run out. Every question the list's rows
	// ask is asked once for the list, on the clock of the reader's own rows, and the list asks
	// Dispatch at most MaySeeAtOnce questions at a time (withAccessMemo), so a project many rows
	// name, an issue key a stored reason names among them, costs the list one read. The list reads
	// at most listRowsAtOnce rows at once, and a row whose read panics is left off and logged as
	// one Dispatch did not answer for (readRow).
	own, cancelOwn := m.clock().WithTimeout(ctx, listOwnRowsBound)
	defer cancelOwn()
	own = withAccessMemo(own)
	fallback, cancel := m.clock().WithTimeout(own, listFallbackBound)
	defer cancel()
	// Native rows carry their responsibility on each shared key, not cr.notify.
	for i := range out {
		if out[i].DecisionMode == "per-key" {
			reads[i].notify = ""
		}
	}
	insteadOf := func(i int) string {
		if notify := reads[i].notify; notify != "" && notify != record.CanonicalLogin(approver) {
			return notify
		}
		return ""
	}
	verdicts := make([]rowVerdict, len(out))
	// The rows another person is responsible for, taken before any read starts: the goroutine
	// that reads them touches no other row of out, whose per-key rows their own reads fill
	// (scopedPendingSummary) while it runs.
	type fallbackRow struct {
		i      int
		p      PendingSummary
		notify string
	}
	var fallbackRows []fallbackRow
	for i, p := range out {
		if notify := insteadOf(i); p.Kind == record.KindAgentSecret && notify != "" {
			fallbackRows = append(fallbackRows, fallbackRow{i, p, notify})
		}
	}
	var judging errgroup.Group
	judging.SetLimit(listRowsAtOnce)
	judging.Go(func() error {
		for _, row := range fallbackRows {
			m.readListRow("pending", row.p.RecordID, &verdicts[row.i], func() (bool, error) {
				return m.listedInStead(fallback, row.p, approver, row.notify, reads[row.i].sessionProjects, reads[row.i].reason)
			})
		}
		return nil
	})
	for i, p := range out {
		if p.Kind == record.KindAgentSecret && insteadOf(i) == "" {
			m.readOwnRow(&judging, &verdicts[i], "pending", p.RecordID, func() (bool, error) {
				if p.DecisionMode == "per-key" {
					return m.scopedPendingSummary(own, fallback, &out[i], approver, reads[i].sessionProjects, byState)
				}
				return m.maySeeRecord(own, approver, p.Identifiers, reads[i].sessionProjects, reads[i].reason)
			})
		}
	}
	_ = judging.Wait()
	visible := out[:0]
	cut := 0
	for i, p := range out {
		if reads[i].approverRow && !approves {
			continue
		}
		if p.Kind != record.KindAgentSecret {
			visible = append(visible, p)
			continue
		}
		notify := insteadOf(i)
		instead := notify != ""
		listed, err := verdicts[i].listed, verdicts[i].err
		switch {
		case err != nil && errors.Is(ctx.Err(), context.Canceled):
			// The caller went away: neither clock ran out nor Dispatch failed to answer, so the
			// row is left off a list nobody reads, and nothing is counted or logged. A list whose
			// route bound passed (wire.RelayedDeadline) is still read, and its unanswered rows are
			// logged below as the clock of its own rows would log them.
		case err != nil && instead && fallback.Err() != nil, errors.Is(err, errFallbackCut):
			cut++
		case err != nil && instead:
			m.logFallbackUnread(p.RecordID, notify, err)
		case errors.Is(err, ErrProjectAccessUnavailable), errors.Is(err, errReadPanicked), err != nil && own.Err() != nil:
			m.logRowUnanswered("pending "+p.RecordID, err, "list", "pending", "record", p.RecordID)
		case err != nil:
			return nil, err
		case listed:
			visible = append(visible, p)
		}
	}
	if cut > 0 {
		m.logFallbackCut(record.CanonicalLogin(approver), cut, fallback.Err())
	}
	return visible, nil
}

// listFallbackBound is how long after a pending list's rows are read its fallback reads, for the
// rows that name another person as responsible (listedInStead), may still start or run. It is a
// clock from that moment, not a budget of their own: those rows are read one after another, so
// however many there are they never take the list past it. Dispatch's Inbox waits 5 seconds for
// the whole list (cipher.Client's CallTimeout), and each read of Dispatch may take up to
// the project-access client's own 10, so without the clock a slow Dispatch and many other people's
// rows could empty every Inbox. A row the clock cuts short is left off and counted in the list's
// one line (logFallbackCut).
const listFallbackBound = 2 * time.Second

// listOwnRowsBound is how long after a list's rows are read the reads of the reader's own rows,
// made at once (listRowsAtOnce), may still run: the pending list's rows that name no other person as
// responsible, and every grant the grant list asks Dispatch about. Dispatch's Inbox waits 5 seconds
// for the whole list (cipher.Client's CallTimeout), and one read of Dispatch may take up
// to the project-access client's own 10, so without it one project Dispatch does not answer would
// keep every row of the list from its caller on every poll. Three seconds leaves the rest of the
// pending route's bound (wire.RelayedDeadline, 4 seconds) for the rows' own read of the database
// before it, and Dispatch's last second for the answer's way back, and holds the densest stored
// reason, 80 projects, six times over at 100 ms an answer (MaySeeAtOnce). A row
// whose reads have not answered when it runs out is left off and logged (logRowUnanswered); a row
// whose projects the list or the client had already answered is still listed.
const listOwnRowsBound = 3 * time.Second

// listRowsAtOnce is how many of a list's rows are read at once: each of the reader's own rows, and
// the pending list's rows that name another person as responsible (listedInStead), which are read
// one after another, as one. A list reads every row its statement selects, with no page limit
// (pendingForApproverQuery, pendingOrExpiredForApproverQuery, GrantsForApprover's own), and each
// row's read asks up to MaySeeAtOnce questions at once (maySee), so without this bound the
// goroutines of one read grew with every request a pod that names no person adds to everyone's
// list. With it a list's reads hold at most listRowsAtOnce rows' goroutines and, under each, the
// MaySeeAtOnce of its questions', beside the memo's MaySeeAtOnce: 64 × 17 + 16, about 1,100.
// Questions of Dispatch are bounded apart from it, at MaySeeAtOnce for the whole list
// (withAccessMemo), and a row waiting on another row's question holds none. A row waiting on a
// project Dispatch does not answer does hold its place here until the list's clock runs out
// (listOwnRowsBound). So when the first 64 of the reader's own rows a list reads all wait on such
// a project, every own row after them starts only once that clock has run out, and is listed only
// where it asks Dispatch nothing or the list or the client already holds every answer it needs. In
// the pending list the reads of the rows that name another person take one of the 64 places while
// they run, at most listFallbackBound (2 s): for that long 63 of the reader's own rows are read at
// once, and an own row behind 63 such rows starts when those reads end, with the rest of the 3 s
// clock left for its questions.
const listRowsAtOnce = 64

// rowVerdict is what a list read of one row: whether its reader may see it, or why that could not
// be told.
type rowVerdict struct {
	listed bool
	err    error
}

// readRow is read's answer for one row of a list, into verdict. A panic in read is the row's error
// (recoverRead), so the row fails closed, left off and logged as one Dispatch did not answer for,
// and the list goes on.
func (m *Machine) readRow(verdict *rowVerdict, read func() (bool, error)) {
	defer recoverRead(m.logger(), &verdict.err)
	verdict.listed, verdict.err = read()
}

// readListRow is readRow for list's row, into verdict, followed by the report that its read has
// ended (rowRead).
func (m *Machine) readListRow(list, row string, verdict *rowVerdict, read func() (bool, error)) {
	m.readRow(verdict, read)
	m.rowRead(list, row, verdict.listed, verdict.err)
}

// readOwnRow reads, on judging, list's row as one of its reader's own: read's answer, whether the
// reader may see the row (maySeeRecord, asked on the list's clock for those rows), into verdict
// (readListRow). The read takes one of judging's listRowsAtOnce places, and where none is free it
// says so (rowWaits) and waits for one.
func (m *Machine) readOwnRow(judging *errgroup.Group, verdict *rowVerdict, list, row string, read func() (bool, error)) {
	task := func() error {
		m.readListRow(list, row, verdict, read)
		return nil
	}
	if !judging.TryGo(task) {
		m.rowWaits(list, row)
		judging.Go(task)
	}
}

// rowWaits runs testRowWaits, where a test set it, for list's row whose read must wait for one of
// the list's listRowsAtOnce places.
func (m *Machine) rowWaits(list, row string) {
	if m.testRowWaits != nil {
		m.testRowWaits(list, row)
	}
}

// rowRead runs testRowRead, where a test set it, for list's row whose read has ended with listed
// and err.
func (m *Machine) rowRead(list, row string, listed bool, err error) {
	if m.testRowRead != nil {
		m.testRowRead(list, row, listed, err)
	}
}

// errReadPanicked is the error a panic in a read of the person rule becomes (recoverRead).
var errReadPanicked = errors.New("requests: a read of whose request this is panicked")

// readPanickedMessage is logged, at ERROR, each time a read of the person rule panics
// (recoverRead), followed by error=<errReadPanicked, with what panicText says of the panic> and
// stack=<the goroutine's stack>. The row the read was for fails closed, and the list it is on goes
// on.
const readPanickedMessage = "requests: a read of whose request this is panicked, and the row it was read for fails closed"

// recoverRead, deferred directly by a goroutine a read of the person rule runs in (a list's row
// (readRow), one of maySee's questions, or a question the list's memo asks (accessMemoEntry.settle)),
// turns a panic there into *err, errReadPanicked naming it, and logs it on log with its stack
// (readPanickedMessage). net/http recovers a panic only on a handler's own goroutine, so one in a
// goroutine a read started would end the broker; recovered, the row it was read for fails closed.
func recoverRead(log *slog.Logger, err *error) {
	p := recover()
	if p == nil {
		return
	}
	*err = fmt.Errorf("%w: %s", errReadPanicked, panicText(p))
	log.Error(readPanickedMessage, "error", *err, "stack", string(debug.Stack()))
}

// listedInStead answers whether reader's list holds the agent-secret row p, whose record names
// notify, another person, as responsible for the agent that made it. Such a row is that person's
// (responsiblePerson), so a person who has nothing to do with the agent is not asked. Where that
// person may not see it (it belongs to a private project they are not on, from when it was made
// or since), it is listed for every other reader who may see it (maySeeRecord), so a request no
// longer waits where nobody sees it. Both reads run on fallback, the clock of such rows
// (listFallbackBound), the reader's first, so a row the reader may not see costs no read of the
// other person's. A row touching no project asks Dispatch nothing. Its error is the first read's
// that failed, or the clock's when the clock ran out before the first read; either way the row
// is left off, failing closed. The caller tells the two apart by the clock: a read that failed
// once the clock had run out may be one the clock cut short, and is counted with the rows the
// clock left unread.
func (m *Machine) listedInStead(fallback context.Context, p PendingSummary, reader, notify string, sessionProjects []string, reason string) (bool, error) {
	if err := fallback.Err(); err != nil {
		return false, err
	}
	mine, err := m.maySeeRecord(fallback, reader, p.Identifiers, sessionProjects, reason)
	if err != nil || !mine {
		return false, err
	}
	theirs, err := m.maySeeRecord(fallback, notify, p.Identifiers, sessionProjects, reason)
	if err != nil {
		return false, err
	}
	return !theirs, nil
}

// requestedIdentifiers is what the record whose canonical body is canonical asks for, the signed
// reason it asks with, and the service a machine login's request names ("" for a person's machine
// and for a request for agent secrets, record.RequestObject.Service), read from the request object
// it embeds once that object verifies for this broker (verifiedRequest). The reason is what the
// person rule reads of the row (maySeeRecord), and the service whether a machine login is a
// person's own (approverRow), so each comes only from an object that verified. keyed is whether
// the record's request is a per-key decision (requests.decision_mode), whose record is a keyed
// body; a machine login has no request row and is never one.
func (m *Machine) requestedIdentifiers(canonical string, keyed bool, createdAt time.Time) (identifiers []string, reason, service string, _ error) {
	if keyed {
		body, err := record.ParseKeyedBody(canonical)
		if err != nil || body.Request == nil {
			return nil, "", "", ErrGrantChainInvalid
		}
		obj, err := record.VerifyStoredRequestObject(body.Request.Request, m.Audience, m.EdgeAudience, m.Skew, createdAt)
		if err != nil {
			return nil, "", "", err
		}
		if err := body.Request.ValidateObject(obj); err != nil {
			return nil, "", "", err
		}
		for _, k := range body.Request.Keys {
			identifiers = append(identifiers, k.Name)
		}
		return identifiers, obj.Reason, obj.Service(), nil
	}
	_, obj, err := m.verifiedRequest(canonical, createdAt)
	if err != nil {
		return nil, "", "", err
	}
	identifiers = make([]string, len(obj.Details))
	for i, d := range obj.Details {
		identifiers[i] = d.Identifier
	}
	return identifiers, obj.Reason, obj.Service(), nil
}

// verifiedRequest parses the record whose canonical body is canonical and verifies the request
// object it embeds for this broker: its audience, an address of this broker for its kind
// (record.VerifyStoredRequestObject: BROKER_PUBLIC_URL, or the edge's for a machine login alone),
// its signature and its time against createdAt, when the record was written.
// requestedIdentifiers and ReadRecord read through it.
func (m *Machine) verifiedRequest(canonical string, createdAt time.Time) (record.Body, record.RequestObject, error) {
	body, err := record.ParseBody(canonical)
	if err != nil {
		return record.Body{}, record.RequestObject{}, err
	}
	obj, err := record.VerifyStoredRequestObject(body.Request, m.Audience, m.EdgeAudience, m.Skew, createdAt)
	return body, obj, err
}

// leftOutRetention is how long past the last list that left a record out, and past the record's
// own expiry, leaveOut remembers that it logged it. The list reads a pending record until the
// sweeper ends it, which is after its expires_at, by up to BROKER_SWEEP_SECONDS (at most 60 s)
// on a working sweeper, and the lists come every 15 s from each open Dispatch tab
// (pendingForApproverQuery's doc comment). Ten minutes is far above both, so a record still being
// listed is warned about once; a record listed again after ten quiet minutes is warned about once
// more, which is news rather than noise.
const leftOutRetention = 10 * time.Minute

// leaveOut logs PendingLeftOutMessage for the record id the first time a list leaves it out, and
// remembers it until the later of its expiry and leftOutRetention after this list, so a record
// past its expiry that the sweeper has not ended yet is not warned about on every list. The
// approval page polls every 15 s in every open tab, so a line per list would bury the one thing
// it says.
func (m *Machine) leaveOut(id, kind string, expires time.Time, reason error) {
	if m.firstLeftOut(id, expires) {
		m.logger().Warn(PendingLeftOutMessage, "record_id", id, "kind", kind, "reason", reason)
	}
}

// leaveOutGrant logs GrantLeftOutMessage for grant grantID, whose request's record recordID does
// not verify for this broker, the first time a grant list leaves it out, and remembers it as
// leaveOut remembers a record: until the later of the grant's expiry (none for a grant that lasts
// until its session ends) and leftOutRetention after this list.
func (m *Machine) leaveOutGrant(grantID, recordID string, expires *time.Time, reason error) {
	var until time.Time
	if expires != nil {
		until = *expires
	}
	if m.firstLeftOut("grant "+grantID, until) {
		m.logger().Warn(GrantLeftOutMessage, "grant", grantID, "record_id", recordID, "reason", reason)
	}
}

// firstLeftOut reports whether no list has left out the row key names since this machine last
// forgot it, and remembers it until the later of expires and leftOutRetention after now. Each
// call first forgets the rows past that time, which bounds what is kept by the rows left out
// within one pending window or one grant's life and the retention after it.
func (m *Machine) firstLeftOut(key string, expires time.Time) bool {
	now := time.Now()
	keep := now.Add(leftOutRetention)
	if expires.After(keep) {
		keep = expires
	}
	m.leftOutMu.Lock()
	defer m.leftOutMu.Unlock()
	for logged, until := range m.leftOut {
		if now.After(until) {
			delete(m.leftOut, logged)
		}
	}
	_, logged := m.leftOut[key]
	if m.leftOut == nil {
		m.leftOut = map[string]time.Time{}
	}
	m.leftOut[key] = keep
	return !logged
}

// RecordDecision is a decided credential-request record's own terminal event, for the broker's
// approval page and POST /v1/machine-logins/lookup's "decided" field.
type RecordDecision struct {
	Event        string
	At           time.Time
	CredentialID string
	// Login is the person who decided the record, empty for an event no person made (expired,
	// cancelled), and empty for the model judge's own approval, which is no person's
	// (decider.eventLogin).
	Login string
	// Actor is the audit actor the event was written under: record.HumanActor for a person's
	// decision, record.JudgeActor for one the model judge made, and the broker's own actor for an
	// event it ended on its own. It is the one field that tells the judge's decision from a
	// person's, since a judged event carries no login at all, so every surface that says who
	// decided a record reads it beside Login (record.JudgeLogin).
	Actor string
	// Detail is what the decision records beside its event, empty when it records nothing. An
	// agent_secret approval carries one exactly when its decision recorded the request denied
	// rather than granted: because its requesting enrollment was no longer live, or because the
	// secret's requesters tag no longer listed the session, which the broker denies in the
	// approver's place (requests.PolicyDeniedActor).
	Detail string
}

// RecordDetail is a full credential-request record for the broker's approval page: its
// decoded request object plus its current state, folding in a later grant revocation the record's
// own decision events never overwrite (State becomes "revoked" while Decided keeps the original
// approval). Enrollment is nil for a machine login (Kind == "launcher_credential"), which carries
// no requesting enrollment at all.
type RecordDetail struct {
	RecordID        string
	Kind            string
	State           string
	Approver        string
	Enrollment      *record.Enrollment
	Identifiers     []string
	Service         string
	Reason          string
	LifetimeSeconds *int
	// ScopeDigest and LifetimeSeconds cover the scope and effective lifetime from the
	// same captured set as Profiles, including a default on a session-long record.
	ScopeDigest  string
	RulesVersion string
	ExpiresAt    time.Time
	RequestedAt  time.Time
	Decided      *RecordDecision
	Session      Session
	// SessionProjects are the Dispatch projects the credentials the request has had name: the
	// enrollment that asked, which the record names, and the one the request hangs off now, which
	// an adoption rewrites (credentialsProjects). SecretProjects is the project of each requested
	// secret the policy tags with one, as the person rule read it (ReadRecordFor, which alone fills
	// it; ReadRecord leaves it empty). Both are empty for a record touching no project. The
	// approval page shows them.
	SessionProjects []string
	SecretProjects  []SecretProject
	// JudgeDeciding is whether the model judge holds the record's request now: pending, with its
	// judge_until ahead. No person decides such a record until the judge has given it up.
	JudgeDeciding bool
	// Profiles is each requested profile, kind-bound name and Google service-account
	// scope, including an unproxied secret's scopes, from one captured set.
	Profiles     []RecordProfile
	DecisionMode string
	Keys         []wire.KeyDecisionResp
}

// RecordProfile is one requested name's scope from the captured policy set:
// its profile, bound kind's hosts, headers and allow, and unproxied OAuth scopes.
// Digest remains the existing grant fingerprint, not the record's ScopeDigest.
type RecordProfile struct {
	Name    string
	Profile *policy.Profile
	Kind    string
	// Hosts is where the name's credential may go behind its kind (kindScope): nil for a name
	// behind no kind, empty for a profile whose own allow holds no row and so allows no request,
	// and one host or more for every other name behind a kind.
	Hosts   []string
	Headers []string
	Scopes  []string
	// Allow is the allow rows of the name's kind: nil for a kind with no allow, which allows any
	// request on its hosts, and empty for one that allows none.
	Allow  []proxyrules.Allow
	Digest string
	Target string
}

// ReadRecord reads a credential-request record's full detail by id, for the broker's approval page
// and, reused verbatim, POST /v1/machine-logins/lookup.
// pgx.ErrNoRows means no such record.
//
// A record nobody has decided reads "pending" until its deadline and "expired" from then on, with
// Decided nil in both, by recordStateSQL: so a record past its deadline that the sweep has not
// ended yet reads as what every decision of it already answers, rather than as one a person may
// still approve, on the approval page and in the machine-login lookup alike. Once the sweep ends
// it, its expired event (a secret request's expired row) says the same. A cancelled record keeps
// reading "cancelled", whenever the cancel came. ExpiresAt is the deadline recordStateSQL reads
// (recordDeadlineSQL): a secret request's pending_expires_at, and a machine login's expires_at.
func (m *Machine) ReadRecord(ctx context.Context, recordID string) (RecordDetail, error) {
	return m.readRecord(ctx, recordID, nil)
}

// readRecord is ReadRecord, and, where shown is not nil, ReadRecordFor: its one statement reads,
// beside the record, everything the person rule reads of it, the very column list readRowFacts
// reads under recordKey for HideUnseen (rowFactsColumns), and hands those facts to shown before
// anything else of the record is read or verified. An error shown answers is readRecord's; the
// projects it answers are the record's SecretProjects, in the order its request names its secrets.
func (m *Machine) readRecord(ctx context.Context, recordID string, shown func(rowFacts) ([]SecretProject, error)) (RecordDetail, error) {
	return m.readRecordWith(ctx, recordID, "", false, shown)
}

func (m *Machine) readRecordWith(ctx context.Context, recordID, viewer string, scoped bool, shown func(rowFacts) ([]SecretProject, error)) (RecordDetail, error) {
	var canonical, requestSession, enrollmentSession, state string
	var createdAt, expiresAt time.Time
	var judgeDeciding bool
	var read rowFactsRead
	if err := m.Store.Pool.QueryRow(ctx, `select cr.body, cr.created_at, `+recordDeadlineSQL+`,
			coalesce(req.session_id, ''), coalesce(enr.session_id, ''), coalesce(`+recordStateSQL+`, 'pending'),
			coalesce(req.state = 'pending' and req.judge_until > now(), false), `+rowFactsColumns(recordKey)+`
		from `+recordKey.from+rowFactsJoins(recordKey)+`
		where `+recordKey.where, recordID).
		Scan(append([]any{&canonical, &createdAt, &expiresAt, &requestSession, &enrollmentSession, &state, &judgeDeciding}, read.dest()...)...); err != nil {
		return RecordDetail{}, err
	}
	facts := read.done(m)
	kind, approver, sessionProjects := facts.kind, deref(facts.approver), facts.sessionProjects
	var secrets []SecretProject
	if facts.mode == "per-key" && scoped && facts.kind == record.KindAgentSecret {
		var err error
		if facts, secrets, err = m.personKeyFacts(ctx, viewer, facts, false, false, true); err != nil {
			return RecordDetail{}, err
		}
	} else if shown != nil {
		var err error
		if secrets, err = shown(facts); err != nil {
			return RecordDetail{}, err
		}
	}
	// A record the judge holds reads pending, with JudgeDeciding saying who decides it: the page
	// and the lookup show an undecided record as pending or expired, and the hold beside it.
	if state == "held" {
		state = "pending"
	}
	if facts.mode == "per-key" {
		return m.readKeyRecord(ctx, RecordDetail{
			RecordID: recordID, Kind: kind, State: state, Approver: approver,
			RequestedAt: createdAt, ExpiresAt: expiresAt,
			Session: Session{Request: requestSession, Enrollment: enrollmentSession}, SessionProjects: sessionProjects,
		}, facts, secrets)
	}
	body, obj, err := m.verifiedRequest(canonical, createdAt)
	if err != nil {
		return RecordDetail{}, err
	}
	agentSecret := kind == record.KindAgentSecret
	var enr *record.Enrollment
	var profiles []RecordProfile
	var set *policy.Set
	if agentSecret {
		set = m.Policy.Get()
		e := body.Enrollment
		enr = &e
		profiles = recordProfiles(set, obj.Details)
	}
	identifiers := make([]string, len(obj.Details))
	service := ""
	for i, d := range obj.Details {
		identifiers[i] = d.Identifier
		if d.Service != "" {
			service = d.Service
		}
	}
	detail := RecordDetail{
		RecordID: recordID, Kind: kind, State: state, Approver: approver, Enrollment: enr,
		Identifiers: identifiers, Service: service, Reason: obj.Reason, LifetimeSeconds: body.LifetimeSeconds,
		RulesVersion: body.RulesVersion, ExpiresAt: expiresAt, RequestedAt: createdAt,
		Session: Session{Request: requestSession, Enrollment: enrollmentSession}, SessionProjects: sessionProjects,
		JudgeDeciding: judgeDeciding, Profiles: profiles,
	}
	if agentSecret {
		detail.LifetimeSeconds = defaultLifetime(set, identifiers, body.LifetimeSeconds)
		detail.ScopeDigest = ScopeDigest(set, recordID, identifiers, body.LifetimeSeconds)
	}
	for _, name := range identifiers {
		if i := slices.IndexFunc(secrets, func(p SecretProject) bool { return p.Name == name }); i >= 0 {
			detail.SecretProjects = append(detail.SecretProjects, secrets[i])
		}
	}
	return m.readRecordDecision(ctx, detail, agentSecret)
}

func (m *Machine) readRecordDecision(ctx context.Context, detail RecordDetail, agentSecret bool) (RecordDetail, error) {
	recordID := detail.RecordID
	var err error
	// Whether the record is still undecided follows PendingForApprover's rule: an agent_secret
	// record by its request's state, a machine login by its terminal event. A decided record's
	// terminal event names the decision; a request an ended enrollment cancelled before
	// endEnrollment wrote that event has none, and its request row stands in for it. The actor is
	// the event's own and has no stand-in there: a record with no event was decided by nobody, so
	// there is nobody to name, and the empty actor says so. An undecided record keeps the state
	// read above: pending, or expired past its deadline. A record cancelled after its deadline
	// reads expired there as well, and the read below finds it and names it cancelled.
	var event, credID, login, actor, eventDetail string
	var decidedAt time.Time
	if agentSecret {
		err = m.Store.Pool.QueryRow(ctx, `select coalesce(ev.event, r.state), coalesce(ev.at, r.decided_at), coalesce(ev.credential_id, ''),
				coalesce(ev.login, ''), coalesce(ev.actor, ''), coalesce(ev.detail, r.decision_detail, '')
			from requests r left join credential_request_events ev on ev.record_id=r.record_id and ev.event = any($2)
			where r.record_id=$1 and r.state <> 'pending'`, recordID, record.TerminalEventNames()).Scan(&event, &decidedAt, &credID, &login, &actor, &eventDetail)
	} else {
		err = m.Store.Pool.QueryRow(ctx, `select event, at, coalesce(credential_id,''), coalesce(login, ''), coalesce(actor, ''), coalesce(detail, '') from credential_request_events
			where record_id=$1 and event = any($2)`, recordID, record.TerminalEventNames()).Scan(&event, &decidedAt, &credID, &login, &actor, &eventDetail)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return detail, nil
	case err != nil:
		return RecordDetail{}, err
	}
	detail.State = event
	detail.Decided = &RecordDecision{Event: event, At: decidedAt, CredentialID: credID, Login: login, Actor: actor, Detail: eventDetail}
	var revoked int
	if agentSecret && detail.DecisionMode == "per-key" {
		var ended bool
		if err := m.Store.Pool.QueryRow(ctx, `select exists(select 1 from grants g join requests r on r.id=g.request_id where r.record_id=$1 and g.revoked_at is not null)`, recordID).Scan(&ended); err != nil {
			return RecordDetail{}, err
		}
		if ended {
			detail.State = "revoked"
		}
	}
	err = m.Store.Pool.QueryRow(ctx, `select 1 from credential_request_events where record_id=$1 and event='revoked' limit 1`, recordID).Scan(&revoked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return RecordDetail{}, err
	default:
		detail.State = "revoked"
	}
	return detail, nil
}

// recordProfiles captures each requested profile, kind-bound name and Google
// service-account scope from the same set as the record's lifetime and digest.
func recordProfiles(set *policy.Set, details []record.AuthorizationDetail) []RecordProfile {
	var profiles []RecordProfile
	rules := set.ProxyRules()
	for _, d := range details {
		if served := set.Secrets[d.Identifier]; served.Profile != nil || served.Proxy != "" || served.Type() == policy.TypeGoogleServiceAccount {
			hosts, allow := kindScope(rules, d.Identifier)
			var headers []string
			if kind := rules.KindOf(rules.Lookup(d.Identifier)); kind != nil {
				headers = kind.HeaderNames()
			}
			scopes := served.ScopeURLs()
			if served.Type() == policy.TypeGoogleServiceAccount && len(scopes) == 0 {
				scopes = []string{secrets.GoogleCloudPlatformScope}
			}
			profiles = append(profiles, RecordProfile{Name: d.Identifier, Profile: served.Profile, Kind: served.Proxy,
				Hosts: hosts, Headers: headers, Allow: allow, Scopes: scopes,
				Digest: served.ProfileDigest, Target: d.Target().String()})
		}
	}
	return profiles
}

// kindScope is where rules let the credential of name go behind its kind, and the kind's allow
// rows: the hosts the name's own allow (a profile's) narrows its kind to, where it narrows them
// (proxyrules.AllowHosts), which for an allow of no row is no host at all; else the kind's hosts.
// A kind binds at least one host (proxyrules.Validate), so no host answers that case alone. It
// answers nil and nil for a name rules bind to no kind.
func kindScope(rules proxyrules.Rules, name string) (hosts []string, allow []proxyrules.Allow) {
	binding := rules.Lookup(name)
	kind := rules.KindOf(binding)
	if kind == nil {
		return nil, nil
	}
	if narrowed, ok := proxyrules.AllowHosts(binding.Allow); ok {
		return narrowed, kind.Allow
	}
	return kind.Hosts, kind.Allow
}

// ApproverGrant is one live grant a person may revoke, for GET /v1/grants?approver=<login>.
// Granted is policy.Automatic for a grant the policy gave the session without asking, which has no
// RecordID and an empty Approver, and policy.Approval for one a person approved, whose RecordID is
// the record the approval rests on and whose Approver is that person's login, which for an
// operator's own list can be another login. ExpiresAt is nil for a grant that lasts until its
// session ends.
//
// Approver and DecidedBy are two different facts and a judged grant tells them apart. Approver is
// the grant's own column: whose grant it is, which is what this list filters by and what
// mayRevoke reads, and for a grant the model judge approved it is the record's own approver — the
// owner, or record.AnyoneApprover for a shared secret — since the judge decides in their stead
// (D1, decider.grantApprover). DecidedBy is who decided the request the grant rests on
// (requests.decided_by): that same person for a person's own approval, and record.JudgeActor for
// the judge's, so a surface that says who decided this grant names the judge rather than a person
// who never saw the request. It is empty for an automatic grant, which nobody decided.
type ApproverGrant struct {
	GrantID      string
	Granted      string
	RecordID     *string
	Enrollment   record.Enrollment
	Names        []string
	Approver     string
	DecidedBy    string
	ExpiresAt    *time.Time
	CreatedAt    time.Time
	DecisionMode string
	Keys         []wire.KeyDecisionResp
	RevokeNames  []string
	RevokeWhole  bool
}

// grantsForApproverQuery is GrantsForApprover's statement. Who sees a grant is decided by its
// approver, its enrollment's operator and the session's credential, which no index of grants
// keys, so it reads the broker's live grants rather than all of grants. Its expiry test is the
// plain-column form, which grants_live_expiry (migration 0057) serves as two ranges; an
// enrollment-keyed read writes grantUnexpiredIndexed instead, so it can never match that
// broker-wide index.
const grantsForApproverQuery = `select g.id, r.record_id, e.kind, e.runtime_id, coalesce(e.operator,''), e.slot, coalesce(g.approver,''), coalesce(r.decided_by,''), g.expires_at, g.created_at,
		coalesce((select array_agg(rs.name order by rs.name) from request_secrets rs where rs.request_id=r.id and rs.decision<>'deny'), '{}'),
		coalesce(e.projects, '{}'), e.subject, e.issuer, r.reason, ` + credentialColumns + `, r.decision_mode
		from grants g
		join requests r on r.id=g.request_id
		join enrollments e on e.id=g.enrollment_id
		join launcher_credentials c on c.id=e.launcher_credential_id
		left join credential_requests cr on cr.id=r.record_id
		left join enrollments enr on enr.id=cr.enrollment_id
		where g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		and (g.approver=$1 or e.operator=$1 or g.approver=$2 or g.approver = any($5::text[])
			or (r.decision_mode='per-key' and exists (select 1 from request_secrets k
				where k.request_id=r.id and k.key_result='granted' and k.key_revoked_at is null and (k.key_approver=$1 or k.key_approver=$2 or k.key_approver=any($5::text[]))))
			or (g.approver is null and c.service is not null and (e.operator is null
				or (e.kind='pod' and not exists (select 1 from unnest($3::text[], $4::text[]) as mapped(account, person)
					where mapped.account=e.subject
					and mapped.person=translate(e.operator, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'))))))
		order by g.created_at desc`

// GrantsForApprover lists every live grant approver may revoke, newest first: each grant of a
// session approver operates, approved or automatic, each grant approver approved on anyone's
// session, and each grant a group approver approved whose group's last good read lists approver,
// however old that read is (grantApprover records the group, and mayRevoke admits the same
// members, so a member sees every grant they may end, a judged one of a stale group included).
//
// It also lists every live grant that is on no other person's page at all: one a service's machine
// login holds, with no approver because the policy gave it without asking and no operator because
// the pod it enrolled acts for no person. That is a pod whose login carried no person
// (enrollments.operator), and a person's pod that BROKER_POD_OPERATORS no longer maps to the
// person its login carried (operatorOf). Without this a pod could take a shared agent-tier secret
// and nobody would see it. Every signed-in person the person rule shows such a grant to sees it.
// Who may end it is a separate rule, the machine login's: a service's login every signed-in person
// lists and revokes, which no person approved (enroll.Service.LiveCredentials, record.MayDecide),
// while a person's pod login is the person's BROKER_POD_OPERATORS maps the account to now, and
// theirs alone to revoke, whatever the grant names. The sentinel record.AnyoneApprover and an
// empty login are no signed-in person and list nothing. No row that already belongs to somebody
// moves: a grant with a person's approver, or on a person's own session (a mapped person's pod
// included), is listed for that person and no one else.
//
// It lists, to every signed-in person in the same way, every live grant whose approver is the
// sentinel record.AnyoneApprover: the model judge approved it in anyone's stead, so the grant
// records anyone as its approver and names no person at all, and such a grant of a shared secret
// can sit on a service's pod, whose enrollment has no operator either. Without this nobody would
// see what the judge had approved. That is the reasoning the paragraph above already gives —
// every signed-in person sees these — over the grants anyone may approve in the first place, so
// the people who see one are the people who could have approved it themselves.
//
// A person Dispatch calls a restricted member is no approver of a secret (restricted_approver.go)
// and sees nothing beyond their own projects, so their list holds the grants of the sessions that
// act for them now (operatorOf), which they end as the operator, and no other: no grant it would
// hold them as an approver of, whichever of its own login, record.AnyoneApprover or a group would,
// no grant a service's pod took without asking, though the person rule shows those to anyone, and
// no grant of a person's pod BROKER_POD_OPERATORS no longer maps to them. While Dispatch cannot say
// what kind of member they are, it holds none of those grants either, failing closed for that read
// alone (listApprovesSecrets).
//
// A pod whose account BROKER_POD_OPERATORS maps to a person is that person's own session here:
// its enrollment's operator is the person its login was made for, so its grants are listed to
// that person alone. The list selects a pod's grants by the enrollment row's operator, so the
// person still finds them after the setting drops the entry or maps it to another person, but from
// then on the pod acts for no person (unmappedPersonPod), so the grant no longer names them as its
// operator (operatorOf): they see each such grant they may see, and end it only as its approver or,
// where its approver is anyone, as any signed-in person may, and a grant of a private project they
// are not on is hidden from them as from anyone outside it.
//
// The enrollment each grant is listed under is joined on the grants row's own enrollment_id, so a
// grant that followed its session to another box is listed once, naming the box the session runs
// on now. A grant is listed to its approver and to the person that enrollment acts for whatever
// project it touches (namedOnGrant, operatorOf), as RevokeByApprover lets them end it whatever
// Dispatch answers: a grant
// of a secret no project tags goes on releasing after its person leaves a project its session
// names, and its own people must still see it to end it. Whether any other reader may see it reads
// the projects of both credentials its request has had, that one and the enrollment that asked
// (credentialsProjects), as every reader of whose request this is does.
//
// A per-key grant whose request's record does not verify for this broker — signed for another
// BROKER_PUBLIC_URL, after the public URL changed or when a second broker shares this database —
// is left out of the list, logged once (GrantLeftOutMessage), and the list goes on, as
// PendingForApprover leaves out such a record; returning its error would answer 500 to the
// key's owner and the session's operator, who could then list and revoke none of their grants.
// A failed read of a grant's rows in the database still fails the list.
func (m *Machine) GrantsForApprover(ctx context.Context, approver string) ([]ApproverGrant, error) {
	login := record.CanonicalLogin(approver)
	if login == "" || login == record.AnyoneApprover {
		return nil, nil
	}
	// The everyone arm takes a grant with no approver of a session a service's machine login
	// enrolled that acts for no person: one with no operator, or a person's pod BROKER_POD_OPERATORS
	// no longer maps to the operator its login carried (unmappedPersonPod). The mapping is the
	// broker's setting, not a table, so it goes in as two parameters, each mapped account and the
	// person it maps to, folded as record.CanonicalLogin folds them; the enrollment's operator is
	// stored folded (a launcher credential's operator is written through CanonicalLogin, and an
	// enrollment takes its credential's), and translate folds it again as fold.ASCII does, so the
	// query and operatorOf agree on which pods are mapped, and the loop below drops no row it
	// returns.
	var mappedAccounts, mappedPersons []string
	for account, person := range m.PodOperators {
		if person = record.CanonicalLogin(person); person != "" {
			mappedAccounts = append(mappedAccounts, account)
			mappedPersons = append(mappedPersons, person)
		}
	}
	rows, err := m.Store.Pool.Query(ctx, grantsForApproverQuery, login, record.AnyoneApprover, mappedAccounts, mappedPersons, m.groupApprovers(login, false))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApproverGrant
	type seen struct {
		sessionProjects []string
		reason          string
		operator        *string
		// notOwn is a grant of a session that does not act for login now (operatorOf, not the
		// enrollment's record): one login is listed only as its approver, one of a service's pod,
		// and one of a person's pod BROKER_POD_OPERATORS no longer maps to login.
		notOwn bool
	}
	var reads []seen
	for rows.Next() {
		var g ApproverGrant
		var s seen
		var current, asked enrollmentRow
		if err := rows.Scan(slices.Concat([]any{&g.GrantID, &g.RecordID, &g.Enrollment.Kind, &g.Enrollment.RuntimeID, &g.Enrollment.Operator, &g.Enrollment.Slot, &g.Approver, &g.DecidedBy, &g.ExpiresAt, &g.CreatedAt, &g.Names,
			&current.Projects, &current.Subject, &current.Issuer, &s.reason}, asked.credentialDest(), []any{&g.DecisionMode})...); err != nil {
			return nil, err
		}
		if g.DecisionMode != "per-key" {
			g.DecisionMode = ""
		}
		current.Kind = g.Enrollment.Kind
		if g.Enrollment.Operator != "" {
			current.Operator = &g.Enrollment.Operator
		}
		s.sessionProjects = m.credentialsProjects(asked, current)
		s.operator = m.operatorOf(current)
		s.notOwn = record.CanonicalLogin(deref(s.operator)) != login
		// The row names the operator the revoke decides by (operatorOf), not the enrollment's
		// record: a person's pod BROKER_POD_OPERATORS no longer maps names none, so the page
		// offers Revoke only where the broker would take it, and an automatic grant of such a pod
		// reads as one that ends with its machine login. The selection above still reads the
		// record, so the pod's former person keeps finding the pod's grants.
		g.Enrollment.Operator = deref(s.operator)
		g.Granted = policy.Approval
		if g.RecordID == nil {
			g.Granted = policy.Automatic
		}
		out = append(out, g)
		reads = append(reads, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// A person Dispatch calls a restricted member lists no grant of a session that does not act for
	// them, and nor does a person Dispatch could not answer for (listApprovesSecrets), asked once
	// the rows are closed and only when the list holds such a grant.
	approves := true
	if slices.ContainsFunc(reads, func(s seen) bool { return s.notOwn }) {
		approves = m.listApprovesSecrets(ctx, login, "grants")
	}
	// A private project's grant is left off the list of everyone outside the project but its
	// approver and its operator (operatorOf: none for a person's pod BROKER_POD_OPERATORS no longer
	// maps), read once the rows are closed so no call to Dispatch holds the pooled connection
	// (maySeeRecord). The grants are read at once, listRowsAtOnce at a time, within the list's
	// clock (listOwnRowsBound), as PendingForApprover's own rows are: a grant Dispatch cannot
	// answer for, or has not answered for when the clock runs out, is left off alone and logged,
	// and one left off because the caller went away is not logged. Each question is asked once
	// for the list, on that clock, and the list asks Dispatch at most MaySeeAtOnce questions at a
	// time (withAccessMemo), as PendingForApprover's are. A grant whose read panics is left off
	// and logged as one Dispatch did not answer for (readRow).
	own, cancelOwn := m.clock().WithTimeout(ctx, listOwnRowsBound)
	defer cancelOwn()
	own = withAccessMemo(own)
	verdicts := make([]rowVerdict, len(out))
	var judging errgroup.Group
	judging.SetLimit(listRowsAtOnce)
	for i, g := range out {
		if g.DecisionMode == "per-key" {
			if reads[i].notOwn && !approves {
				continue
			}
			m.readOwnRow(&judging, &verdicts[i], "grants", g.GrantID, func() (bool, error) {
				return m.scopedGrantSummary(own, &out[i], login, reads[i].notOwn)
			})
			continue
		}
		if reads[i].notOwn && !approves {
			continue
		}
		if named, _ := namedOnGrant(login, &g.Approver, reads[i].operator); named {
			verdicts[i].listed = true
			continue
		}
		m.readOwnRow(&judging, &verdicts[i], "grants", g.GrantID, func() (bool, error) {
			return m.maySeeRecord(own, login, g.Names, reads[i].sessionProjects, reads[i].reason)
		})
	}
	_ = judging.Wait()
	visible := out[:0]
	for i, g := range out {
		ok, err := verdicts[i].listed, verdicts[i].err
		switch {
		case err != nil && errors.Is(ctx.Err(), context.Canceled):
			// The caller went away: nothing is logged, and the grant is left off a list nobody reads.
		case errors.Is(err, ErrProjectAccessUnavailable), errors.Is(err, errReadPanicked), err != nil && own.Err() != nil:
			attrs := []any{"list", "grants", "grant", g.GrantID}
			if g.RecordID != nil {
				attrs = append(attrs, "record", *g.RecordID)
			}
			m.logRowUnanswered("grant "+g.GrantID, err, attrs...)
		case err != nil:
			return nil, err
		case ok:
			visible = append(visible, g)
		}
	}
	return visible, nil
}

// groupApprovers is the groups the group reader lists login in, each in the group form a record's
// and a grant's approver holds it in (record.GroupPrefix), and an empty list with no reader: with
// freshOnly, for PendingForApprover, the groups that admit login now (GroupsOf), since a member
// decides only while the group reads fresh; without it, for GrantsForApprover, every group whose
// last good read lists login however old (GroupsListing), since such a member may revoke the
// group's grant (mayRevoke), and a grant the model judge approved for a stale group's secret still
// releases.
func (m *Machine) groupApprovers(login string, freshOnly bool) []string {
	if m.Groups == nil {
		return []string{}
	}
	var groups []string
	if freshOnly {
		groups = m.Groups.GroupsOf(login)
	} else {
		groups = m.Groups.GroupsListing(login)
	}
	approvers := make([]string, 0, len(groups))
	for _, group := range groups {
		approvers = append(approvers, record.GroupPrefix+group)
	}
	return approvers
}
