// packages/envoy/internal/cipher/requests/machine_read.go
// machine_read.go holds requests.Machine's read-model methods: queries the API's GET handlers
// and the value-release path use, as opposed to machine_state.go's write/decision/transition
// methods.
package requests

import (
	"cmp"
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

// MintFailedMessage is logged, at ERROR, when a type secret's minter fails a release or a Google
// session grant's creation check,
// followed by name=<the secret's name>, type=<its type>, class=<secrets.MintErrorClass of the
// error>, attempts=<secrets.MintAttempts of the error: the attempts the upstream call the mint
// failed at made, 1 to 3, and 0 for any other failure> and error=<the minter's
// message>, which never holds the stored value or a token. The session's answer is 502
// MINT_FAILED; this line is the operator's. A mint whose caller went away before it failed, at a
// release or at that check (context.Canceled), writes no line: that is the caller's leaving and no
// failure of the upstream or of the broker, a retried call it cut short is counted cancelled in
// broker_mint_attempts_total (a google-session mint makes none), and the route answers 503
// REQUEST_ENDED. A minter's refusal of the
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
// release's refusal is one, which the session is answered 422 PROFILE_MINT_REFUSED and a call
// through the airlock's proxy 403 PROFILE_MINT_REFUSED: it carries grant=, enrollment=, name=<the
// profile's name> and error=. Create's check before an approval is the other (profile_check.go):
// every refusal it makes before anybody is asked to approve the request, which carries
// enrollment=, name= and error= and no grant= key at all, since no grant exists and the refusal is
// why none will. Neither case holds a value or a token in any key. A refused scope the profiles
// file or the caller fixes, not a mint failure the operator acts on in the App.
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
// token and no request object. A database failure inside the chain check (verifyChain: reading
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

// Release is one release of a grant: the values the session may hold, when the grant expires,
// when the grant holds a name behind the airlock, how to reach the proxy that holds the rest,
// for each github-app profile whose permissions the cut to what an installation holds left
// something out of, each entry it left out, by profile name and account (secrets.Minted.LeftOut),
// and the target the grant's request signed, as record.Target.Locations builds it back from what
// request_secrets recorded.
type Release struct {
	Values  map[string]string
	Expires *time.Time
	// ValueExpires is the end each minted value's minter gives it (secrets.Minted.Expires), for each
	// whose minter knows. The grant's end (Expires) revokes no value already released.
	ValueExpires  map[string]time.Time
	Airlock       *AirlockRelease                // nil when no granted name is behind the airlock
	GitHubLeftOut map[string]map[string][]string // nil when no cut left anything out
	// Locations is the grant's target as its request signed it, nil for a grant with no target.
	// A request that signs a target names one secret alone (record.validateDetails), so one
	// granted name holds it.
	Locations []string
	// GoogleAccountHolds gives Google's token expiry for each account held by this release.
	GoogleAccountHolds map[string]time.Time `json:"-"`
}

// grantRelease is a live grant as checkRelease found it: the enrollment that holds it, the
// request it came of and the reason that request gave, when it expires, the names it was
// granted, and the policy snapshot its re-checks were made against, which the reads that follow
// mint from.
type grantRelease struct {
	enrollmentID, requestID, reason string
	expires                         *time.Time
	granted                         []requestedSecret
	set                             *policy.Set
	// facts are what Dispatch answered for this release, and enr is the enrollment they were read
	// for.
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
// grant is a person's pod's (personPodGrant: the policy's version does not cover whom the pod
// acts for, which BROKER_POD_OPERATORS or its role namespace's roster group decides) — that the
// current policy still allows the session, with the names its operator withheld from it, every
// granted name under the login that decided it, or, for a grant the model judge decided, under the
// judge the name's tags still give it (stillAllowed), and that no granted name's max-grant is now
// shorter than the lifetime the grant's request signed (overMaxGrant). On every release, whatever
// the version says, no granted name's profile may differ from the one its request recorded as
// decided under, and no granted name's secret may have had its one-live-token tag changed since
// that decision (checkOneLiveTokenTag), either of which ends the grant for good.
//
// For a person's pod, the session is the pod as requester reads it now (unmappedPersonPod). When
// it no longer acts for its person (BROKER_POD_OPERATORS no longer maps its account to them, or
// its role namespace's roster group no longer admits them), an automatic grant the pod got as
// that person is refused (ErrGrantNotLive) but not ended, so it releases again once the pod acts
// for them again. A grant a person approved still releases to a pod the setting no longer maps;
// a person's pod of a role namespace is released nothing meanwhile, since its signed calls are
// refused (enroll.Service.Lookup). A grant whose requesters tag no longer names the person ends
// for good (errRequesterNotListed); one whose requesters tag names a group the broker has not
// read in the last two hours is paused, not ended (RequesterGroupUnread, which the API and the
// proxy answer 503 ROSTER_UNAVAILABLE), and releases again once a fresh read lists the person.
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
// what the row answers rather than what the caller claims.
//
// at is the release GrantChainInvalidMessage names when the chain fails: "values" from Values and
// "airlock" from AirlockValues. The line's enrollment is the grant's own, read here, which is the
// owner the caller proved wherever it proved one.
//
// The checks run in two steps (preflight). The reads on the pool and of Dispatch, outside any
// transaction, come first: the grant's rows, the chain (verifyChain), what
// Dispatch says of the session's person and the grant's projects, and the session's own rows
// (releaseFacts). They decide nothing. checkRelease then decides on them inside the release's
// fenced transaction, after its head compare (fence): the grant's eligibility read again there,
// the chain's verdict, the restricted member's end and every policy re-check under set, the one
// set the release captured, with every grant end committed under that fence. A process behind the
// committed head so decides nothing and ends nothing under its old set, and the chain's verdict
// is the captured set's: the chain reads set's judge tags (verifyChain), the set unservedJudgeKey
// reads too, so a value refusal that publishes a set of the same revision between the capture and
// the chain check pauses a judged grant rather than ending it.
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
	if !live {
		return grantRelease{}, ErrGrantNotLive
	}
	if enrollmentID != read.enrollmentID {
		return grantRelease{}, errGrantMoved
	}
	if read.chain.err != nil {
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
		if err := m.factsHeld(set, read.facts); err != nil {
			return grantRelease{}, err
		}
	}
	// A name paused by a requesters group with no fresh read (RequesterGroupUnread) is the answer
	// only once every name has passed every check below that can end the grant: a fresh read that
	// no longer lists the person for another name is a real end, and the pause must not hide it.
	var paused error
	for _, g := range read.granted {
		if read.recheck {
			if err := stillAllowed(set, sourceRuleOf(set), g.name, g.source, g.decision, read.decidedBy, read.lifetime, read.requester); err != nil {
				// A grant whose frozen source does not count as the one the name is served from
				// now (sourceRule.counts: its type was changed or removed) ends for good: setting
				// the type back serves the same source again, and the grant must not come back
				// with it. So does one whose requesters tag no longer lists this session: listing
				// the person again must not revive a grant made while they were off the list. So
				// does a judged grant of a secret the policy now tags as an administrator's: a
				// person approves every release of one, so taking the tag off again must not
				// revive a grant no person ever approved — the session asks again, as a new
				// request.
				if errors.Is(err, errSourceMoved) || errors.Is(err, errRequesterNotListed) || errors.Is(err, errJudgedAdminSecret) || errors.Is(err, errProjectNotNamed) {
					return grantRelease{}, m.endGrant(ctx, tx, grantID, err)
				}
				if !errors.As(err, new(RequesterGroupUnread)) {
					return grantRelease{}, err
				}
				if paused == nil {
					paused = err
				}
			}
			// A max-grant added or lowered since the request was decided ends this grant for
			// good, as a raise later must not bring it back: the version covers the tag, so
			// this runs whenever it moved.
			if limit, over := overMaxGrant(set, g.name, read.lifetime); over {
				return grantRelease{}, m.endGrant(ctx, tx, grantID, fmt.Errorf("%w: %w: %s now allows grants of at most %s", ErrGrantNotLive, ErrGrantRequiresLifetime, g.name, limit))
			}
		}
		// A name whose profile is not the one its request recorded ends this grant for good:
		// what was granted was decided under the old entry, so putting the entry back does not
		// bring the grant back. The comparison is per name, so only the grants an entry's change
		// affects end. It runs on every release, outside the re-check the version gates: an
		// approval records the entry it was given under and leaves the request's version as it
		// was (decidedUnder), so a file that rolls back to the entry the request was made under
		// brings the version back to the request's while the grant was decided under another
		// entry. During a roll the two pods may read different files for a moment, but only the
		// pod at the committed head decides (fence), so a grant decided under the head's entry is
		// never ended by a pod behind it.
		if held := set.Secrets[g.name].ProfileDigest; held != g.profileDigest {
			return grantRelease{}, m.endGrant(ctx, tx, grantID, profileChanged(set, g.name, read.decidedBy))
		}
		// Nor does a name whose kind has lost a host or a header the grant was decided under:
		// the grant would reach less than it did, or travel where the request did not, and no
		// fingerprint of the file says so, since a kind that only gains one must end nothing.
		// It too runs on every release, for the same reason as the comparison above.
		if lost := kindLost(set.ProxyRules(), g.name, g.kind); lost != nil {
			return grantRelease{}, m.endGrant(ctx, tx, grantID, kindNarrowed(g.name, lost))
		}
		// Nor does a name whose secret's one-live-token tag changed after the grant was
		// decided: a change that a later one restores leaves the policy, and so both
		// comparisons above, as the request recorded them.
		switch err := checkOneLiveTokenTag(ctx, tx, g.name, set.Secrets[g.name], read.decidedRevision); {
		case errors.Is(err, ErrGrantNotLive):
			return grantRelease{}, m.endGrant(ctx, tx, grantID, err)
		case err != nil:
			return grantRelease{}, err
		}
	}
	if paused != nil {
		return grantRelease{}, paused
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
	// lifetime, and decidedRevision the policy revision it was decided under (0 where the row has
	// none), none of which a write after the grant changes.
	policyVersion, decidedBy string
	lifetime                 *int
	decidedRevision          int64
	// chain is what the chain check read (verifyChain): the record the grant rests on and its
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
// set the release captured: the grant's row on the pool, answering ErrGrantNotLive for a grant no
// row has or that is not live and ErrNotYours for another session's; the session hold where
// requested; the names and chain (verifyChain); whether Dispatch calls the session's person a
// restricted member (restrictedOperator); and, where set re-checks the grant (checkRelease), the
// session's own rows and the grant's project facts (projectFacts). A failed read decides nothing
// about the grant. These reads hold no transaction, so a wait on the pool or on Dispatch holds
// neither the head's share lock nor a second connection.
func (m *Machine) releaseFacts(ctx context.Context, set *policy.Set, grantID, owner string, checkHold func(context.Context, string) error) (releaseReads, error) {
	var r releaseReads
	var live bool
	enr := &r.enr
	err := m.Store.Pool.QueryRow(ctx, `select g.enrollment_id, g.expires_at, `+grantAndEnrollmentLive("g", "e")+`,
		g.request_id, r.reason, r.rules_version, coalesce(r.decided_by, ''), r.lifetime_seconds, coalesce(r.policy_revision, 0), e.kind, e.operator, e.subject, e.issuer, c.service, c.host, e.projects, coalesce(e.session_id,''), c.subject
		from grants g join enrollments e on e.id=g.enrollment_id join requests r on r.id=g.request_id
		left join launcher_credentials c on c.id = e.launcher_credential_id where g.id=$1`, grantID).
		Scan(&r.enrollmentID, &r.expires, &live, &r.requestID, &r.reason, &r.policyVersion, &r.decidedBy, &r.lifetime, &r.decidedRevision, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Service, &enr.Host, &enr.Projects, &enr.SessionID, &enr.LauncherSubject)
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
	if checkHold != nil {
		if err := checkHold(ctx, deref(enr.Operator)); err != nil {
			return releaseReads{}, err
		}
	}
	// The one roster reading this release rests on, taken once the grant is the caller's and live:
	// its requester, the project facts' read of the projects the credential names
	// (credentialProjects) and every check below and in checkRelease read it.
	m.readRoster(set, enr)
	if r.granted, err = requestedSecrets(ctx, m.Store.Pool, r.requestID); err != nil {
		return releaseReads{}, err
	}
	if r.chain.recordID, r.chain.err = m.verifyChain(ctx, set, grantID); r.chain.err != nil {
		return r, nil
	}
	// One policy snapshot serves both the grant re-check and the minters' name, tier and owners.
	// A grant of a project-tagged name is re-checked on every release as a service's is: whether
	// its project is private, and whether the session's person may still see it, are Dispatch's
	// and not in the policy version (anyProjectTagged), so they are read here, on the pool and
	// outside any transaction (projectFacts), before the names are re-evaluated. A grant holding
	// a project-channels name is read every time too (anyChannelLimited): whether its credential
	// names a private project, which that tag's rule reads, is Dispatch's as well.
	names := make([]string, len(r.granted))
	for i, g := range r.granted {
		names[i] = g.name
	}
	tagged := anyProjectTagged(set, r.granted)
	channelLimited := anyChannelLimited(set, names)
	r.recheck = r.policyVersion != set.Version || anyServiceOwned(set, r.granted) || anyListed(set, r.granted) || anyGroupOwned(set, r.granted) || tagged || channelLimited || personPodGrant(*enr)
	return settled(m.expectCredential(ctx, *enr, names, set), func(ctx context.Context) (releaseReads, error) {
		read := r
		var err error
		if read.restricted, err = m.restrictedOperator(ctx, set, *enr); err != nil {
			return releaseReads{}, err
		}
		if read.restricted || !read.recheck {
			return read, nil
		}
		// The session's own rows are read before Dispatch is asked, so that nothing stands between
		// Dispatch's answers and the rule that decides on them: projectFacts answers facts younger
		// than projectaccess.CacheTTL as it returns (atDecision), and they are decided on then.
		own, err := m.requesterForNames(ctx, m.Store.Pool, m.principalOf(set, *enr), *enr, projectFacts{}, set, names)
		if err != nil {
			return releaseReads{}, err
		}
		if owner != "" && tagged && !channelLimited {
			ctx = context.WithValue(ctx, keptReleaseProjectStatusKey{}, true)
		}
		if read.facts, err = m.projectFacts(ctx, *enr, names, set); err != nil {
			return releaseReads{}, err
		}
		read.requester = read.facts.requester(own)
		return read, nil
	})
}

// preflight is a release's checks of grantID under set, the set the release captured:
// releaseFacts' reads, and then checkRelease in the release's fenced transaction, an approval's
// or release's (fence's aged), which commits before the release reads or mints any value, so no
// Secrets Manager call and no wait on Current's writer lock is made under the head's share lock.
// A grant end checkRelease writes commits there while the release answers ErrGrantNotLive; a
// fence that finds the head ahead of set answers errPolicyBehind, or policy.ErrPolicyStale, with
// nothing committed.
func (m *Machine) preflight(ctx context.Context, set *policy.Set, grantID, owner, at string) (grantRelease, error) {
	return m.releaseChecks(ctx, set, grantID, owner, at, true, nil)
}

// releaseChecks is preflight, or, where releases is false, its checks for a caller that is given no
// value whatever they answer, which so need no full validation of the head (fence's aged).
func (m *Machine) releaseChecks(ctx context.Context, set *policy.Set, grantID, owner, at string, releases bool, checkHold func(context.Context, string) error) (grantRelease, error) {
	read, err := m.releaseFacts(ctx, set, grantID, owner, checkHold)
	if err != nil {
		return grantRelease{}, err
	}
	tx, err := m.beginFenced(ctx, set, releases)
	if err != nil {
		return grantRelease{}, err
	}
	defer tx.Rollback(ctx)
	checked, err := m.checkRelease(ctx, tx, set, read, grantID, owner, at)
	if err := tx.finish(ctx, err); err != nil {
		return grantRelease{}, err
	}
	return checked, nil
}

// chainVerdict is a release's or a reuse's answer, in its fenced transaction tx, to the chain's
// refusal chain.err of grantID, which enrollmentID holds, of the record chain.recordID: the chain
// check (verifyChain) read it before tx, on the pool, and decided nothing on it. A chain that
// fails, ErrGrantChainInvalid and only that, writes GrantChainInvalidMessage naming at, the
// release ("values", "airlock") or "reuse", with the error's text as its reason; any other error,
// a database failure inside the check among them, writes nothing, since it is no failed chain. A
// group approval whose decider the group does not admit now writes GrantApproverLapsedMessage
// (noteLapsedApprover). It answers the chain's refusal, which each caller refuses or passes over.
// ApplyDecision, which also answers ErrGrantChainInvalid, is a decision and no release, and does
// not come through here.
//
// A chain that fails because a key the judge decided is one its judge tag no longer admits
// (record.JudgeTagRefusal: the tag taken off, or lowered below the grant's lifetime) also ends the
// grant for good, in tx (endJudgedGrant), after its head compare: the release, and every release
// after it, is refused, and putting the tag back does not revive it, as a lowered max-grant does
// not. The caller still answers the chain's refusal, which names the judge tag. A process behind
// the head never reaches here, so it ends no grant on a judge tag the committed head no longer
// holds.
//
// A key set does not serve at all gives the judge no seconds of it either, and the chain refuses
// it the same way; but that is no judge tag taken away. A secret deleted before a restore, a tag
// the load refuses or a value it cannot read pauses a person's grant (noLongerServed), so it
// pauses a judged one too: such a refusal answers noLongerServed, writes no broken-chain line and
// ends nothing, and the grant releases again once the key is served with a tag that admits it
// (unservedJudgeKey).
func (m *Machine) chainVerdict(ctx context.Context, tx *fencedTx, set *policy.Set, grantID, enrollmentID, at string, granted []requestedSecret, chain chainRead) error {
	chainErr := chain.err
	if errors.Is(chainErr, ErrGrantChainInvalid) {
		if name, unserved := unservedJudgeKey(set, chainErr); unserved {
			return noLongerServed(name)
		}
		m.logger().Warn(GrantChainInvalidMessage, "grant", grantID, "record_id", chain.recordID, "enrollment", enrollmentID, "at", at, "reason", chainErr.Error())
		if ended := m.endJudgedGrant(ctx, tx, grantID, chainErr); ended != nil {
			chainErr = ended
		}
	}
	m.noteLapsedApprover(grantID, chain.recordID, at, granted, chainErr)
	return chainErr
}

// unservedJudgeKey answers the key a chain refusal names, and true, when chainErr is a judge-tag
// refusal (record.JudgeTagRefusal) of a key set does not serve: the chain read no judge tag
// because there is no served secret to read one from. Any other refusal answers false.
func unservedJudgeKey(set *policy.Set, chainErr error) (string, bool) {
	var refusal record.JudgeTagRefusal
	if !errors.As(chainErr, &refusal) || refusal.Tagged || set == nil {
		return "", false
	}
	_, served := set.Secrets[refusal.Name]
	return refusal.Name, !served
}

// endJudgedGrant ends grantID for good in tx (endGrant) when chainErr, the chain's refusal of it,
// is a key's judge tag refusing the judge's approval (record.JudgeTagRefusal), recording the
// refusal's own words as the reason, and answers nil once it is ended or when chainErr is no such
// refusal. It answers an error only when the end itself fails (a database error), which the
// release returns in place of the chain's refusal.
func (m *Machine) endJudgedGrant(ctx context.Context, tx *fencedTx, grantID string, chainErr error) error {
	var refusal record.JudgeTagRefusal
	if !errors.As(chainErr, &refusal) {
		return nil
	}
	reason := fmt.Errorf("%w: %s's judge tag no longer admits this grant the model judge made: %s", ErrGrantNotLive, refusal.Name, refusal.Error())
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
// (mintRequest). Account reservations and the release audit use short database transactions.
// Neither holds a connection across the secret-store read or the upstream mint.
//
// A granted name the airlock's rules name is released as placeholders instead of as its value. A
// stored one is read as every other name's is, which is what says the value exists and which of
// its document's fields fill slots. A minted one calls no minter: its slots come from its type and
// the non-secret metadata its type's reader answers (airlockSlots, Machine.Minters), and the
// proxy mints the value itself when it first carries a call of the grant (AirlockValues). Such a
// name is left out of Values altogether — a CLI from before the airlock finds it missing and runs
// nothing, rather than running the command with a placeholder it does not understand — and what
// the session needs to reach it is Release.Airlock.
//
// call is what the session says of this release: the command it starts and the reason its own
// call gave. The release records both, with the reason of the grant's request, in its grant.used
// row and its ReleasedMessage line (auditGrantUsed); nothing else reads them, and they decide
// nothing about the release. call also carries the check its route made of the session.
//
// A release whose reads, mint and locks took longer than CheckLife makes every check again, its
// route's among them, before it answers (auditGrantUsed): a person who has lost the grant's project,
// has become a restricted member or is held since gets no value. It reads and mints nothing a second
// time.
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
		return m.valuesUnder(ctx, m.live(), grantID, enrollmentID, call, narrowing)
	})
}

// valuesUnder is one run of values under set, the set it captured.
func (m *Machine) valuesUnder(ctx context.Context, set *policy.Set, grantID, enrollmentID string, call ReleaseCall, narrowing *GitHubAppNarrowing) (Release, error) {
	began := m.clock().Now()
	var checkHold func(context.Context, string) error
	if call.Checked != nil {
		if call.Checked.Began.Before(began) {
			began = call.Checked.Began
		}
		checkHold = call.Checked.Again
	}
	if checkHold != nil && !m.checksProjectsUnder(set) {
		checkHold = nil
	}
	checked, asked, err := m.checkValues(ctx, set, grantID, enrollmentID, narrowing, checkHold)
	if err != nil {
		return Release{}, err
	}
	check := releaseCheck{began: began, again: func(ctx context.Context) error {
		if checkHold != nil {
			if err := checkHold(projectaccess.Fresh(ctx), deref(checked.enr.Operator)); err != nil {
				return err
			}
		}
		_, _, err := m.checkValues(ctx, set, grantID, enrollmentID, narrowing, nil)
		return err
	}}
	read, err := m.readRelease(ctx, grantID, checked, releaseRead{narrowing: narrowing})
	if err != nil {
		return Release{}, err
	}
	values := map[string]string{}
	valueExpires := map[string]time.Time{}
	splits := map[string]airlockSplit{}
	var leftOut map[string]map[string][]string
	var accountHolds map[string]time.Time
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
		if reservation := released.reservation; reservation.id != "" {
			if accountHolds == nil {
				accountHolds = make(map[string]time.Time)
			}
			accountHolds[reservation.account] = released.expires
		}
		name := released.name
		if narrowing != nil {
			name = asked
		}
		values[name] = released.value
		if !released.expires.IsZero() {
			valueExpires[name] = released.expires.UTC()
		}
	}
	release := Release{Values: values, Expires: checked.expires, ValueExpires: valueExpires, GitHubLeftOut: leftOut, Locations: grantLocations(checked.granted), GoogleAccountHolds: accountHolds}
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
	if err := m.auditGrantUsed(ctx, grantID, checked, check, use, read); err != nil {
		m.giveBack(ctx, read)
		return Release{}, err
	}
	if narrowing != nil {
		m.logGitHubAppAnswer(ctx, "release", asked, checked.granted[0].name, m.principalOf(set, checked.enr), checked.enr, *narrowing, "grant", grantID)
	}
	return release, nil
}

// checkValues is every check of the grant that the session's release makes before it reads a value,
// and for one with narrowing the name its value is handed over as.
func (m *Machine) checkValues(ctx context.Context, set *policy.Set, grantID, enrollmentID string, narrowing *GitHubAppNarrowing, checkHold func(context.Context, string) error) (checked grantRelease, asked string, err error) {
	if narrowing != nil && set.Configuration().GitHubAppFieldOff {
		return grantRelease{}, "", ErrGitHubAppFieldRefused
	}
	if err := m.hideGrantFromSession(ctx, set, grantID, enrollmentID); errors.Is(err, pgx.ErrNoRows) {
		return grantRelease{}, "", ErrGrantNotLive
	} else if err != nil {
		return grantRelease{}, "", err
	}
	if checked, err = m.releaseChecks(ctx, set, grantID, enrollmentID, "values", true, checkHold); err != nil {
		return grantRelease{}, "", err
	}
	if narrowing != nil {
		asked, err = m.narrowedRelease(ctx, checked, *narrowing)
	}
	return checked, asked, err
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

func (m *Machine) readValue(ctx context.Context, grantID string, checked grantRelease, g requestedSecret, served policy.Secret, airlock bool) (secrets.Minted, mintedFrom, error) {
	minted, from, err := m.release(ctx, g, served, airlock, checked)
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, m.readFailed(grantID, checked.enrollmentID, g.name, err)
	}
	return minted, from, nil
}

// readFailed is err, the failed read of granted name, as every release answers it, the one that
// mints and the one that reads metadata alike (airlockSlots): a name the store no longer holds
// (ErrSecretNotInStore), a profile's scope the minter refused, which is logged as a refused scope
// and handed back as it is, and any other failure named with the secret.
func (m *Machine) readFailed(grantID, enrollmentID, name string, err error) error {
	if errors.Is(err, secretstore.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrSecretNotInStore, name)
	}
	if errors.Is(err, secrets.ErrMintNarrowingRefused) {
		m.logger().Warn(NarrowingRefusedMessage, "grant", grantID, "enrollment", enrollmentID, "name", name, "error", err)
	}
	return fmt.Errorf("read %s: %w", name, err)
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
	now := m.live()
	rule := sourceRuleOf(now)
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
// BROKER_SECRETS_SECOND_PREFIX, as the policy configuration of the set that serves the name holds
// them (sourceRuleOf; the store answers them: secretstore.Config.SourcePrefixes); with second empty
// the rule counts equal sources alone, which is every broker that does not set it.
type sourceRule struct{ prefix, second string }

// sourceRuleOf is the rule set holds a frozen source to.
func sourceRuleOf(set *policy.Set) sourceRule {
	configuration := set.Configuration()
	return sourceRule{prefix: configuration.SourcePrefix, second: configuration.SecondSourcePrefix}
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
// it only where the frozen source counts as the policy's by rule (sourceRule.counts), and refuses the name
// as moved where it does not, ending nothing: checkRelease's re-check has already held the two to
// the rule wherever the policy's version moved, and a version that did not move serves the very
// source the request froze, so this refuses nothing a release could otherwise reach.
func readSource(rule sourceRule, g requestedSecret, served policy.Secret) (secretType, source string, minted bool, err error) {
	// The frozen source is read first, so a row holding one no policy built — mint: with no type
	// or no store source — is named as malformed rather than as a source that moved
	// (TestAMalformedMintedSourceIsNamedAndReleasesNothing).
	if _, _, _, err := policy.ParseTypeSource(g.source); err != nil {
		return "", "", false, fmt.Errorf("secret %s: %w", g.name, err)
	}
	if !rule.counts(g.source, served.Source) {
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
// behind its kind, since the kind it is behind is in the fingerprint; so can the judge tag of a
// profile behind the proxy, whose judge seconds are in it, where the source carries one now or the
// model judge decided the grant (decidedBy), so it carried one then; and so can the scopes tag of a
// google-service-account source whose profile has no google block of its own, whose scopes it
// mints at and holds in its fingerprint. A stored secret served by its own name behind the proxy
// has its own proxy tag in its fingerprint, and no judge seconds; a google-service-account one has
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
	if _, judged := record.JudgeLogin(decidedBy); served.Proxy != "" && (served.Judge != 0 || judged) {
		tags = append(tags, policy.TagJudge)
	}
	if scoped && served.Profile.Google == nil {
		tags = append(tags, policy.TagScopes)
	}
	if len(tags) == 0 {
		return fmt.Errorf(changed, ErrGrantNotLive, name)
	}
	return fmt.Errorf(changed+": its entry in the profiles file, or the %s tag of its source key %s", ErrGrantNotLive, name, strings.Join(tags, " or "), served.Profile.Source)
}

// checkOneLiveTokenTag answers ErrGrantNotLive where the one-live-token tag of the stored secret
// name is served from (mintSource) changed after policy revision decided, the one its grant was
// decided under, which ends the grant for good: at its release (checkRelease) and at Create's
// reuse of it (reuseUnder). The commit of each revision that changes a tag records it
// (store.CommitPolicyRevision), and tx holds the head for share, so no revision up to the one the
// caller decides under is still to be recorded.
func checkOneLiveTokenTag(ctx context.Context, tx pgx.Tx, name string, served policy.Secret, decided int64) error {
	secret := mintSource(name, served)
	var changed bool
	if err := tx.QueryRow(ctx, `select exists(select from one_live_token_tags where secret=$1 and revision > $2)`, secret, decided).Scan(&changed); err != nil {
		return fmt.Errorf("read the last change of %s's %s tag: %w", secret, policy.TagOneLiveToken, err)
	}
	if changed {
		return fmt.Errorf("%w: %s's %s tag changed since this grant was decided", ErrGrantNotLive, secret, policy.TagOneLiveToken)
	}
	return nil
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

// personPodActsForNobody is the refusal of a grant held by a person's pod of a role namespace that
// acts for no person now (rolePodActsForNobody: its namespace's roster group no longer admits its
// person), at an airlock connection (AirlockConnection) and the proxy's read of the enrollment's
// grants (ProxyGrantsOfEnrollment). It leaves the grant live: a roster read that went stale
// recovers, and the pod's own calls are refused meanwhile (enroll.Service.Lookup).
func personPodActsForNobody() error {
	return fmt.Errorf("%w: %w: this grant's session is a person's pod that acts for no person now", ErrGrantNotLive, errPersonPodActsForNobody)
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
// name, tier, and the GitHub profile's scope in effect (its target, or the profile's own),
// Google OAuth scopes from the policy snapshot Values checked to the minter (mintRequest). Either
// value is spent by the one line-ending rule (policy.TrimLineEnding): the
// stored value a session is handed, and the input the minter is given, are read by the one rule,
// and each value the rule changed is logged as TrailingLineEndingRemovedMessage with the secret's
// name. A token a minter makes is never touched; the rule reaches the stored value alone.
// The azure-login secret BROKER_AZURE_LOGIN_SECRET names (policy.Configuration.AzureLoginSecret), and each
// profile of it, also requires this name's grant decision to be approval, never automatic: its
// minter releases the broker's own projected token, which any identity that trusts the broker's
// subject takes. The gate compares the stored secret's policy name the minter binds by
// (mintSource), so a profile under another name is held to it too. Every other azure-login secret
// mints a token of its own ServiceAccount, and releases at the tier its owner chose.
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
//
// airlock says the airlock holds this name back, its value going to
// the proxy or to nobody, which serves a github-app or github-app-kms value-token profile its
// scope's token (mintWith). Every other release mints a value of its own.
//
// The stored value and mint configuration come from the policy that checked the grant.
func (m *Machine) release(ctx context.Context, g requestedSecret, served policy.Secret, airlock bool, checked grantRelease) (secrets.Minted, mintedFrom, error) {
	set := checked.set
	secretType, source, minted, err := readSource(sourceRuleOf(set), g, served)
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	if !minted {
		stored, err := m.storeOf(set).Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			return secrets.Minted{}, mintedFrom{}, err
		}
		return secrets.Minted{Value: m.trimmedValue(stored, g.name)}, mintedFrom{}, nil
	}
	if err := azureApproval(set, g, served, secretType); err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	mint := m.Minters[secretType].Mint
	if mint == nil {
		return secrets.Minted{}, mintedFrom{}, fmt.Errorf("secret %s is a minted type %q, but this broker has no token minter for it", g.name, secretType)
	}
	request, scope, version, err := m.typeRequest(ctx, g, served, secretType, source, checked)
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, err
	}
	return m.mintWith(ctx, set, mint, g.name, request, scope, version, airlock)
}

// mintWith is one release's mint of name with mint, the minter of request's type: the token it
// answered and what it was minted from (mintedFromOf), with each entry the cut of scope left out
// noted (noteLeftOut), or the minter's failure as a release answers it (typeRefused), version being
// the value version request's stored value was read at (typeRequest).
//
// airlock says the airlock holds name back, so its value goes to the airlock's proxy alone
// (AirlockValues). Such a read of a github-app or github-app-kms secret's value-token profile
// (scopeKeyOf) is served the token of its scope that an earlier read minted, while at least
// MintAgainBefore of it is left, and else mints the token later reads of the scope are served
// (scopeTokens.serve), counted by ScopeTokenReleases: the read's own checks have all run by now, and
// only its mint is shared.
// The token is held for name and for the stored secret request reads (request.Source), a reread
// of either of which drops it. Its mintedFrom says whether other reads hold its token
// (mintedFrom.scope), and such a token is never given back. Every other release mints a value of
// its own.
func (m *Machine) mintWith(ctx context.Context, set *policy.Set, mint Minter, name string, request secrets.MintRequest, scope *secrets.GitHubScope, version string, airlock bool) (secrets.Minted, mintedFrom, error) {
	from := mintedFromOf(request, scope)
	var token secrets.Minted
	var err error
	outcome := ""
	if key, keyed := scopeKeyOf(request.Type, request.Source, request.Value, scope); airlock && keyed {
		var taken, shared bool
		token, taken, shared, err = m.scopeTokens.serve(ctx, key, []string{name, request.Source}, m.clock().Now, func(minting context.Context) (secrets.Minted, error) {
			return mint(minting, request)
		})
		switch {
		case taken:
			from.scope, outcome = scopeServed, "hit"
		case shared:
			from.scope, outcome = scopeMinted, "miss"
		default:
			// Minted for the scope, but neither held for it nor waited for: this read's
			// alone, which it gives back as any value it minted.
			outcome = "miss"
		}
	} else {
		token, err = mint(ctx, request)
	}
	if err != nil {
		return secrets.Minted{}, mintedFrom{}, m.typeRefused(ctx, set, name, request.Type, version, err)
	}
	if outcome != "" {
		m.ScopeTokenReleases.Inc([2]string{"profile", name}, [2]string{"outcome", outcome})
	}
	if scope != nil {
		m.noteLeftOut(name, scope, token)
	}
	return token, from, nil
}

// azureApproval refuses the release of g, a name of secretType served as served, where secretType
// is azure-login, the stored secret it reads is the one BROKER_AZURE_LOGIN_SECRET names under set
// (policy.Configuration.AzureLoginSecret, compared by mintSource) and g's grant decision is not a
// person's approval: that secret is released to an approved grant alone, whether its release mints
// or reads metadata. Every other azure-login secret releases at the tier its owner chose.
func azureApproval(set *policy.Set, g requestedSecret, served policy.Secret, secretType string) error {
	if named := set.Configuration().AzureLoginSecret; secretType == policy.TypeAzureLogin && named != "" && mintSource(g.name, served) == named && g.decision != policy.Approval {
		return fmt.Errorf("%w: %w: Azure login requires a person's approval", ErrMintFailed, secrets.ErrMintRefused)
	}
	return nil
}

// typeRequest is the input a release of g under set, a minted name of secretType served as served
// from source, gives its minter or its metadata reader (mintRequest), the GitHub scope in effect
// inside it, and the value version set lists for the stored value read, which a refusal of that
// value is keyed on (typeRefused): a load that lists a newer one meanwhile decodes that one
// itself. The scope is its request's target's, or the profile's own. Create refused a target the
// profile cannot serve (checkTarget), and an edit of the profile since ends the grant
// (checkRelease), so a refusal of the scope here is one no release reaches; it is answered rather
// than read, since a scope it cannot build is never widened.
func (m *Machine) typeRequest(ctx context.Context, g requestedSecret, served policy.Secret, secretType, source string, checked grantRelease) (secrets.MintRequest, *secrets.GitHubScope, string, error) {
	set := checked.set
	scope, err := gitHubScope(g.name, served, g.target)
	if err != nil {
		return secrets.MintRequest{}, nil, "", err
	}
	value, err := m.storeOf(set).Read(ctx, source, secretstore.ReadOptions{})
	if err != nil {
		return secrets.MintRequest{}, nil, "", err
	}
	request := mintRequest(set, g.name, secretType, served, m.trimmedValue(value, g.name), scope, m.releasePerson(set, checked.enr))
	if secretType == policy.TypeGoogleSession {
		request.Session = checked.enr.SessionID
		request.Service, request.Runtime = m.googleSessionRuntime(set, checked.enr)
		if checked.expires != nil {
			request.GrantEnd = *checked.expires
		}
	}
	return request, scope, set.ValueVersion(g.name), nil
}

// typeRefused is err, the failure of the minter or the metadata reader of name's type secretType
// on the stored value of value version version, as a release answers it. A refusal of the
// profile's scope is answered as it is (secrets.ErrMintNarrowingRefused). Any other failure is a
// failed mint (ErrMintFailed), logged as MintFailedMessage with the class and the attempts the
// error names, which never quote the stored value or a token, unless the release's caller went
// away first: that failure is the caller's leaving, not the upstream's, and writes no line. A
// refusal of the stored value itself (secrets.ErrMintStoredValue) is no leaving, since it was made
// before any call and the value is as bad whoever waits: it also has the policy refuse the secret
// as value-malformed, at version and under secretType, under the release's bound rather than its
// caller's cancellation (withoutCaller). A process that has switched to a policy of other inputs
// than set's since marks nothing: another store's value can carry the same version.
func (m *Machine) typeRefused(ctx context.Context, set *policy.Set, name, secretType, version string, err error) error {
	if errors.Is(err, secrets.ErrMintNarrowingRefused) {
		return err
	}
	if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, secrets.ErrMintStoredValue) {
		return fmt.Errorf("%w: %w", ErrMintFailed, err)
	}
	m.logger().Error(MintFailedMessage, "name", name, "type", secretType, "class", secrets.MintErrorClass(err), "attempts", secrets.MintAttempts(err), "error", err)
	if errors.Is(err, secrets.ErrMintStoredValue) && set.SharesInputs(m.Policy.Get()) {
		refusal, stop := withoutCaller(ctx)
		m.Policy.RefuseValue(refusal, name, version, secretType, err)
		stop()
	}
	return fmt.Errorf("%w: %w", ErrMintFailed, err)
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

// mintRequest is the input one granted name's release under set gives its minter: the name, the
// stored secret the value was read from (mintSource), by which the deployment binds a minted type,
// with set's two bindings of it (BROKER_SERVICE_ACCOUNT_SECRETS, for the secret and for the name
// itself, and BROKER_AZURE_LOGIN_SECRET, which release's Azure gate compares too), the type tag its
// minters count their attempts under, the stored value as the line-ending rule spends it, the scope
// in effect of the GitHub profile the name is served as
// (gitHubScope), the person the session acts for (releasePerson; "" for Create's check, which
// mints for no session), and, from the policy snapshot the release was checked against, the
// tier, the owner and the Google OAuth scopes (the profile's google block, else its source's
// scopes tag). Create builds its request here too and sets Check on it (checkMint).
// The GitHub check uses the release's effective profile scope, and the Google session
// check validates the stored value and deployment binding without signing.
func mintRequest(set *policy.Set, name, secretType string, served policy.Secret, value string, scope *secrets.GitHubScope, person string) secrets.MintRequest {
	source, configuration := mintSource(name, served), set.Configuration()
	return secrets.MintRequest{
		Name:             name,
		Source:           source,
		Type:             secretType,
		HumanTier:        served.Tier == policy.TierHuman,
		Value:            value,
		Owner:            served.Owner,
		GoogleScopes:     served.ScopeURLs(),
		GitHub:           scope,
		Person:           person,
		BoundAccount:     configuration.ServiceAccounts[source],
		NameAccount:      configuration.ServiceAccounts[name],
		GoogleMintSource: configuration.GoogleMintSources[name],
		AzureLoginSecret: configuration.AzureLoginSecret,
	}
}

// releasePerson is the person a release of a grant enr holds is minted for: the person enr acts
// for now under set (operatorOf), as record.CanonicalLogin writes a login, and "" for a session that
// acts for no person, which the policy decides for in the same words (requester).
func (m *Machine) releasePerson(set *policy.Set, enr enrollmentRow) string {
	return record.CanonicalLogin(deref(m.operatorOf(set, enr)))
}

// mintSource is the policy name of the stored secret a release of name, served as served, reads
// its value from: the source of the profile name is served as, else name itself. It is what
// mintRequest puts in secrets.MintRequest.Source, and what the Azure gate compares with the policy
// configuration's azure-login secret (azureApproval), so the gate holds exactly the releases the
// azure-login minter gives the projected token to.
func mintSource(name string, served policy.Secret) string {
	if served.Profile != nil {
		return served.Profile.Source
	}
	return name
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
		from request_secrets where request_id=$1 and decision <> 'deny' order by name`, requestID)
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
// record whose group does not admit its decider now is the chain check's to refuse before this
// runs (record.ChainVerifier.Verify, noteLapsedApprover), so the refusal here is the plain one. So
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
// name whose requesters tag names a group not read in the last two hours pauses the grant while it
// is so, and does not end it (RequesterGroupUnread, policy.ReasonRequesterGroupUnread): the list
// may still name the person, and a fresh read says so.
// A grant the model judge decided — record.JudgeLogin reads a judge actor off its decidedBy — is
// held to the name's judge tag instead of to that login, and to the admin tag over both: the
// secret must not be an administrator's now, and its judge tag must still give the name a judge of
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
	switch {
	case d.Outcome == policy.Deny && d.Reason == policy.ReasonRequesterNotListed:
		return requesterNotListed(name)
	case d.Outcome == policy.Deny && d.Reason == policy.ReasonRequesterGroupUnread:
		// Paused, not ended: the list may still name this person, which a fresh read will say. The
		// groups are the ones the decision's one look found unread.
		return RequesterGroupUnread{Name: name, Groups: d.UnreadGroups}
	case projectDeny(d):
		return projectNotNamed(name)
	case d.Outcome == policy.Deny:
		return fmt.Errorf("%w: %s", ErrGrantNotLive, noLongerAllows(name))
	case d.Outcome != policy.Approval:
		return nil
	case frozenDecision == policy.Automatic && !set.Withholds(requester, name):
		return fmt.Errorf("%w: the current policy requires approval for %s", ErrGrantNotLive, name)
	case judged:
		return judgeStillDecides(set, name, lifetime)
	case !record.MayDecide(record.KindAgentSecret, d.Approver, "", decidedBy, set.Groups()):
		// A group-approved record whose group does not admit its decider now is the chain
		// check's to refuse and log (record.ChainVerifier.Verify, noteLapsedApprover), which runs
		// before this; here the policy's approver is not the one the grant was decided by.
		return fmt.Errorf("%w: %s now needs its owner's approval, which this grant does not have", ErrGrantNotLive, name)
	}
	return nil
}

// judgeStillDecides is stillAllowed's arm for a grant the model judge decided: the secret must
// not be one a person approves every release of under the live policy (an administrator's, or an
// Anthropic federation secret: policy.Secret.PersonApprovesEveryRelease), and its judge tag must
// still give name a judge of at least lifetime, the seconds the grant was given. The judge's
// authority is that tag and not a person's, so this arm reads the tag where the person's arm
// reads a login: a secret handed to another person ends a grant that person must approve and did
// not, and leaves a judged one alone, no person's approval being what it rested on, while a judge
// tag taken off the secret, or lowered below what this grant holds, refuses it. A release meets
// that refusal first in the chain check, which ends the grant for good there (record.MayJudge,
// endJudgedGrant); this arm holds a caller that re-checks a grant without the chain to the same
// rule. The tag is in the policy version (policy.Secret.Judge), so the release reaches this arm
// whenever it moved.
//
// The admin tag is read first, because it outranks whatever the judge tag says: the admin tag's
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
		return fmt.Errorf("%w: %s was granted until its session ends, which the judge never decides", ErrGrantNotLive, name)
	case !ok:
		return fmt.Errorf("%w: %s carries no judge tag now, so the judge no longer decides it", ErrGrantNotLive, name)
	case !record.JudgeAllowsLifetime(bound, *lifetime):
		return fmt.Errorf("%w: %s's judge tag now lets the judge decide at most %d seconds of it, short of this grant's %d", ErrGrantNotLive, name, bound, *lifetime)
	}
	return nil
}

// errSourceMoved is stillAllowed's refusal of a name served from a source its grant's frozen one
// does not count as (sourceRule.counts): a type changed or removed, a secret replaced on AWS, the
// broker moved between stores with no second prefix to carry the grant. Values ends such a grant
// for good (endGrant).
var errSourceMoved = errors.New("source moved")

// errGrantMoved is the refusal of a release during which its grant went to another enrollment, as an
// adoption or a claim's hand-over moves it. The grant lives on there, so its words are not those of a
// grant that ended: the proxy ends no call for it that joined after its read began (proxy's grantOver).
var errGrantMoved = fmt.Errorf("%w: it moved to another enrollment during this release", ErrGrantNotLive)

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

// errPersonPodActsForNobody marks personPodActsForNobody's refusal, which ends no grant.
var errPersonPodActsForNobody = errors.New("a person's pod that acts for nobody")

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
// secret): one of the reads the broker's model judge makes of the machine before it decides a
// pending request (judge.Requests, whose others are JudgeProject, JudgeRequestState and
// RecordScope, and whose writes, the ones a verdict makes, are ApplyJudgeDecision, DenyJudged and
// LogJudged, in machine_state.go).
//
// It re-reads everything now rather than taking what the request froze. The policy is the one at the
// committed head (shownSet), which a request made minutes ago may not have been decided under, and
// what the judge then writes is held to the head itself (ApplyJudgeDecision, DenyJudged);
// and the requester comes from the database through the same m.requester Create decides with, so the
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
	set := m.shownSet(ctx)
	enr, err := m.policyEnrollment(ctx, set, enrollmentID)
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	requester, err := m.readPolicyRequester(ctx, enr, set, []string{name})
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	decision, err := set.Evaluate(name, requester)
	if err != nil {
		return policy.Decision{}, false, false, err
	}
	return decision, set.Withholds(requester, name), set.Secrets[name].PersonApprovesEveryRelease(), nil
}

// MayConfirmSecretVersion reports whether the session can get a value under a decision it can satisfy.
func (m *Machine) MayConfirmSecretVersion(ctx context.Context, enrollmentID string, set *policy.Set, names []string) (bool, error) {
	enr, err := m.policyEnrollment(ctx, set, enrollmentID)
	if err != nil {
		return false, err
	}
	requester, err := m.readPolicyRequester(ctx, enr, set, names)
	if err != nil {
		return false, err
	}
	var firstErr error
	for _, name := range names {
		decision, err := requestDecision(set, name, requester)
		if err != nil {
			firstErr = cmp.Or(firstErr, err)
			continue
		}
		if decision.Reason == policy.ReasonRequesterGroupUnread {
			firstErr = cmp.Or(firstErr, fmt.Errorf("cannot read requester group membership for %s: %s", name, decision.UnreadGroups))
			continue
		}
		if set.Withholds(requester, name) {
			continue
		}
		if decision.Outcome == policy.Approval {
			err := record.CheckDecider(record.KindAgentSecret, decision.Approver, "", requester.Operator, set.Groups())
			if err != nil {
				if errors.Is(err, record.ErrApproverNotAdmittedNow) {
					firstErr = cmp.Or(firstErr, err)
				}
				continue
			}
		} else if decision.Outcome != policy.Automatic {
			continue
		}
		served := set.Secrets[name]
		if err := azureApproval(set, requestedSecret{name: name, decision: decision.Outcome}, served, served.Type()); err == nil {
			return true, nil
		}
	}
	return false, firstErr
}

func (m *Machine) policyEnrollment(ctx context.Context, set *policy.Set, enrollmentID string) (enrollmentRow, error) {
	enr, err := m.enrollment(ctx, set, enrollmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return enrollmentRow{}, fmt.Errorf("enrollment %s is no longer live: %w", enrollmentID, err)
	}
	return enr, err
}

func (m *Machine) readPolicyRequester(ctx context.Context, enr enrollmentRow, set *policy.Set, names []string) (policy.Requester, error) {
	// The session's own rows first, so nothing stands between Dispatch's answers and the
	// evaluation that decides on them (projectFacts, atDecision).
	own, err := m.requesterForNames(ctx, m.Store.Pool, m.principalOf(set, enr), enr, projectFacts{}, set, names)
	if err != nil {
		return policy.Requester{}, err
	}
	// Membership and project facts share the judge's bound for Dispatch reads.
	reads, cancel := m.judgeDispatch(m.expectCredential(ctx, enr, names, set))
	defer cancel()
	return settled(reads, func(ctx context.Context) (policy.Requester, error) {
		restricted, err := m.restrictedOperator(ctx, set, enr)
		if err != nil {
			return policy.Requester{}, err
		}
		facts, err := m.projectFacts(ctx, enr, names, set)
		if err != nil {
			return policy.Requester{}, err
		}
		own.Restricted = restricted
		return facts.requester(own), nil
	})
}

// JudgeRequestState answers the state a decision on recordID would meet now: the second
// question the broker's model judge asks the machine (judge.Requests), read immediately before
// it spends a model call on the request.
//
// It answers what applyDecisionAttempt's own state read answers, in the same words: "pending"
// for a request still waiting on its person, "expired" for one whose pending_expires_at has
// passed though the sweep has not written that transition yet — the decision transaction
// answers such a request ErrExpired, so a judge that asked a model about it would have paid for
// an approval the machine then refused — and the row's own state for one already granted,
// denied, cancelled or expired. The request is the one the record names, as every read of this
// package is, and the read takes no lock: it is a gate on work the judge is about to start and
// never the check a decision is made under, which applyDecisionAttempt makes again under its
// own `for update`.
//
// A record with no request row is pgx.ErrNoRows, which the judge records as a state it could
// not read and asks nothing on.
func (m *Machine) JudgeRequestState(ctx context.Context, recordID string) (string, error) {
	var state string
	var expired bool
	if err := m.Store.Pool.QueryRow(ctx, `select state, pending_expires_at <= now() from requests where record_id=$1`, recordID).
		Scan(&state, &expired); err != nil {
		return "", err
	}
	if state == "pending" && expired {
		return "expired", nil
	}
	return state, nil
}

// getRequestQuery is Get's read of request $1 with its record's approver and its unrevoked grant,
// which it reads by request_id through grants_request. A request has at most one grant (insertGrant
// writes one, once, for the request it decides), so `limit 1` picks among at most that one.
const getRequestQuery = `select r.id, r.state, r.enrollment_id, r.lifetime_seconds, r.decided_at, r.decided_by, r.decision_detail, r.record_id, cr.approver,
		(select g.id::text from grants g where g.request_id=r.id and g.revoked_at is null limit 1), r.state='pending' and coalesce(r.judge_until > now(), false),
		coalesce(nullif(e.session_id, ''), nullif(r.session_id, '')), coalesce(r.reason, ''), r.created_at
		from requests r left join credential_requests cr on cr.id = r.record_id
		left join enrollments e on e.id = r.enrollment_id where r.id=$1`

// Get reads one request by id. Its Approver is the approver column of its credential-request
// record, the column PendingForApprover lists the record by, so the request names exactly the
// person whose list shows it; a request with no record has none. JudgeDeciding is whether the
// judge holds it now: pending, with its judge_until ahead. Its GrantID is the request's unrevoked
// grant, and its SessionID, Reason and CreatedAt say who made it, why and when.
func (m *Machine) Get(ctx context.Context, id string) (Request, error) {
	var r Request
	var enrollmentID string
	err := m.Store.Pool.QueryRow(ctx, getRequestQuery, id).
		Scan(&r.ID, &r.State, &enrollmentID, &r.LifetimeSeconds, &r.DecidedAt, &r.DecidedBy, &r.Detail, &r.RecordID,
			&r.Approver, &r.GrantID, &r.JudgeDeciding, &r.SessionID, &r.Reason, &r.CreatedAt)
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
// the request hangs off now (Machine.owner). The read and cancel routes compare owners.
// Cancel also checks the session when the caller sends a body and has a session ID.
// An enrollment with no owner does not share its requests.
// A person's pod shares its person's owner only while it acts for that person (unmappedPersonPod):
// while BROKER_POD_OPERATORS maps its account to them, or its role namespace's roster group admits
// them. It reads the request's enrollment as it stands, which an adoption rewrites, so a
// request that moved with its session belongs to whoever it moved to. GET /v1/requests/{id}
// checks it before it answers, and its held read reads it again at each step while the request is
// pending. A request with no row is pgx.ErrNoRows.
func (m *Machine) OwnerAndState(ctx context.Context, requestID string) (owner, state string, judging bool, err error) {
	owner, err = m.ownerShown(ctx, m.Store.Pool.QueryRow(ctx, `select `+ownerColumns("e")+`, r.state, coalesce(r.state = 'pending' and r.judge_until > now(), false)
		from requests r join enrollments e on e.id = r.enrollment_id where r.id=$1`, requestID), &state, &judging)
	return owner, state, judging, err
}

// EnrollmentOwner is OwnerAndState's owner for an enrollment (Machine.owner). A caller's proof
// names a live enrollment, so pgx.ErrNoRows means it ended under the call.
func (m *Machine) EnrollmentOwner(ctx context.Context, enrollmentID string) (string, error) {
	return m.ownerShown(ctx, m.Store.Pool.QueryRow(ctx, `select `+ownerColumns("e")+` from enrollments e where e.id=$1`, enrollmentID))
}

// ownerColumns is the one SQL text of the columns of the enrollment aliased alias that
// Machine.owner reads: the owner it records, its id, kind, operator, subject, issuer and the
// service of the login that enrolled it (credentialServiceOf), the last two of which decide whether
// a person's pod of a role namespace still acts for its person (unmappedPersonPod). OwnerAndState,
// EnrollmentOwner and Cancel select these columns first, and scanOwnerRow reads them.
func ownerColumns(alias string) string {
	return alias + `.owner, ` + alias + `.id::text, ` + alias + `.kind, ` + alias + `.operator, ` + alias + `.subject, ` +
		alias + `.issuer, ` + credentialServiceOf(alias)
}

// credentialServiceOf is the SQL text of the service of the launcher credential that enrolled the
// enrollment aliased alias, null for one no credential enrolled. A person's pod of a role namespace
// is one whose login is under podperson.LoginService, so every read whose row unmappedPersonPod or
// operatorOf takes selects it, as it selects the enrollment's issuer.
func credentialServiceOf(alias string) string {
	return `(select c.service from launcher_credentials c where c.id = ` + alias + `.launcher_credential_id)`
}

// scanOwnerRow scans row, whose first columns are ownerColumns, into the owner the enrollment
// records and what Machine.owner reads beside it, and the columns after them into rest.
func scanOwnerRow(row pgx.Row, rest ...any) (recorded *string, enr enrollmentRow, err error) {
	err = row.Scan(append([]any{&recorded, &enr.ID, &enr.Kind, &enr.Operator, &enr.Subject, &enr.Issuer, &enr.Service}, rest...)...)
	return recorded, enr, err
}

// scanOwner is the owner under set of the enrollment row's ownerColumns name (Machine.owner), with
// the columns after them scanned into rest.
func (m *Machine) scanOwner(set *policy.Set, row pgx.Row, rest ...any) (string, error) {
	recorded, enr, err := scanOwnerRow(row, rest...)
	if err != nil {
		return "", err
	}
	return m.owner(set, recorded, enr), nil
}

// ownerShown is scanOwner for a row read on the pool, under shownSet. It asks for that set only where
// a policy decides the owner, for a person's pod's row, so no step of a held read of any other
// request reads the policy head.
func (m *Machine) ownerShown(ctx context.Context, row pgx.Row, rest ...any) (string, error) {
	recorded, enr, err := scanOwnerRow(row, rest...)
	if err != nil {
		return "", err
	}
	var set *policy.Set
	if personPodGrant(enr) {
		set = m.shownSet(ctx)
	}
	return m.owner(set, recorded, enr), nil
}

// owner is whose requests enrollment enr makes under set, which OwnerAndState, EnrollmentOwner and Cancel
// compare. It is the owner that the enrollment records (recorded: enrollments.owner, enroll's
// ownerKey), or 'enrollment:<id>' for an enrollment that records none. No other enrollment's
// owner can spell that text. A person's pod records its person's owner, but it has that owner
// only while it acts for that person (unmappedPersonPod, the test that requester reads too):
// while BROKER_POD_OPERATORS maps its account to them, or, for a person's pod of a role
// namespace, while a read of its namespace's roster group two hours old or newer lists them.
// Otherwise the pod's owner is 'enrollment:<id>'. The pod then reads and cancels its own requests
// alone, and its person reads none of them. The setting and the roster are read in Go, so the
// owner is computed here and not in SQL.
func (m *Machine) owner(set *policy.Set, recorded *string, enr enrollmentRow) string {
	if recorded == nil || m.unmappedPersonPod(set, enr) {
		return "enrollment:" + enr.ID
	}
	return *recorded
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
	// The session that made the request, or null when it named none.
	SessionID *string `json:"session_id"`
	// The reason for the request, empty if it gave none.
	Reason string `json:"reason"`
}

func requestSessionExpr(enrollment, request string) string {
	return "coalesce(nullif(" + enrollment + ", ''), nullif(" + request + ", ''))"
}

var storedRequestSession = requestSessionExpr("e.session_id", "r.session_id")

// The grant arm follows the grant's own enrollment_id, which adoption rewrites. Its expiry
// check uses the row-time clock because a transaction can predate the listing's snapshot.
var enrollmentRequestsQuery = `select g.id, g.request_id, g.approver, g.expires_at, ` + storedRequestSession + `, r.reason, g.created_at
		from grants g join enrollments e on e.id=g.enrollment_id
		join requests r on r.id=g.request_id
		where g.enrollment_id=$1 and ` + grantAndEnrollmentLive("g", "e") + ` and (g.expires_at is null or g.expires_at > clock_timestamp())
		union all
		select null, r.id, null, null, ` + storedRequestSession + `, r.reason, r.created_at
		from requests r join enrollments e on e.id=r.enrollment_id
		where r.enrollment_id=$1 and r.state='pending' and r.pending_expires_at > clock_timestamp()
		and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		order by expires_at nulls last, created_at, request_id`

// PendingRequestSummary is a pending request that the enrollment still holds for a decision.
type PendingRequestSummary struct {
	// The request's id, which status and cancel take.
	RequestID string `json:"request_id"`
	// The session that made the request, or null when it named none.
	SessionID *string `json:"session_id"`
	// The reason for the request, empty if it gave none.
	Reason string `json:"reason"`
}

// EnrollmentRequests reads both lists in one snapshot. A request approved concurrently
// must not disappear between the pending list and the live grants list.
func (m *Machine) EnrollmentRequests(ctx context.Context, enrollmentID string) ([]Grant, []PendingRequestSummary, error) {
	return readEnrollmentRequests(ctx, m.Store.Pool, enrollmentID)
}

func readEnrollmentRequests(ctx context.Context, q querier, enrollmentID string) ([]Grant, []PendingRequestSummary, error) {
	rows, err := q.Query(ctx, enrollmentRequestsQuery, enrollmentID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	grants, pending := []Grant{}, []PendingRequestSummary{}
	for rows.Next() {
		var id *string
		var g Grant
		if err := rows.Scan(&id, &g.RequestID, &g.Approver, &g.ExpiresAt, &g.SessionID, &g.Reason, nil); err != nil {
			return nil, nil, err
		}
		if id == nil {
			pending = append(pending, PendingRequestSummary{RequestID: g.RequestID, SessionID: g.SessionID, Reason: g.Reason})
		} else {
			g.ID = *id
			grants = append(grants, g)
		}
	}
	return grants, pending, rows.Err()
}

// grantUnexpiredIndexed is the SQL predicate that grant alias's expiry has not passed, written as
// grants_enrollment_live_expiry (store/migrations/0056_grants_live_expiry.up.sql) keys a grant's
// expiry: a grant with no expiry, which lasts until its session ends, reads as expiring at
// infinity. Every read and state transition that asks whether a grant is live now writes it beside
// revoked_at is null, but the broker-wide read of a person's grants (grantsForApproverQuery). The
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

// grantExpiry is the end insertGrantQuery gives a grant of lifetimeParameter seconds, which a
// successor's precondition (checkSuccessorProgress) compares on the same transaction, so both read
// one now().
func grantExpiry(lifetimeParameter string) string {
	return "now() + make_interval(secs => " + lifetimeParameter + ")"
}

var insertGrantQuery = `insert into grants (id, request_id, enrollment_id, approver, expires_at)
	values ($1,$2,$3,$4, ` + grantExpiry("$5") + `)`

// insertGrant writes a grant that lasts lifetimeSeconds from now, or, when nil, until its session
// ends: a null expires_at, which endEnrollment's revoke alone ends.
func insertGrant(ctx context.Context, tx pgx.Tx, requestID, enrollmentID, approver string, lifetimeSeconds *int) (string, error) {
	id := uuid.NewString()
	_, err := tx.Exec(ctx, insertGrantQuery, id, requestID, enrollmentID, nullable(approver), lifetimeSeconds)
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
	// SessionID is the effective session. Reason is the reason in its signed request.
	SessionID, Reason string
	SessionTitle      string // populated only for kept rows of the asking session
}

var pendingRequestSession = requestSessionExpr("$3::text", "req.session_id")

// pendingRequests reads unexpired requests of the enrollment for any name in sorted, oldest
// first. A grant reuse only needs the asking session's rows. Each row carries its names,
// lifetime and credential-request record. Create holds every requested name's advisory lock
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
func pendingRequests(ctx context.Context, q querier, scope requestScope, sorted []string, sessionOnly bool) ([]pendingRequestRow, error) {
	rows, err := q.Query(ctx, `select req.id, req.lifetime_seconds, array_agg(s.name order by s.name),
			cr.body, cr.created_at, coalesce(`+pendingRequestSession+`, ''), coalesce(req.reason, '')
		from requests req join request_secrets s on s.request_id=req.id
		left join credential_requests cr on cr.id = req.record_id
		where req.enrollment_id=$1 and req.state='pending' and `+requestBeforeDeadline+` and exists (
			select 1 from request_secrets matching where matching.request_id=req.id and matching.name = any($2)
		) and (not $4::boolean or coalesce(`+pendingRequestSession+`, '')=$5)
		group by req.id, req.lifetime_seconds, req.created_at, cr.id, cr.body, cr.created_at order by req.created_at, req.id`,
		scope.enrollmentID, sorted, scope.session.Enrollment, sessionOnly, scope.session.id())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRequestRow, error) {
		var p pendingRequestRow
		err := row.Scan(&p.ID, &p.Lifetime, &p.Names, &p.RecordBody, &p.RecordCreatedAt, &p.SessionID, &p.Reason)
		// array_agg orders the names in the database's collation, and Create compares them with
		// names sorted in Go's.
		slices.Sort(p.Names)
		return p, err
	})
}

// pendingOverlap reports whether a pending request of the asking session that this broker keeps
// holds one of sorted: one pendingRequests finds that is not signed for another broker address
// (signedForAnotherBroker), which Create ends rather than keeps. It reads on the pool with no
// lock, so its answer is createDeciding's reason to skip the profile check and no more: the locked
// transaction reads again and decides.
func (m *Machine) pendingOverlap(ctx context.Context, scope requestScope, sorted []string) (bool, error) {
	pending, err := pendingRequests(ctx, m.Store.Pool, scope, sorted, true)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(pending, func(p pendingRequestRow) bool { return !m.signedForAnotherBroker(p) }), nil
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
	_, err := m.pendingSignedRequest(p)
	return errors.Is(err, record.ErrAudienceMismatch)
}

func (m *Machine) pendingSignedRequest(p pendingRequestRow) (record.RequestObject, error) {
	if p.RecordBody == nil || p.RecordCreatedAt == nil {
		return record.RequestObject{}, nil
	}
	_, obj, err := m.verifiedRequest(*p.RecordBody, *p.RecordCreatedAt)
	return obj, err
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
// did not deny, with args bound to its parameters: $1 the enrollment, $2 the asked lifetime, $3
// whether the signed request names that lifetime, $4 the enrollment's session id, $5 the
// effective session id, and successorLookupQuery's $6, the grant a successor replaces) and
// answers every request whose names are exactly sorted, each with the
// grant its row named, in the query's own order, or none. Names are compared as sets of whole
// strings, never as one joined string, so a name containing a separator cannot pass for two
// names. The grant's id is read beside the request's rather than looked up again because
// reuseLiveGrant ends exactly the grant this row matched when the policy no longer allows it.
// It reads every row and closes them before it returns, so no connection is held open while the
// caller checks each match, which reads and writes on connections of its own.
// Which column $1 is compared against is the query's own; reuseLookupQuery names both the grants
// row's and the requests row's own enrollment_id, the columns an adoption rewrites.
func matchingRequests(ctx context.Context, q querier, query string, sorted []string, args ...any) ([]liveMatch, error) {
	rows, err := q.Query(ctx, query, args...)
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
// is $1's too, belongs to the asking session and is granted, and the grant answers the asked
// lifetime $2, and with that request's secret names and the target and GitHub-field columns of
// each name the policy did not deny, as requestedSecrets reads them. A grant answers $2 when its
// request asked for that very lifetime.
// When the signed request names no lifetime ($3 false, so $2 is Create's default), a grant that
// covers $2 answers it too: one with no expiry, lasting until its session ends, or one that lasts
// at least $2 from now. An ask for no lifetime (until the session ends) is covered only by a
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
//
// For an ordinary request, skip an automatic grant too close to expiry to hand out for another
// release. Use the database clock and the values route's deadline, capped at half the requested
// lifetime so short-lived grants can still be reused. Grants with an approval record keep their
// full reuse window: do not ask for another approval before the first one expires.
var reuseLookupQuery = liveGrantsLookup(fmt.Sprintf(`
	and (r.record_id is not null or g.expires_at is null
		or g.expires_at > clock_timestamp() + make_interval(secs => least(%d, $2::int / 2.0)))`, wire.ReleaseDeadline/time.Second))

// successorLookupQuery is for an explicit replacement (CreateReplacing). It matches live grants
// that end later than $6, the grant it replaces, newest first. A grant that ends with its session
// ends later than any that has an end, so it is no successor of one that ends with its session
// too; neither is the replaced grant itself, nor an older grant that ends sooner.
var successorLookupQuery = liveGrantsLookup(`
	and coalesce(g.expires_at, 'infinity'::timestamptz) > (select coalesce(p.expires_at, 'infinity'::timestamptz) from grants p where p.id=$6)`)

func (s requestScope) grantLookup(lifetime *int, named bool, replaces string) (string, []any) {
	args := []any{s.enrollmentID, lifetime, named, s.session.Enrollment, s.session.id(), replaces}
	if replaces == "" {
		return reuseLookupQuery, args[:5]
	}
	return successorLookupQuery, args
}

// liveGrantsLookup builds the lookup shared by ordinary and successor requests, with an extra
// condition for each.
func liveGrantsLookup(more string) string {
	return `select r.id, g.id::text, n.names, n.scopes from grants g
	cross join lateral (
		select r.id, r.record_id from requests r
		where r.id=g.request_id and r.enrollment_id=$1 and r.state='granted'
		and coalesce(` + requestSessionExpr("$4::text", "r.session_id") + `, '')=$5 and (
			r.lifetime_seconds is not distinct from $2 or (not $3 and (g.expires_at is null or ($2::int is not null and g.expires_at >= now() + make_interval(secs => $2))))
		)
		offset 0
	) r
	cross join lateral (select array_agg(s.name) names,
			jsonb_agg(jsonb_build_object('account', coalesce(s.target_account, ''), 'repositories', s.target_repositories,
				'github_app_field', s.github_app_field, 'github_app_read_only', s.github_app_read_only)) filter (where s.decision <> 'deny') scopes
		from request_secrets s where s.request_id=r.id) n
	where g.enrollment_id=$1 and g.revoked_at is null and ` + grantUnexpiredIndexed("g") + ` and n.names is not null` + more + `
	order by g.created_at desc`
}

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
// is no person's pod's (personPodGrant: the policy's version does not cover whom the pod acts for,
// which BROKER_POD_OPERATORS or its role namespace's roster group decides), or the current policy
// still allows it to the session (stillAllowed, the check Values makes, which holds a judged grant
// to the judge its name's tags still give it, over the grant's own lifetime, and refuses one whose
// secret the policy now tags as an administrator's), and its whole approval chain still verifies
// (verifyChain and chainVerdict, the check Values makes, the chain read first). A caller that already
// holds a live grant for these exact names never re-asks a human who already approved it, a policy
// tightened since then is never bypassed by reuse, and neither is a chain that no longer verifies.
// Every exact match is a candidate, newest grant first, and each gets those checks in turn. A
// candidate whose chain fails, or whose group approval has lapsed, is passed over for the next,
// and logged (GrantChainInvalidMessage, GrantApproverLapsedMessage, at=reuse). A grant a
// requesters group not read in the last two hours pauses (policy.ReasonRequesterGroupUnread) is
// not ended, as Values leaves it, and the reuse answers the pause (RequesterGroupUnread), so Create
// refuses with it and the session asks again once the group is read. A session's next enrollment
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
// An automatic grant a person's pod got as that person is not ended once the pod no longer acts
// for that person (BROKER_POD_OPERATORS no longer maps its account to them, or its role
// namespace's roster group no longer admits them), but its re-check refuses it (ErrGrantNotLive),
// which answers no reusable grant, so Create asks for the names afresh. The grant is reusable
// again once the pod acts for the person again. The exception is a grant whose secret's
// requesters tag names the person: the secret no longer lists the requester, so the grant is ended
// for good, as the paragraph above says (errRequesterNotListed). A person's pod of a role
// namespace makes no Create meanwhile, since enroll.Service.Lookup refuses its signed calls.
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
// So is a grant of which a granted name's secret has had its one-live-token tag changed since the
// grant was decided (checkOneLiveTokenTag), as its release ends it.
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
// check always ran (verifyChain), and decides nothing on its own; a candidate of another target or
// field is passed over in the transaction before its chain's verdict (reuseUnder), so its chain is
// never checked. Dispatch's answers (enr.Restricted, facts) came before it, in
// Create. Then one fenced transaction (beginFenced) reads the head for share and
// compares it with set before anything else, and holds that lock through the lookup, the
// candidates' rows, the chain's verdict on each (chainVerdict) and every re-check, so every grant
// end, a judge tag's included, commits under it, and a reuse answers only under the committed
// head. A grant the lookup finds there that the chain check did not read, one made in between, is
// passed over, and the ask is answered as if it were not there. A reuse writes no request, record
// or decision, and leaves the grant's request with the revision it was decided under. A head
// that moved ahead of set answers errPolicyBehind, or policy.ErrPolicyStale, with nothing
// committed (Create's fenced). The chain check reads set's judge tags (verifyChain), so the head
// compare that finds the head equal to set holds the chain to the committed head too, and the
// chain's verdict reads the set the chain read.
// For a successor request (CreateReplacing, replaces not "") the candidates are the live grants
// that end later than replaces alone (successorLookupQuery). It answers every candidate its pool
// lookup read, which lockForInsert does not read as new. A candidate only the fenced lookup found,
// or one an approval made after it, is not among them, so lockForInsert reads for the reuse again
// and that candidate gets its chain check.
func (m *Machine) reuseLiveGrant(ctx context.Context, principal SessionPrincipal, enr enrollmentRow, scope requestScope, sorted []string, lifetime *int, named bool, set *policy.Set, target record.Target, facts projectFacts, narrowing *GitHubAppNarrowing, replaces string) (Request, bool, []liveMatch, error) {
	query, args := scope.grantLookup(lifetime, named, replaces)
	read, err := matchingRequests(ctx, m.Store.Pool, query, sorted, args...)
	if err != nil {
		return Request{}, false, nil, err
	}
	if len(read) == 0 {
		return Request{}, false, nil, nil
	}
	chains := make(map[string]chainRead, len(read))
	if !enr.Restricted {
		for _, match := range read {
			if !sameTarget(match.granted, target) || !sameGitHubAppField(match.granted, narrowing) {
				continue
			}
			var c chainRead
			c.recordID, c.err = m.verifyChain(ctx, set, match.grantID)
			chains[match.grantID] = c
		}
	}
	tx, err := m.beginFenced(ctx, set, false)
	if err != nil {
		return Request{}, false, nil, err
	}
	defer tx.Rollback(ctx)
	requestID, err := m.reuseUnder(ctx, tx, principal, enr, sorted, query, args, set, target, facts, narrowing, chains)
	if err := tx.finish(ctx, err); err != nil {
		return Request{}, false, nil, err
	}
	if requestID == "" {
		return Request{}, false, read, nil
	}
	r, err := m.Get(ctx, requestID)
	if err != nil {
		return Request{}, false, nil, err
	}
	return r, true, read, nil
}

// chainRead is what the chain check (verifyChain) read of one grant before the fenced
// transaction of a release or a reuse: the record the grant rests on and the chain's refusal, nil
// where it verifies.
type chainRead struct {
	recordID string
	err      error
}

// reuseUnder is reuseLiveGrant's checks in tx, its fenced transaction, over the candidates query
// finds there with args, newest first, each with the chain check chains read of it: the request
// the first candidate that passes every check rests on, or "" where none does, with the grant ends
// the checks made in tx. A candidate paused by a requesters group with no fresh read answers its
// pause (RequesterGroupUnread) at once, which Create answers 503 for the caller to ask again.
func (m *Machine) reuseUnder(ctx context.Context, tx *fencedTx, principal SessionPrincipal, enr enrollmentRow, sorted []string, query string, args []any, set *policy.Set, target record.Target, facts projectFacts, narrowing *GitHubAppNarrowing, chains map[string]chainRead) (string, error) {
	matches, err := matchingRequests(ctx, tx, query, sorted, args...)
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
		var decidedRevision int64
		if err := tx.QueryRow(ctx, `select rules_version, coalesce(decided_by, ''), lifetime_seconds, coalesce(policy_revision, 0) from requests where id=$1`, match.requestID).Scan(&rulesVersion, &decidedBy, &grantLifetime, &decidedRevision); err != nil {
			return "", err
		}
		// The chain first, as a release checks it: one that fails, or a group approval that has
		// lapsed, is passed over for the next candidate, its lines written as a release writes
		// them.
		if chain.err != nil {
			err := m.chainVerdict(ctx, tx, set, match.grantID, enr.ID, "reuse", granted, chain)
			if errors.Is(err, ErrGrantChainInvalid) || errors.Is(err, ErrGrantNotLive) {
				continue candidates
			}
			return "", err
		}
		recheck := rulesVersion != set.Version || anyServiceOwned(set, granted) || anyListed(set, granted) || anyGroupOwned(set, granted) || anyProjectTagged(set, granted) || personPodGrant(enr)
		var requester policy.Requester
		if recheck {
			if requester, err = m.requesterForNames(ctx, tx, principal, enr, facts, set, sorted); err != nil {
				return "", err
			}
			// Create read Dispatch's project answers before this transaction: past their bound
			// at this use they decide nothing (factsHeld).
			if err := m.factsHeld(set, facts); err != nil {
				return "", err
			}
		}
		for _, g := range granted {
			if recheck {
				err := stillAllowed(set, sourceRuleOf(set), g.name, g.source, g.decision, decidedBy, grantLifetime, requester)
				switch {
				case errors.Is(err, errRequesterNotListed) || errors.Is(err, errJudgedAdminSecret) || errors.Is(err, errProjectNotNamed):
					// The list dropped this requester while the grant was live, the secret
					// became an administrator's, which a person approves every release of, or
					// the credential no longer names the private project the secret is tagged
					// with: end the grant here as Values does, rather than leave it live and
					// unrevoked, and answer no reusable grant so Create goes on to ask for the
					// names afresh.
					if ended := m.endGrant(ctx, tx, match.grantID, err); !errors.Is(ended, ErrGrantNotLive) {
						return "", ended
					}
					return "", nil
				case errors.Is(err, ErrGrantNotLive):
					return "", nil
				case err != nil:
					return "", err
				}
				// A max-grant added or lowered under the grant's own lifetime since its request
				// was decided ends the grant for good at its next release (checkRelease): end it
				// here, as that release would, and answer no reusable grant. An ask that names no
				// lifetime takes a default the grant may only cover, shorter than the grant holds,
				// which passed Create's own max-grant check, which reads the asked lifetime alone.
				if limit, over := overMaxGrant(set, g.name, grantLifetime); over {
					if ended := m.endGrant(ctx, tx, match.grantID, fmt.Errorf("%w: %w: %s now allows grants of at most %s", ErrGrantNotLive, ErrGrantRequiresLifetime, g.name, limit)); !errors.Is(ended, ErrGrantNotLive) {
						return "", ended
					}
					return "", nil
				}
			}
			// The entry this name was granted under is not the one served now, its kind has lost
			// a host or a header it was granted under, or its secret's one-live-token tag has
			// changed since, any of which every release of the grant would end it for
			// (checkRelease): end it here, as that release would, and answer no reusable grant.
			var why error
			if set.Secrets[g.name].ProfileDigest != g.profileDigest {
				why = profileChanged(set, g.name, decidedBy)
			} else if lost := kindLost(set.ProxyRules(), g.name, g.kind); lost != nil {
				why = kindNarrowed(g.name, lost)
			} else if err := checkOneLiveTokenTag(ctx, tx, g.name, set.Secrets[g.name], decidedRevision); errors.Is(err, ErrGrantNotLive) {
				why = err
			} else if err != nil {
				return "", err
			}
			if why != nil {
				if ended := m.endGrant(ctx, tx, match.grantID, why); !errors.Is(ended, ErrGrantNotLive) {
					return "", ended
				}
				return "", nil
			}
		}
		return match.requestID, nil
	}
	return "", nil
}

// maxReuseReads bounds how often a request reads for its reuse (createDeciding): each read after
// the first follows a grant that appeared under its locks which its reuse could take, one of its
// names, lifetime, target and github_app field that an approval or another request wrote since its
// last read (for a successor, one that ends later than replaces), and the next read hands that
// grant back unless a check refuses it.
const maxReuseReads = 3

// rowQuerier is a querier that also reads one row, as the pool and a transaction both do.
type rowQuerier interface {
	querier
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// replacedGrantQuery reads $1, the grant a successor request replaces, where it is a live grant of
// enrollment $2's own: not revoked, not expired, and both its grants row and its request's naming
// $2, as reuseLookupQuery keeps a grant. It answers the grant's request, the lifetime that request
// asked for and whether the grant has no end, and no row for every other grant.
var replacedGrantQuery = `select r.id, r.lifetime_seconds, g.expires_at is null from grants g join requests r on r.id=g.request_id
	where g.id=$1 and g.enrollment_id=$2 and r.enrollment_id=$2 and g.revoked_at is null
	and coalesce(g.expires_at, 'infinity'::timestamptz) > clock_timestamp()`

// replacedGrant reads replaces as replacedGrantQuery does, answering its request's id and
// lifetime. It answers ErrReplacedGrantUnknown for an id that is no live grant of enrollmentID's
// own, a string no grant id can be among them, so each such grant is answered alike; and
// ErrReplacedGrantNeverEnds for one of the caller's own that lasts until its session ends, which no
// grant can end later than.
func replacedGrant(ctx context.Context, q rowQuerier, enrollmentID, replaces string) (string, *int, error) {
	if _, err := uuid.Parse(replaces); err != nil {
		return "", nil, ErrReplacedGrantUnknown
	}
	var requestID string
	var asked *int
	var endless bool
	err := q.QueryRow(ctx, replacedGrantQuery, replaces, enrollmentID).Scan(&requestID, &asked, &endless)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil, ErrReplacedGrantUnknown
	case err == nil && endless:
		return "", nil, ErrReplacedGrantNeverEnds
	}
	return requestID, asked, err
}

// checkReplaced refuses the successor request of sorted, target and lifetime that replaces a
// grant it may not replace: ErrReplacedGrantUnknown for no live grant of enrollmentID's own and
// ErrReplacedGrantNeverEnds for one with no end (replacedGrant), and record.ErrRequestInvalid for
// one whose request asked for other names, another target or another lifetime, since a successor
// carries on its grant and nothing else.
func checkReplaced(ctx context.Context, q rowQuerier, enrollmentID, replaces string, sorted []string, target record.Target, lifetime *int) error {
	requestID, asked, err := replacedGrant(ctx, q, enrollmentID, replaces)
	if err != nil {
		return err
	}
	granted, err := requestedSecrets(ctx, q, requestID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(granted))
	for _, g := range granted {
		names = append(names, g.name)
	}
	// requestedSecrets orders the names in the database's collation, and sorted is in Go's.
	slices.Sort(names)
	if !slices.Equal(names, sorted) || !sameTarget(granted, target) || !sameLifetime(asked, lifetime) {
		return fmt.Errorf("%w: replaces names grant %s, whose names, target or lifetime are not this request's", record.ErrRequestInvalid, replaces)
	}
	return nil
}

// lockForInsert begins the transaction Create writes a request in, fenced against set: its first
// read takes the policy head for share and holds it until the transaction ends, so the request
// decides and writes only under the committed head it captured its set from (beginFenced, fence;
// Create is exempt from the age bound alone). It then takes the request's locks: the names'
// (lockPendingNames), then the live enrollment's (lockLiveEnrollment). For a successor request it
// then reads, on that transaction alone, whether replaces is still a live grant of the caller's
// own (ErrReplacedGrantUnknown where it is not). For a request that can reuse a grant it then
// looks for a grant of the same session that the earlier reuse read missed, such as an approval
// while a profile check was running. It releases its locks before checking the candidate's chain.
func (m *Machine) lockForInsert(ctx context.Context, set *policy.Set, scope requestScope, sorted []string, lifetime *int, named bool, target record.Target, narrowing *GitHubAppNarrowing, replaces string, read []liveMatch) (*fencedTx, error) {
	tx, err := m.beginFenced(ctx, set, false)
	if err != nil {
		return nil, err
	}
	if fresh, err := m.lockedForInsert(ctx, tx, scope, sorted, lifetime, named, target, narrowing, replaces, read); err != nil || !fresh {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// lockedForInsert is lockForInsert's work on tx, reporting whether the request may be written
// under its locks. The names lock is the enrollment's and name's alone, so requests for other
// targets queue on it and write grants of those targets, which the reuse never takes
// (reuseUnder): it reads again only for a grant of its own target and github_app field.
func (m *Machine) lockedForInsert(ctx context.Context, tx pgx.Tx, scope requestScope, sorted []string, lifetime *int, named bool, target record.Target, narrowing *GitHubAppNarrowing, replaces string, read []liveMatch) (bool, error) {
	enrollmentID := scope.enrollmentID
	if err := lockPendingNames(ctx, tx, enrollmentID, sorted); err != nil {
		return false, err
	}
	if err := m.lockLiveEnrollment(ctx, tx, enrollmentID); err != nil {
		return false, err
	}
	if replaces != "" {
		if _, _, err := replacedGrant(ctx, tx, enrollmentID, replaces); err != nil {
			return false, err
		}
	}
	if scope.freshGrant {
		return true, nil
	}
	query, args := scope.grantLookup(lifetime, named, replaces)
	matches, err := matchingRequests(ctx, tx, query, sorted, args...)
	if err != nil {
		return false, err
	}
	for _, match := range matches {
		if slices.ContainsFunc(read, func(r liveMatch) bool { return r.grantID == match.grantID }) {
			continue
		}
		granted, err := requestedSecrets(ctx, tx, match.requestID)
		if err != nil {
			return false, err
		}
		if sameTarget(granted, target) && sameGitHubAppField(granted, narrowing) {
			return false, nil
		}
	}
	return true, nil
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
	err := m.Store.Pool.QueryRow(ctx, `select coalesce(bool_or(state = 'pending' and judge_until > now()), false)
		from requests where record_id=$1`, recordID).Scan(&held)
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

func (s Session) id() string {
	return cmp.Or(s.Enrollment, s.Request)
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
	Reason string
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
			when req.state = 'pending' and ` + requestBeforeDeadline + ` and req.judge_until > now() then 'held'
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

// pendingListFrom is the select list and the joins of both of PendingForApprover's statements and of
// a page's (pendingPageQuery), and pendingOfApprover the approver filter of the first two, which
// differ only in what they keep of the approver's records and in their order. The approver scan is
// credential_requests_page (store/migrations/0088_credential_requests_page.up.sql) in each: either of
// the first two reads every record of the approver and keeps those of the states it lists, and a
// page's stops at its size. Each row's state is recordStateSQL's, read once in a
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
// and both for the projects their credentials name (credentialColumnsOf("enr"), credentialColumnsOf("cur"),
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
var pendingListFrom = `select cr.id, cr.kind, cr.approver, cr.body, cr.created_at, coalesce(req.session_id, ''), coalesce(enr.session_id, ''),
		s.state, ` + recordDeadlineSQL + `, coalesce(cr.notify, ''), cr.dispatch_scopes, ` + credentialColumnsOf("enr") + `, ` + credentialColumnsOf("cur") + `
	from credential_requests cr
	left join requests req on req.record_id = cr.id
	left join enrollments enr on enr.id = cr.enrollment_id
	left join enrollments cur on cur.id = req.enrollment_id
	cross join lateral (select ` + recordStateSQL + ` as state offset 0) s
`

const pendingOfApprover = `	where (cr.approver = $1 or cr.approver = $2 or cr.approver = any($3::text[])) and `

// credentialColumnsOf is the one SQL text of the columns of the enrollment aliased alias that
// namedProjects and unmappedPersonPod read, in the order a scan into enrollmentRow's Kind,
// Operator, Subject, Issuer, Projects and Service takes them (credentialDest): the service is its
// login's (credentialServiceOf). Over a left join, a record no enrollment asked or held answers an
// empty kind, which names no project. pendingListFrom, rowFactsColumns, grantsForApproverQuery and
// hideFromSession select it.
func credentialColumnsOf(alias string) string {
	return `coalesce(` + alias + `.kind, ''), ` + alias + `.operator, ` + alias + `.subject, ` + alias + `.issuer, coalesce(` + alias + `.projects, '{}'), ` +
		credentialServiceOf(alias)
}

// credentialDest is where a scan of credentialColumnsOf puts each of its columns: e's Kind,
// Operator, Subject, Issuer, Projects and Service, in that order.
func (e *enrollmentRow) credentialDest() []any {
	return []any{&e.Kind, &e.Operator, &e.Subject, &e.Issuer, &e.Projects, &e.Service}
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
var pendingForApproverQuery = pendingListFrom + pendingOfApprover + `(
		cr.kind='agent_secret' and cr.id in (select r.record_id from requests r where r.state='pending' and (r.judge_until is null or r.judge_until <= now()))
		or cr.kind='launcher_credential' and not exists (
			select 1 from credential_request_events ev where ev.record_id=cr.id and ev.event in ('approved','denied','expired','cancelled'))
	) order by cr.created_at desc`

// pendingOrExpiredForApproverQuery is PendingForApprover's statement for a caller that asks for
// states, $4 for the pending records and $5 for the expired ones: the records of the approver
// recordStateSQL reads 'pending' while $4 holds, and those it reads 'expired' that have no row in
// credential_request_dismissals (migration 0033) while $5 holds. The pending rows come first and
// the expired ones after them, each newest first, so a caller that cuts the list into pages from
// the front never pushes a record a person can still decide off its first page to show records
// nobody can.
// TestPendingForApproverAvoidsSequentialScans holds the dismissal's NOT EXISTS to the table's
// primary key, as it holds the rest of this statement to pendingForApproverQuery's indexes.
var pendingOrExpiredForApproverQuery = pendingListFrom + pendingOfApprover + `(
		s.state = 'pending' and $4::boolean
		or s.state = 'expired' and $5::boolean and not exists (
			select 1 from credential_request_dismissals d where d.record_id = cr.id)
	) order by s.state = 'expired', cr.created_at desc`

// PendingForApprover lists the credential-request records — of either kind — that approver is
// asked to decide, and the states they are in: GET /v1/pending's exact contract, which Dispatch
// relays to each person's Inbox. Which records it lists is what states asks for: with no state,
// every record still pending by what is stored, newest first (pendingForApproverQuery); with
// states, the records a decision may still settle and the expired records nobody has dismissed,
// as states asks, the pending ones first (pendingOrExpiredForApproverQuery). Either way each row
// says whether it is pending or expired, and when its deadline is, by the one rule a decision
// refuses an expired record by (recordStateSQL), which ReadRecord and Dismiss read as well.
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
// parameter. The approver scan itself is credential_requests_page
// (store/migrations/0088_credential_requests_page.up.sql): with 300,000 historical rows and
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
// one line is the one it always wrote.
//
// Whether a row is hidden from the person is the policy's to say (whether projects are checked, and
// the project each secret is tagged with), so the list is read under the set at the committed head,
// and falls back to the live one rather than fail (shownSet): each decision, dismissal and revoke
// the list offers is held to the head itself.
func (m *Machine) PendingForApprover(ctx context.Context, approver string, states PendingStates) ([]PendingSummary, error) {
	login, set := record.CanonicalLogin(approver), m.shownSet(ctx)
	query, args := pendingForApproverQuery, []any{login, record.AnyoneApprover, m.groupApprovers(login, true)}
	byState := states != (PendingStates{})
	if byState {
		query, args = pendingOrExpiredForApproverQuery, append(args, states.Pending, states.Expired)
	}
	rows, err := m.Store.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out, reads, err := m.readPending(set, rows, login, !byState)
	if err != nil {
		return nil, err
	}
	return m.visiblePending(ctx, set, approver, out, reads)
}

// pendingSeen is what each row's listing reads beside it: for an agent-secret row the credential
// projects and reason the person rule (maySeeRecord) reads, and the person the record names as
// responsible (notify); and for every row whether it waits on the reader only as one of its
// approvers. It is kept beside the rows and read only once they are closed, so no call to Dispatch
// holds the pooled connection the read does.
type pendingSeen struct {
	sessionProjects []string
	reason          string
	notify          string
	// approverRow is a row that waits on the reader only as one of its approvers (approverRow):
	// every agent-secret row, and every service's machine login.
	approverRow bool
}

// readPending reads and closes rows, each pendingListFrom's columns and then beside's. It leaves out
// a record whose signed request does not verify here, and logs an expired one only with logExpired
// (PendingForApprover says why).
func (m *Machine) readPending(set *policy.Set, rows pgx.Rows, login string, logExpired bool, beside ...any) ([]PendingSummary, []pendingSeen, error) {
	defer rows.Close()
	var out []PendingSummary
	var reads []pendingSeen
	for rows.Next() {
		var id, kind, approverOf, canonical, requestSession, enrollmentSession, state, notify string
		var createdAt, expiresAt time.Time
		var dispatchScopes *[]string
		var asked, current enrollmentRow
		if err := rows.Scan(slices.Concat([]any{&id, &kind, &approverOf, &canonical, &createdAt, &requestSession, &enrollmentSession, &state, &expiresAt, &notify, &dispatchScopes},
			asked.credentialDest(), current.credentialDest(), beside)...); err != nil {
			return nil, nil, err
		}
		m.readRoster(set, &asked, &current)
		identifiers, reason, service, err := m.requestedIdentifiers(canonical, createdAt)
		if err != nil {
			if logExpired || state != "expired" {
				m.leaveOut(id, kind, expiresAt, err)
			}
			continue
		}
		out = append(out, PendingSummary{
			RecordID: id, Kind: kind, Identifiers: identifiers, RequestedAt: createdAt,
			Session: Session{Request: requestSession, Enrollment: enrollmentSession},
			State:   state, ExpiresAt: expiresAt, DispatchScopes: dispatchScopes, Reason: reason,
		})
		reads = append(reads, pendingSeen{sessionProjects: m.credentialsProjects(set, asked, current), reason: reason, notify: notify, approverRow: approverRow(kind, approverOf, login, service == "")})
	}
	return out, reads, rows.Err()
}

// visiblePending is the rows of out that approver may see, each read with what readPending kept
// beside it.
func (m *Machine) visiblePending(ctx context.Context, set *policy.Set, approver string, out []PendingSummary, reads []pendingSeen) ([]PendingSummary, error) {
	login := record.CanonicalLogin(approver)
	ctx = projectaccess.AsOfNow(ctx)
	for i, p := range out {
		ctx = m.expectRow(ctx, set, login, p.Identifiers, reads[i].sessionProjects, reads[i].reason)
		ctx = projectaccess.Expect(ctx, reads[i].notify)
	}
	// Every agent-secret row here waits on the reader as one of its approvers: by their own login,
	// record.AnyoneApprover or a group; and so does every service's machine login an older broker
	// opened, which waits on record.AnyoneApprover or on a person it named, and is no person's own.
	// A person Dispatch calls a restricted member is no approver of either, so their list holds none
	// of those rows; and while Dispatch cannot say, it holds none either, failing closed for this
	// read alone (listApprovesSecrets). The member kind is asked once the rows are closed, and only
	// when the list holds such a row, so a list of the reader's own machine logins asks Dispatch
	// nothing.
	approves := true
	if slices.ContainsFunc(reads, func(s pendingSeen) bool { return s.approverRow }) {
		approves = m.listApprovesSecrets(ctx, set, login, "pending")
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
	// list. Those rows are read one after another, beside the reader's own. A list whose caller
	// went away (an Inbox tab or a page closed) is read by nobody, so the rows it leaves off then
	// are neither counted nor logged: its clocks did not run out. Every question the list's rows
	// ask is asked once for the list, on the clock of the reader's own rows, and the list asks
	// Dispatch at most MaySeeAtOnce questions at a time (withAccessMemo), so a project many rows
	// name, an issue key a stored reason names among them, costs the list one read. The list reads
	// at most listRowsAtOnce rows at once, and a row whose read panics is left off and logged as
	// one Dispatch did not answer for (readRow).
	own, cancelOwn := m.ownRowsClock(ctx)
	defer cancelOwn()
	fallback, cancel := m.clock().WithTimeout(own, listFallbackBound)
	defer cancel()
	insteadOf := func(i int) string {
		if notify := reads[i].notify; notify != "" && notify != login {
			return notify
		}
		return ""
	}
	verdicts := make([]rowVerdict, len(out))
	var judging errgroup.Group
	judging.SetLimit(listRowsAtOnce)
	judging.Go(func() error {
		for i, p := range out {
			if notify := insteadOf(i); p.Kind == record.KindAgentSecret && notify != "" {
				m.readListRow("pending", p.RecordID, &verdicts[i], func() (bool, error) {
					return m.listedInStead(fallback, set, p, approver, notify, reads[i].sessionProjects, reads[i].reason)
				})
			}
		}
		return nil
	})
	for i, p := range out {
		if p.Kind == record.KindAgentSecret && insteadOf(i) == "" {
			m.readOwnRow(&judging, &verdicts[i], "pending", p.RecordID, func() (bool, error) {
				return m.maySeeRecord(own, set, approver, p.Identifiers, reads[i].sessionProjects, reads[i].reason)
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
		case err != nil && instead && fallback.Err() != nil:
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
		m.logFallbackCut(login, cut, fallback.Err())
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
// before it and for the stored answers after it (listStoredBound), which get less than their second
// there, and Dispatch's last second for the answer's way back, and holds the densest stored
// reason, 80 projects, six times over at 100 ms an answer (MaySeeAtOnce). A row
// whose reads have not answered when it runs out is left off and logged (logRowUnanswered); a row
// whose projects the list or the client had already answered is still listed.
const listOwnRowsBound = 3 * time.Second

// listStoredBound is how much longer than listOwnRowsBound the reads of the stored answers may run, all of
// them together, that decide the rows where Dispatch did not answer. A row that they leave open is left
// off like one without an answer, so a slow database costs the list this time and not as much for each row.
const listStoredBound = time.Second

// ownRowsClock is ctx for the reads of a list's own rows: for listOwnRowsBound they ask Dispatch, each
// question once (withAccessMemo), and until listStoredBound later they read the stored answers where
// Dispatch did not answer, each for a second of the same clock at most (projectaccess.KeptWithin). A
// context that is on such a clock keeps it.
func (m *Machine) ownRowsClock(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, on := ctx.Value(accessMemoKey{}).(*accessMemo); on {
		return ctx, func() {}
	}
	whole, cancelWhole := m.clock().WithTimeout(ctx, listOwnRowsBound+listStoredBound)
	own, cancel := m.clock().WithTimeout(whole, listOwnRowsBound)
	return withAccessMemo(projectaccess.KeptWithin(m.clock(), own, whole)), func() { cancel(); cancelWhole() }
}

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
func (m *Machine) listedInStead(fallback context.Context, set *policy.Set, p PendingSummary, reader, notify string, sessionProjects []string, reason string) (bool, error) {
	if err := fallback.Err(); err != nil {
		return false, err
	}
	mine, err := m.maySeeRecord(fallback, set, reader, p.Identifiers, sessionProjects, reason)
	if err != nil || !mine {
		return false, err
	}
	theirs, err := m.maySeeRecord(fallback, set, notify, p.Identifiers, sessionProjects, reason)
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
// person's own (approverRow), so each comes only from an object that verified.
func (m *Machine) requestedIdentifiers(canonical string, createdAt time.Time) (identifiers []string, reason, service string, _ error) {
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
// requestedIdentifiers, ReadRecord and RecordScope read through it.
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
// it says. Each call first forgets the records past that time, which bounds what is kept by the
// records left out within one pending window and the retention after it.
func (m *Machine) leaveOut(id, kind string, expires time.Time, reason error) {
	now := time.Now()
	keep := now.Add(leftOutRetention)
	if expires.After(keep) {
		keep = expires
	}
	m.leftOutMu.Lock()
	for logged, until := range m.leftOut {
		if now.After(until) {
			delete(m.leftOut, logged)
		}
	}
	_, logged := m.leftOut[id]
	if m.leftOut == nil {
		m.leftOut = map[string]time.Time{}
	}
	m.leftOut[id] = keep
	m.leftOutMu.Unlock()
	if !logged {
		m.logger().Warn(PendingLeftOutMessage, "record_id", id, "kind", kind, "reason", reason)
	}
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
	Profiles []RecordProfile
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
	return m.readRecord(ctx, m.shownSet(ctx), recordID, nil)
}

// readRecord is ReadRecord under set, and, where shown is not nil, ReadRecordFor: its one statement reads,
// beside the record, everything the person rule reads of it, the very column list readRowFacts
// reads under recordKey for HideUnseen (rowFactsColumns), and hands those facts to shown before
// anything else of the record is read or verified. An error shown answers is readRecord's; the
// projects it answers are the record's SecretProjects, in the order its request names its secrets.
func (m *Machine) readRecord(ctx context.Context, set *policy.Set, recordID string, shown func(rowFacts) ([]SecretProject, error)) (RecordDetail, error) {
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
	facts := read.done(m, set)
	kind, approver, sessionProjects := facts.kind, deref(facts.approver), facts.sessionProjects
	var secrets []SecretProject
	if shown != nil {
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
	body, obj, err := m.verifiedRequest(canonical, createdAt)
	if err != nil {
		return RecordDetail{}, err
	}
	agentSecret := kind == record.KindAgentSecret
	var enr *record.Enrollment
	var profiles []RecordProfile
	if agentSecret {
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

// RecordScope reads a record's scope without asking Dispatch, capturing one set, the one at the
// committed head (shownSet), for its effective lifetime and every requested name's scope, and
// answers that set and the record's
// ScopeDigest ("" for a record of another kind than an agent secret's): the digest the judge must
// read before its model call and give back with either an approval or a denial, and the set it
// builds its model input from, so both come from the same read.
func (m *Machine) RecordScope(ctx context.Context, recordID string) (*policy.Set, string, error) {
	var canonical, kind string
	var createdAt time.Time
	if err := m.Store.Pool.QueryRow(ctx, `select body, kind, created_at from credential_requests where id=$1`, recordID).
		Scan(&canonical, &kind, &createdAt); err != nil {
		return nil, "", err
	}
	body, obj, err := m.verifiedRequest(canonical, createdAt)
	if err != nil {
		return nil, "", err
	}
	set := m.shownSet(ctx)
	if kind != record.KindAgentSecret {
		return set, "", nil
	}
	identifiers := make([]string, len(obj.Details))
	for i, d := range obj.Details {
		identifiers[i] = d.Identifier
	}
	return set, ScopeDigest(set, recordID, identifiers, body.LifetimeSeconds), nil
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

// ApproverGrant is one live grant on a person's grant list (GrantsForApprover).
// Granted is policy.Automatic for a grant the policy gave the session without asking, which has no
// RecordID and an empty Approver, and policy.Approval for an approved grant, whose RecordID is the
// record the approval rests on. Approver names the person or group whose approval it rests on,
// or record.AnyoneApprover for a shared secret the judge approved. The session's operator can list
// a grant someone else approved. ExpiresAt is nil for a grant that lasts until its session ends.
//
// Approver and DecidedBy are different facts. The model judge acts for the record's approver under
// the key's policy (decider.grantApprover), so a judged grant names that person or group as
// Approver, or record.AnyoneApprover for a shared secret. DecidedBy names who actually decided the
// request (requests.decided_by): the person who approved it or record.JudgeActor for the judge.
// It is empty for an automatic grant, which nobody decided. An anyone-approved grant appears on
// this list only through a current-session relationship, not through its approver.
type ApproverGrant struct {
	GrantID    string
	Granted    string
	RecordID   *string
	Enrollment record.Enrollment
	Names      []string
	Approver   string
	DecidedBy  string
	ExpiresAt  *time.Time
	CreatedAt  time.Time
}

// grantsForApproverQuery is GrantsForApprover's statement: the live grants whose approver is $1,
// the canonical login, or one of $2, the group approvers whose last good read lists it
// (groupApprovers), and the live grants of the sessions whose enrollment records $1 as its
// operator. A grant's approver and its enrollment's operator are not keyed together by any index
// of grants, so it reads the broker's live grants rather than all of grants. Its expiry test is
// the plain-column form, which grants_live_expiry (migration 0057) serves as two ranges; an
// enrollment-keyed read writes grantUnexpiredIndexed instead, so it can never match that
// broker-wide index. The operator an enrollment records is not always the person it acts for now
// (operatorOf), so GrantsForApprover drops each row this selects by that record alone.
var grantsForApproverQuery = `select g.id, r.record_id, e.kind, e.runtime_id, coalesce(e.operator,''), e.slot, coalesce(g.approver,''), coalesce(r.decided_by,''), g.expires_at, g.created_at,
		coalesce((select array_agg(rs.name order by rs.name) from request_secrets rs where rs.request_id=r.id and rs.decision<>'deny'), '{}'),
		coalesce(e.projects, '{}'), e.subject, e.issuer, ` + credentialServiceOf("e") + `, r.reason, ` + credentialColumnsOf("enr") + `
		from grants g
		join requests r on r.id=g.request_id
		join enrollments e on e.id=g.enrollment_id
		left join credential_requests cr on cr.id=r.record_id
		left join enrollments enr on enr.id=cr.enrollment_id
		where g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		and (g.approver=$1 or e.operator=$1 or g.approver = any($2::text[]))
		order by g.created_at desc`

// GrantsForApprover lists live grants, neither revoked nor expired, newest first, through three
// relationships: the recorded approver is approver's canonical login; it is a group whose last
// good read lists that login, however old (groupApprovers); or the holding session acts for that
// person now (operatorOf). A person or the model judge can have decided a personal or group
// approval: the judge acts for the record's approver under the key's policy, and the grant records
// that approver rather than the judge (decider.grantApprover).
//
// It lists no other grant. A grant whose recorded approver is anyone or another person appears
// only through a current-session relationship. An automatic grant of a session that acts for nobody
// appears on no person's list, including a service pod and a person's pod that acts for nobody now
// (unmappedPersonPod: BROKER_POD_OPERATORS no longer maps it to the person its login carried, or
// its role namespace's roster group no longer admits them). The session still holds it. The
// statement finds such a pod by its recorded operator, but the loop drops its grants unless the
// person or one of their groups is the recorded approver. Revocation by id is a separate rule
// (RevokeByApprover). An empty login and record.AnyoneApprover list nothing.
//
// A person Dispatch calls a restricted member gets only the grants of sessions that act for them
// now, not grants selected through their approval or a group. While Dispatch cannot say what
// kind of member they are, the read likewise lists only their current sessions' grants
// (listApprovesSecrets).
//
// A grant is listed to its named approver and current operator whatever project it touches
// (namedOnGrant): they must still find it to end it after leaving a project its session names.
// A group member not named in either way must pass maySeeRecord, which hides a private project's
// grant from a person outside it and reads both the holding credential and the credential that
// asked (credentialsProjects). These visibility reads run after the database rows are closed.
// Each grant joins the enrollment its own enrollment_id names, so a grant that followed its
// session to another box is listed once, naming the box the session runs on now. It is read under
// the set at the committed head, as PendingForApprover is.
func (m *Machine) GrantsForApprover(ctx context.Context, approver string) ([]ApproverGrant, error) {
	login := record.CanonicalLogin(approver)
	if login == "" || login == record.AnyoneApprover {
		return nil, nil
	}
	set := m.shownSet(ctx)
	groups := m.groupApprovers(login, false)
	rows, err := m.Store.Pool.Query(ctx, grantsForApproverQuery, login, groups)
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
		// enrollment's record). It can stay on this list only through its approver: login itself
		// or a group listing login.
		notOwn bool
	}
	var reads []seen
	for rows.Next() {
		var g ApproverGrant
		var s seen
		var current, asked enrollmentRow
		if err := rows.Scan(slices.Concat([]any{&g.GrantID, &g.RecordID, &g.Enrollment.Kind, &g.Enrollment.RuntimeID, &g.Enrollment.Operator, &g.Enrollment.Slot, &g.Approver, &g.DecidedBy, &g.ExpiresAt, &g.CreatedAt, &g.Names,
			&current.Projects, &current.Subject, &current.Issuer, &current.Service, &s.reason}, asked.credentialDest())...); err != nil {
			return nil, err
		}
		current.Kind = g.Enrollment.Kind
		if g.Enrollment.Operator != "" {
			current.Operator = &g.Enrollment.Operator
		}
		m.readRoster(set, &asked, &current)
		s.operator = m.operatorOf(set, current)
		s.notOwn = record.CanonicalLogin(deref(s.operator)) != login
		// The statement selected this row by the enrollment's recorded operator alone where login
		// neither approved it nor holds it through a group: a person's pod that acts for no one now
		// (operatorOf: BROKER_POD_OPERATORS no longer maps it to login, or its role namespace's
		// roster group no longer admits login), so the grant is not login's.
		// The g.Enrollment.Operator == login test keeps this drop to that one row. Every other row
		// is the statement's to answer, so a statement that selects too much fails the grant-list
		// relationship test rather than this loop hiding it.
		if s.notOwn && g.Enrollment.Operator == login && g.Approver != login && !slices.Contains(groups, g.Approver) {
			continue
		}
		s.sessionProjects = m.credentialsProjects(set, asked, current)
		// The row names the operator the revoke decides by (operatorOf), not the enrollment's
		// record: a person's pod that acts for no person now (BROKER_POD_OPERATORS no longer maps
		// it, or its role namespace's roster group no longer admits its person) names none, so the
		// page offers Revoke only where the broker would take it.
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
	ctx = projectaccess.AsOfNow(ctx)
	for i, g := range out {
		ctx = m.expectRow(ctx, set, login, g.Names, reads[i].sessionProjects, reads[i].reason)
	}
	// A person Dispatch calls a restricted member lists no grant of a session that does not act for
	// them, and nor does a person Dispatch could not answer for (listApprovesSecrets), asked once
	// the rows are closed and only when the list holds such a grant.
	approves := true
	if slices.ContainsFunc(reads, func(s seen) bool { return s.notOwn }) {
		approves = m.listApprovesSecrets(ctx, set, login, "grants")
	}
	// A private project's grant is left off the list of everyone outside the project but its
	// approver and its operator (operatorOf: none for a person's pod that acts for no person now),
	// read once the rows are closed so no call to Dispatch holds the pooled connection
	// (maySeeRecord). The grants are read at once, listRowsAtOnce at a time, within the list's
	// clock (listOwnRowsBound), as PendingForApprover's own rows are: a grant Dispatch cannot
	// answer for, or has not answered for when the clock runs out, is left off alone and logged,
	// and one left off because the caller went away is not logged. Each question is asked once
	// for the list, on that clock, and the list asks Dispatch at most MaySeeAtOnce questions at a
	// time (withAccessMemo), as PendingForApprover's are. A grant whose read panics is left off
	// and logged as one Dispatch did not answer for (readRow).
	own, cancelOwn := m.ownRowsClock(ctx)
	defer cancelOwn()
	verdicts := make([]rowVerdict, len(out))
	var judging errgroup.Group
	judging.SetLimit(listRowsAtOnce)
	for i, g := range out {
		if reads[i].notOwn && !approves {
			continue
		}
		if named, _ := namedOnGrant(login, &g.Approver, reads[i].operator); named {
			verdicts[i].listed = true
			continue
		}
		m.readOwnRow(&judging, &verdicts[i], "grants", g.GrantID, func() (bool, error) {
			return m.maySeeRecord(own, set, login, g.Names, reads[i].sessionProjects, reads[i].reason)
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
