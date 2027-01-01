package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefusedMessage is the line Current writes, at ERROR, when a secret under the prefix becomes one
// the policy refuses to serve, or is refused for another reason than before: name (the secret's
// whole name in the store, or "profile:" and a profile's name for a profile the policy refuses),
// reason (one of the Reason* values), owner (Refusal.Owner: its owner tag, "" for
// ReasonOwnerTagMissing and ReasonOwnerTagMalformed), first_load (true on every line of the pod's
// first load, which writes one for each secret it refuses, false after it), on a change of
// reason, was (the reason before), and, for a refusal that carries one, detail (Refusal.Detail). A
// load or a reread that refuses a secret for the reason the live policy already held writes
// nothing: the line is the record of when the state changed, and broker_unservable_secrets
// (NewUnservableSecrets) is what holds the standing state. The operate guide documents the line's
// text, so the text changes only with that guide. No alert this repository describes reads this
// line: the guide's alert on a secret the broker cannot serve ("What to alert on") reads that
// gauge.
const RefusedMessage = "agent secret policy refused"

// ProfilesAppliedMessage is the line Current writes, at INFO, once, at its first publish: served
// and refused, the counts of the profiles file's entries it serves and refuses, and file_digest,
// the SHA-256 of the file's bytes as the boot read it ("" with no profiles file). Each refused
// profile also writes RefusedMessage, named "profile:" and its name. A reader of a pod's log then
// tells a boot that refused no profile from one that read no file, or never started. The operate
// guide documents its text, and the production check reads it.
const ProfilesAppliedMessage = "broker: profiles applied"

// ProxyKindRedundantMessage is the line Current writes, at WARN, once for each full load, for
// each profile it serves whose proxy string (Profile.ProxyKind) names the kind its source's proxy
// tag names too: profile, source and kind. The profile is served behind that kind; the string says
// nothing the tag does not, so the file can drop it, and the line stands out until it does. It goes
// with the proxy string, once every source a profile names carries its own proxy tag.
const ProxyKindRedundantMessage = "profile's proxy string names its source's proxy kind; drop the string"

// ServableMessage is the line Current writes, at INFO, when a secret the live policy refused is
// refused no longer: name, reason (the reason it had) and owner as its refusal last held them,
// and now, which is servable when the policy serves it, pending when it waits for its value
// (PendingMessage) and absent when the store no longer holds it (deleted, or scheduled for
// deletion). The operate guide documents its text, so the text changes only with that guide. No
// alert this repository describes reads this line.
const ServableMessage = "agent secret policy no longer refused"

// PendingMessage is the line Current writes, at INFO, when a secret starts waiting for its value
// (ReasonPendingValue): name, reason, owner and first_load, as RefusedMessage carries them. The
// operate guide documents its text, so the text changes only with that guide. No alert this
// repository describes reads this line, and a secret waiting for its value is no refusal, so
// broker_unservable_secrets holds no series for it.
const PendingMessage = "agent secret policy waiting for a value"

// PendingValueWindow is how long after its creation a secret `agent-secrets secret create` made
// before its value (secretstore.Listing.Unfilled) is waiting for one (ReasonPendingValue) rather than
// refused (ReasonNoCurrentValue). It is also the create's value deadline: a create with nothing of
// the entry typed by then ends its read and discards the secret, so no secret is pending that its
// create has given up on. A create whose entry is under way at the deadline reads on until the
// entry ends - at Enter, or at a signal that ends the process, such as a hang-up, or Ctrl-C typed
// outside a paste where it still sends SIGINT - and discards the secret only then, so the broker
// may refuse it no-current-value before the create deletes it.
const PendingValueWindow = 10 * time.Minute

// pendingAt is the one statement of the window: whether a secret the store created at created,
// made before its value, still waits for it at now. A secret whose creation time the store did
// not name waits for nothing. Load and LoadOne weigh it at the loader's clock (Loader.clock), and
// Current.PendingValue at Current's, which NewCurrent makes the loader's, so the load, the reread
// and the PENDING_VALUE answer read one clock.
func pendingAt(created, now time.Time) bool {
	return !created.IsZero() && now.Sub(created) < PendingValueWindow
}

// LoadFailedMessage is written, at ERROR, by the reload NewCurrent runs every interval, on the
// first reload of a run that fails while its context is live; the previous policy stays in force,
// and the reloads of the run after it write nothing until one loads again (LoadRecoveredMessage).
// requests writes it too, with the name, for each requested name whose reread failed while the
// request's context was live. The operate guide documents its text, so the text changes only with
// that guide. No metric tells a failed load from one that loaded (broker_policy_store_reads_total
// counts each store call, a failed one too), and no alert this repository describes reads this
// line: a failed load is read in the log.
const LoadFailedMessage = "agent secret policy load failed; previous policy kept"

// LoadRecoveredMessage is written, at INFO, by the reload NewCurrent runs, on the first reload
// that succeeds after a run of failed reloads that wrote LoadFailedMessage. The operate guide
// documents its text, so the text changes only with that guide, and no alert this repository
// describes reads this line.
const LoadRecoveredMessage = "agent secret policy load succeeded again"

// HeadMovedMessage is the line the reload NewCurrent runs writes, at INFO, with the error, in
// place of LoadFailedMessage, for a reload whose commit was refused because the policy head moved
// while the load ran (policyrev.ErrHeadMoved): the previous policy stays in force, and the line
// neither starts nor ends a run of failed reloads.
const HeadMovedMessage = "broker: policy head moved during load"

// PolicyRevisionMessage is the line Current writes, at INFO, when it publishes a set of a
// committed revision other than the one it published before, its first among them: identity, the
// set's head identity (HeadIdentity) as its RFC 8785 text, the object `broker policy-head` prints.
const PolicyRevisionMessage = "broker: policy revision"

// ValueReadFailedMessage is the line Current writes, at WARN, when it reads a type secret's stored
// value to decode it (ReasonValueMalformed) and the read fails while that secret's reads had not
// been failing: name (the secret's whole name in the store), version (the version of the value it
// read, secretstore.Listing.Version) and error (the store's error, which names the call and the class
// of the failure, such as AccessDeniedException, PermissionDenied or a deadline, and never a byte
// of the value). A read whose value is not text (secretstore.ErrValueNotText) is no failed read but
// the decoder's case, ReasonValueMalformed. A failed read decodes nothing and keeps a
// value-malformed refusal of the version it read, but a failed read of a version listed since
// that refusal ends it, the secret servable again until a read decodes the new version. Each load
// after a failed read reads the value again and writes nothing more until a read succeeds
// (ValueReadRecoveredMessage), so a failure of any length is two lines.
const ValueReadFailedMessage = "agent secret value read failed; its state kept"

// ValueReadRecoveredMessage is the line Current writes, at INFO, when a read of a type secret's
// value succeeds after a run of failed reads that wrote ValueReadFailedMessage: name and version,
// as that line names them.
const ValueReadRecoveredMessage = "agent secret value read succeeded again"

// Why a secret under the prefix is refused, as its Refusal's Reason and its RefusedMessage line's
// reason.
const (
	// ReasonNameMalformed: the name under the prefix gives back no name a session can ask for
	// (SlugToName): it is neither an uppercase name's slug, lowercase letters, digits and single
	// hyphens starting with a letter, nor a dotted name's labels joined by underscores. Or the
	// name is uppercase, a stored secret's or a profile's of the profiles file, in a deployment
	// that has turned the uppercase names off (Configuration.UppercaseNamesOff).
	ReasonNameMalformed = "name-malformed"
	// ReasonNameDuplicated: more than one secret of the store holds the name
	// (secretstore.Listing.Duplicates), as two active items of one title can in a 1Password vault,
	// so no one of them is the secret a session asks for. It is refused before any tag is weighed,
	// and its detail names each secret's source, so the owner can archive all but one.
	ReasonNameDuplicated = "name-duplicated"
	// ReasonOwnerTagMissing: the secret has no owner tag.
	ReasonOwnerTagMissing = "owner-tag-missing"
	// ReasonOwnerTagMalformed: the owner tag is not shared, a lowercase email, a group as
	// group:<lowercase email>, or a registered service.
	ReasonOwnerTagMalformed = "owner-tag-malformed"
	// ReasonNamespaceOwnerMismatch: the secret's dotted name is in a person's namespace, one the
	// profiles file does not declare (Profiles.Namespaces), and its owner is a person whose email's
	// local part is not that namespace, as github.bob owned by alice@example.com is. A profile's
	// owner is its source's, so github.bob.read-all, a profile of an App alice@example.com owns, is
	// refused too (namespaceFault). Its detail names the namespace and the owner.
	ReasonNamespaceOwnerMismatch = "namespace-owner-mismatch"
	// ReasonNamespaceUndeclared: the secret's dotted name is in a namespace the profiles file does
	// not declare, and its owner is no person: shared, a registered service or a group. Such a
	// namespace is a person's, and a secret no person owns is in a namespace of the deployment's
	// own only where the file declares it (namespaceFault). Its detail names the namespace and
	// the owner.
	ReasonNamespaceUndeclared = "namespace-undeclared"
	// ReasonTierTagMissing: the secret has no tier tag.
	ReasonTierTagMissing = "tier-tag-missing"
	// ReasonTierTagMalformed: the tier tag is not agent or human.
	ReasonTierTagMalformed = "tier-tag-malformed"
	// ReasonServiceOwnerHumanTier: a service owns a human-tier secret, which nobody could approve.
	ReasonServiceOwnerHumanTier = "service-owner-human-tier"
	// ReasonNotOnAgentSecretsKey: the secret is encrypted with a key other than the agent-secrets
	// key, the AWS-managed key included.
	ReasonNotOnAgentSecretsKey = "not-on-agent-secrets-key"
	// ReasonNoCurrentValue: no version of the secret carries the AWSCURRENT staging label, the one
	// GetSecretValue reads: it was created without a value, or its only versions are pending or
	// previous. A grant of it would release nothing, so it is refused before anyone approves it.
	// Checked after every other reason, which each name something its owner must fix before a
	// value would make it servable.
	ReasonNoCurrentValue = "no-current-value"
	// ReasonPendingValue: a secret `agent-secrets secret create` made before its value
	// (secretstore.Listing.Unfilled: the create label and no version) that the store created less than
	// PendingValueWindow ago, still waiting for that value. It is no refusal: the secret is in
	// Set.Pending, not Set.Refused, so it is in no broker_unservable_secrets series, and Current
	// writes PendingMessage for it, once. A request for it is refused ErrPendingValue. Once the
	// window has passed, a secret still without a value is refused ReasonNoCurrentValue.
	ReasonPendingValue = "pending-value"
	// ReasonTypeUnknown: the type tag names no type this broker can mint (ValidType).
	ReasonTypeUnknown = "type-unknown"
	// ReasonMaxGrantMalformed: max-grant is not a Go duration of at least one second
	// (ParseMaxGrant).
	ReasonMaxGrantMalformed = "max-grant-malformed"
	// ReasonGitHubOwnersMissing: a secret released as GitHub installation tokens
	// (ServesGitHubTokens) has no github-owners tag, or one that names no account
	// (ParseGitHubOwners). A public App can be installed on any account, so the broker hands over
	// tokens only for the accounts the deployment lists.
	ReasonGitHubOwnersMissing = "github-owners-missing"
	// ReasonGitHubOwnersMalformed: such a secret's github-owners tag holds a comma, its logins being
	// separated by spaces, or an entry that is not a GitHub login (ParseGitHubOwners).
	ReasonGitHubOwnersMalformed = "github-owners-malformed"
	// ReasonDefaultGrantMalformed: default-grant is set to anything but "session".
	ReasonDefaultGrantMalformed = "default-grant-malformed"
	// ReasonRequestersMalformed: the requesters tag holds a comma, names nobody, names a person
	// by anything but their lowercase sign-in email, or names a service the deployment does not
	// register (ParseRequesters).
	ReasonRequestersMalformed    = "requesters-malformed"
	ReasonRequesterRoleMalformed = "requester-role-malformed"
	ReasonRequesterRoleSource    = "requester-role-source"
	// ReasonMaxGrantRequired: an admin secret, a google-service-account one, a google-session one
	// or an anthropic-federation one sets no max-grant, or one longer than an hour (TagRules).
	// Each releases a credential whose grant is reviewed while it is live, so it lasts an hour at
	// most.
	ReasonMaxGrantRequired = "max-grant-required"
	// ReasonRequestersNotOwner: a google-service-account or anthropic-federation secret whose
	// requesters are not its owner, once — for a person owner, no list, no entry naming the owner,
	// more than one person, a person who is not the owner, or a group; for a group owner, no list,
	// another group, more than one group, or a person — or which lists a service at agent tier,
	// where no person approves the pod that asks (TagRules). A human-tier secret may list
	// registered services beside its owner, unless the deployment binds it to a dev-<name>
	// account, whose token is that one person's.
	ReasonRequestersNotOwner = "requesters-not-owner"
	// ReasonAdminMalformed: the admin tag is set to anything but "true" (TagAdmin), the empty
	// string included. A tag whose value says nothing is a mistake, not a secret that is no
	// administrator's.
	ReasonAdminMalformed = "admin-malformed"
	// ReasonAdminTier: an admin secret is agent tier (TagRules). An administrator's credential is
	// released only by a person's approval, which agent tier never asks for.
	ReasonAdminTier = "admin-tier"
	// ReasonAdminRequesters: an admin secret carries no requesters tag (TagRules). Who may ask for
	// an administrator's credential is named, never left to owner and tier alone.
	ReasonAdminRequesters = "admin-requesters"
	// ReasonTypeHumanTier: a secret of a type the broker serves at human tier alone,
	// anthropic-federation, is agent tier (TagRules). Its token can be an organization
	// administrator's, which a person approves each release of.
	ReasonTypeHumanTier = "type-human-tier"
	// ReasonTypeAgentTier: a google-session secret is not agent tier (TagRules).
	ReasonTypeAgentTier = "type-agent-tier"
	// ReasonJudgeOutOfRange: the judge tag is not a whole number of seconds from 1 to
	// MaxJudgeSeconds (ParseJudge): above the 900 seconds the model judge may grant, 0, signed,
	// with a unit, or no number at all. A tag the broker cannot read as such a bound names no
	// judge it could hold a grant to, so the key goes to nobody rather than to a judge with no
	// bound or to a person its owner did not choose.
	ReasonJudgeOutOfRange = "judge-out-of-range"
	// ReasonGuidanceTooLong: the guidance tag is longer than MaxGuidanceRunes (TagRules). The
	// judge shows a key's guidance whole to its model, and a cut instruction is not its owner's.
	ReasonGuidanceTooLong = "guidance-too-long"
	// ReasonScopesMalformed: the scopes tag holds a comma, names no scope, names one twice, or
	// holds an entry that is no scope name — a whole https://www.googleapis.com/auth/… URL
	// included (ParseScopes).
	ReasonScopesMalformed = "scopes-malformed"
	// ReasonScopesType: a secret carries a scopes tag and is neither a google-service-account one
	// nor a google-login one a person owns (TagRules). No minter reads the tag there, so it would
	// narrow nothing while saying it had.
	ReasonScopesType = "scopes-type"
	// ReasonOneLiveTokenMalformed is a one-live-token tag with a value other than "true".
	ReasonOneLiveTokenMalformed = "one-live-token-malformed"
	// ReasonOneLiveTokenType is a one-live-token tag on a type other than google-service-account.
	ReasonOneLiveTokenType = "one-live-token-type"
	// ReasonOneLiveTokenTier is a one-live-token secret without human approval.
	ReasonOneLiveTokenTier = "one-live-token-tier"
	// ReasonOneLiveTokenBinding is a one-live-token secret with no configured account.
	ReasonOneLiveTokenBinding = "one-live-token-binding"
	// ReasonOneLiveTokenProxy is a one-live-token secret or profile served behind the proxy.
	ReasonOneLiveTokenProxy = "one-live-token-proxy"
	// ReasonOneLiveTokenAccount is an untagged secret bound to an account with a one-live-token secret.
	ReasonOneLiveTokenAccount = "one-live-token-account"
	// ReasonOneLiveTokenMintSource is a name whose BROKER_SERVICE_ACCOUNT_MINT_SOURCES entry names,
	// as its minting source, an account a one-live-token secret is bound to: each release of the
	// name would mint a token of that account outside the one-token limit
	// (OneLiveTokenMintSourceFaults).
	ReasonOneLiveTokenMintSource = "one-live-token-mint-source"
	// ReasonProjectMalformed: the dispatch-project tag is not one Dispatch project key
	// (ParseProject): another case, white space, an empty value or the word none. A tag the
	// broker cannot read names no project it could check, so the secret goes to nobody rather
	// than to every session as an untagged one would.
	ReasonProjectMalformed = "project-malformed"
	// ReasonProjectUnchecked: the secret carries a dispatch-project tag and the broker holds no
	// client of Dispatch's project access (Configuration.ProjectChecks is false), so it cannot tell
	// whether the project is private. It is refused rather than served by owner and tier alone,
	// which would release a private project's secret to every session.
	ReasonProjectUnchecked = "project-unchecked"
	// ReasonProjectChannelsMalformed: the project-channels tag is not ProjectChannelsSlack, its
	// one value. A value the broker cannot read names no limit it could apply, so the secret goes
	// to nobody rather than out unlimited to a private project's credential.
	ReasonProjectChannelsMalformed = "project-channels-malformed"
	// ReasonProjectTagMisspelled: a tag key differs from dispatch-project or project-channels
	// only in case or in its separators (Dispatch-Project, dispatch_project, PROJECT-CHANNELS,
	// dispatchproject). The broker reads tag keys as written, so such a secret would otherwise
	// load as one carrying no project tag and go by owner and tier to every session, which is
	// what the owner who wrote it meant to stop.
	ReasonProjectTagMisspelled = "project-tag-misspelled"
	// ReasonValueMalformed: a type secret's stored value is one secrets.ParseValue refuses under
	// its type, or one that is not text (secretstore.ErrValueNotText), so no release could
	// mint from it. It is no tag's: a load sets it from the value Current reads and decodes once
	// for each version, type it lists, and a mint sets it from its own decode
	// (Current.RefuseValue). It is keyed on the secret and the version refused: later loads keep
	// it while they list that version, a new version is decoded afresh and keeps it only when
	// that value is refused too, and a value that decodes or a secret that leaves the listing
	// ends it.
	ReasonValueMalformed = "value-malformed"
	// ReasonProfileSourceMissing: a profile's source is not a stored secret the policy serves:
	// none of that name is under the prefix (a profile is never the source of another), or the one
	// there is refused or waits for its value. Its detail names the source and that reason.
	ReasonProfileSourceMissing = "profile-source-missing"
	// ReasonProfileNameTaken: a profile's name is a stored secret's other than its source, and that
	// stored secret is not superseded by the profile's source (TagSupersededBy). The profile is
	// refused, and so is that stored secret, by its own id, until one of the two goes: a name a
	// profile holds is never released as a stored value.
	ReasonProfileNameTaken = "profile-name-taken"
	// ReasonProfileBlockMismatch: a profile's github or google block does not fit its source's
	// type and tags: a github block on a source that is not released as GitHub installation tokens
	// (ServesGitHubTokens), or naming an account the source's github-owners does not; a github
	// block whose value is app on a source that is no github-app secret (blockTypeMismatch); such
	// a source's profile with no github block; or a google block on a source that is no
	// google-service-account secret, or naming a scope the source's scopes tag does not. Its detail
	// says which.
	ReasonProfileBlockMismatch = "profile-block-mismatch"
	// ReasonProfileLooser: a profile is looser than its source: agent tier on a human-tier source,
	// a requester the source's requesters tag does not name (a source with no such tag serves
	// every session and pod, so any list narrows it), or a maxGrant above the source's max-grant.
	// Its detail says which.
	ReasonProfileLooser = "profile-looser"
	// ReasonProfileSourceNotProxied: a profile behind no kind - its source carries no proxy tag
	// and it names no kind as its proxy string - whose source is a stored token, a google-login,
	// an azure-login or an anthropic-federation secret, whose credential a profile cannot narrow at
	// a mint, so only the proxy scopes it; or whose own allow, which narrows only at the proxy,
	// would then narrow nothing. The profile is refused, and so is its source by its own name, so
	// a secret created again with no proxy tag is never released as its value under a profile
	// whose allow nobody reads.
	ReasonProfileSourceNotProxied = "profile-source-not-proxied"
	// ReasonProxyKindUnknown: the secret's proxy tag (TagProxy) names no kind of the profiles
	// file, so the broker knows no host its credential may go to. Its detail names the tag's
	// value.
	ReasonProxyKindUnknown = "proxy-kind-unknown"
	// ReasonProxyWay: the way the secret's type takes into a call (WayOf) is not one its kind's
	// ways hold, so its credential would go into no call. A profile behind its own proxy string's
	// kind is held to it too. Its detail names the way and the kind's ways.
	ReasonProxyWay = "proxy-way-not-in-kind"
	// ReasonProxyMaxGrant: a secret of a kind with a max_grant sets no max-grant, or one above
	// it, so a grant of it could outlast what the kind allows. A profile behind its own proxy
	// string's kind is held to it with its own maxGrant over its source's. Its detail names both.
	ReasonProxyMaxGrant = "proxy-max-grant-above-kind"
	// ReasonProxyKindConflict: a profile's proxy string names another kind than its source's
	// proxy tag, so the file and the store disagree on where its credential may go. A string that
	// names the source's own kind is served, and Current's reload writes ProxyKindRedundantMessage
	// for it. Its detail names both kinds. It goes with the proxy string, once every source a
	// profile names carries its own proxy tag.
	ReasonProxyKindConflict = "proxy-kind-conflict"
	// ReasonProxyNarrowedMalformed: the proxy-narrowed tag (TagProxyNarrowed) is set to anything
	// but "true", the empty string included. A mark the broker cannot read names no narrowing it
	// could hold the secret to, so the secret goes to nobody.
	ReasonProxyNarrowedMalformed = "proxy-narrowed-malformed"
	// ReasonProxyNarrowedProfiles: a secret tagged proxy-narrowed=true is served through exactly
	// one profile, which has an allow, and here is not: no profile names it as its source or by
	// its name, or the one that does has no allow, or more than one does. The secret is refused by
	// its own name, and so is each profile that names it, since any of them would put its
	// credential on its kind's hosts with the kind's allow alone.
	ReasonProxyNarrowedProfiles = "proxy-narrowed-profiles"
	// ReasonProfileAllowNotNarrowed: a profile has an allow of its own and its source carries no
	// proxy-narrowed=true tag, so the narrowing would be in force in the file alone, where a
	// reviewed change could take it away with no change of the store.
	ReasonProfileAllowNotNarrowed = "profile-allow-not-narrowed"
	// ReasonProfileAllowOutsideKind: a row of a profile's allow is one its kind's allow does not
	// cover (proxyrules.Covers), so the row would read as a narrowing and allow nothing the kind
	// does not; a profile narrows its kind and never widens it. Its detail names each such row.
	ReasonProfileAllowOutsideKind = "profile-allow-outside-kind"
	// ReasonProfileAllowHost: a row of a profile's allow names a host its kind does not bind
	// (proxyrules.HostBound), so the row would allow a request the kind never carries. Its detail
	// names the row and the kind's hosts.
	ReasonProfileAllowHost = "profile-allow-host"
	// ReasonProfileMinted: a profile whose proxy block is of kind dpop. It is proxy configuration
	// for a capability the broker mints for a grant of its own and holds, never a secret the
	// policy serves, so serve answers it whatever the store holds - with no stored secret of its
	// name, and with one, which would otherwise be requested and approved like any stored secret -
	// and apply serves it as nothing and records it in no Refused, since it is no fault to report.
	// It goes with the dpop block, once the minted capabilities are a kind of the file.
	ReasonProfileMinted = "profile-minted"
	// ReasonGitHubInstallationsNoProfile: a github-installations secret no profile names, as its
	// own name or as its source, refused by its name for the reason ReasonGitHubAppByName gives:
	// every GitHub token the broker hands over is a profile's.
	ReasonGitHubInstallationsNoProfile = "github-installations-no-profile"
)

// emailPattern is an owner tag naming a person: their lowercase email, as their sign-in names them.
var emailPattern = regexp.MustCompile(`^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// ValidPersonOwner reports whether an owner tag names a person by lowercase email.
func ValidPersonOwner(owner string) bool {
	return emailPattern.MatchString(owner)
}

// ValidGroupOwner reports whether an owner tag, or a requesters entry, names a Google group:
// record.GroupPrefix and the group's lowercase email, group:<address>.
func ValidGroupOwner(owner string) bool {
	address, ok := strings.CutPrefix(owner, record.GroupPrefix)
	return ok && emailPattern.MatchString(address)
}

// ServiceLogin is a ServiceAccount BROKER_SERVICE_LOGINS lists: the service it logs in as, and the
// names of the issuers its entry takes its token from.
type ServiceLogin struct {
	Service string
	Issuers []string
}

// Attribution is which service each account is: ServicesByAccount the pods' accounts
// (BROKER_SERVICES), ServiceLogins the accounts that log in as a service (BROKER_SERVICE_LOGINS),
// and Machines the machines' accounts by their address (BROKER_VM_SERVICES). All are policy
// settings, so the next generation can hold others, but none is a member of the configuration's
// digest (Configuration): they travel beside it.
type Attribution struct {
	ServicesByAccount map[string]string
	ServiceLogins     map[string]ServiceLogin
	Machines          map[string]string
}

// MachineService is the service a machine's account proves under a, "" for one a does not list. The
// identity provider's entry of the account, whose service is entry, is what this process started
// with: it is of an account that either mounted generation lists, for the service one of them gives
// it. So whoever reads an entry takes its service from here, and an account that the policy moves to
// another service proves that one from the switch on. A nil Machines, a set no broker loaded, leaves
// the answer to the entry.
func (a Attribution) MachineService(account, entry string) string {
	if a.Machines == nil {
		return entry
	}
	return a.Machines[account]
}

// Loader reads the policy from the secret store: every secret whose name starts with the
// configuration's prefix, with its owner and tier tags, whether it is on the agent-secrets key, and
// whether it has a current value.
type Loader struct {
	// Revisions binds publication to the database head before the first load: the broker's
	// store (internal/cipher/store). Nil is reserved for parser/policy-only fixtures.
	Revisions Revisions
	// Activation is how this process takes part in activating a higher profile generation, which a
	// roll of profiles or configuration starts: the broker's own (cmd/cipherd), beside Revisions.
	// Nil takes no part: it announces nothing, and a first load whose commit needs an activation
	// (policyrev.ErrActivationRequired) fails NewCurrent.
	Activation Activation
	// Configuration is the policy configuration the loader runs with, and the one whose digest
	// the head certifies (Configuration.Descriptor, which NewCurrentOn hashes); the loader holds
	// no other copy of it. It reads five of its members:
	//
	//   - Prefix, the namespace every agent secret's name starts with: a Secrets Manager name
	//     prefix ending in "/", or a Secret Manager one, projects/<number>/secrets/<id prefix>-.
	//   - RegisteredServices, the services a secret's owner tag, and a requesters tag's service
	//     entry, may name; an owner tag naming any other service is refused as malformed.
	//   - ServiceAccounts, each google-service-account and anthropic-federation secret's Name to
	//     the one account email the deployment binds to it, read for one rule alone — a secret
	//     bound to a dev-<name> account, which is one person's own, may list no service among its
	//     requesters (TagRules) — while the minter is what refuses a mint for any account but the
	//     bound one, so a stored value rewritten to name another account releases no token. An
	//     empty or nil map binds nothing, and every such secret then stands on its tags alone.
	//   - ProjectChecks, true on a broker that holds a client of Dispatch's project access
	//     (BROKER_PROJECT_ACCESS_URL), which resolves whether a tagged secret's project is private
	//     before Evaluate reads it; false refuses every secret carrying a dispatch-project tag
	//     (ReasonProjectUnchecked) and serves every other secret as before.
	//   - UppercaseNamesOff: Load and LoadOne refuse each stored secret of an uppercase name, and
	//     Current each profile of the profiles file of one (Profiles.apply), ReasonNameMalformed,
	//     so the broker serves dotted names alone; unset, both forms are served, as a deployment
	//     serves them while its names move.
	Configuration Configuration
	// Attribution is the account attribution of the same settings, which each set the loader's
	// Current publishes answers (Set.Attribution). The loader reads none of it.
	Attribution Attribution
	// Store lists, describes and reads the secrets: the store the registry opened for
	// BROKER_SECRETS_STORE (secretstore/backends), the memory store in local runs and tests. Its
	// metadata can answer an older view; Current keeps and re-describes local reread anchors
	// within the driver's ListLag window. Google documents List and Get as eventually consistent
	// without a maximum convergence time, so the driver's chosen window establishes no order
	// between provider writes.
	Store secretstore.Store
	// Profiles is the deployment's profiles file (BROKER_PROFILES_FILE), the zero Profiles for a
	// deployment with none. Load and LoadOne read the store alone, and Current applies the
	// profiles to every set it makes live (withhold): each is served by its name as its source
	// allows, or refused, and a source profiles of other names use is served only through them.
	Profiles Profiles
	// StoreReads counts each call to the store this loader makes, and Current makes through it,
	// in broker_policy_store_reads_total (NewStoreReads): read=list for the List a Load takes,
	// read=describe for the Describe a LoadOne takes, and read=value for each Read of a type
	// secret's value Current decodes, one for each version, type it lists. Each is
	// counted as it is made, so a call the store fails is counted too: it was asked of the store
	// all the same. In production: NewStoreReads on the registry the metrics port serves. A nil
	// counter counts nothing, which is every Loader a test builds that is not about the count.
	StoreReads *metrics.Counter
	// Groups is the broker's group reader (groups.Reader): Current stamps it on every set it
	// makes live (Set.Groups), so each decision asks it who is a member of a group. A nil
	// directory admits nobody to any group.
	Groups record.Directory
	// Rosters are groups no secret need name that every full load names to Groups beside the
	// policy's own: the roster groups of BROKER_PERSON_ROSTER_GROUPS
	// (podperson.Persons.RosterGroups), whose members a person's pod may act for.
	// Groups' Want replaces the groups it reads, and a group a load leaves out admits nobody.
	Rosters []string
	// Beside is, for a candidate policy (NewCandidateOn), the policy this process serves, where the
	// two read one store under one namespace: the candidate is then prepared from what that policy
	// observed for the committed head, and lists nothing (prepareBeside). Nil has the candidate list
	// its own store.
	Beside *Current
	// ListAgain says, for a candidate of a store of its own, whether an activation needs a newer
	// listing of it (prepareAnew). It is asked only once the last listing is PrepareEvery old. Nil
	// never lists again.
	ListAgain func(context.Context) bool
	// CheckValue, where it is set, checks a type secret's value against its upstream once the value
	// decodes, for each version and type Current reads (readValues): the broker's GitHub App minter
	// (secrets.GitHubApp.CheckValue), which refuses a github-app-kms value the deployment does not
	// bind its secret to, and for a bound one has Cloud KMS sign the App's JSON Web Token and
	// GitHub's GET /app answer the App the value names, at the pod's first load and at each new
	// binding after it. An error wrapping secrets.ErrMintStoredValue or secrets.ErrMintNotBound
	// refuses the value as a decode does; any other is a read that failed, and the next load or
	// reread checks again, until 3 checks in a row of the App and Cloud KMS key version a
	// github-app-kms value names have failed: Current then parks that check and runs it at most
	// once an hour, at once at each new policy version in the 24 hours after the park, at
	// activation, and at once when ValueChecked reports a check of that App and key version passed
	// (ValueCheckParkedMessage). name is the secret's policy name. Nil checks each value by its
	// decode alone, as agent-secrets and every Loader a test builds that is not about the check do.
	CheckValue func(ctx context.Context, name, secretType, value string) error
	// ValueChecked, where it is set, reports, with no call to any upstream, whether the check
	// CheckValue makes of a type secret's value has passed in this process, made by any caller, a
	// mint among them: the broker's GitHub App minter (secrets.GitHubApp.ValueChecked), for the App
	// and Cloud KMS key version a github-app-kms value names. A parked check of such a value is due
	// at once then (mayCheck), and CheckValue answers it with no request. Nil answers false.
	ValueChecked func(secretType, value string) bool
	// now is the clock the loader weighs a secret waiting for its value by (pendingAt): Current's
	// own, which NewCurrent sets, and time.Now while it is nil, for a Loader no Current holds.
	now func() time.Time
}

// clock is the time by l's clock (Loader.now).
func (l Loader) clock() time.Time {
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}

// Load reads the namespace into a Set: each secret it serves, each it refuses with why
// (Set.Refused, refusalOf), each waiting for its value (Set.Pending) by the loader's clock
// (pendingAt), and the version of each served type secret's value as the listing names it, which
// Current decodes, with the proxy rules of the profiles file's kinds over what it serves
// (Set.ProxyRules). It reads no value, and writes no line but LegacyTypeTagMessage, once per
// secret per process, for a secret it reads through the old kind tag (listingType): Current,
// which keeps the set before, writes the lines a change of state calls for, and reads the values.
// A failed store call fails the whole load.
func (l Loader) Load(ctx context.Context) (*Set, error) {
	set, _, err := l.load(ctx)
	if err != nil {
		return nil, err
	}
	return l.refuseOneLiveTokenMintSources(l.refuseUntaggedAccountAliases(set)), nil
}

func (l Loader) effective(set *Set) *Set {
	applied := l.Profiles.apply(l.refuseUntaggedAccountAliases(set), l.Configuration.Prefix, l.Configuration.UppercaseNamesOff)
	return l.refuseOneLiveTokenMintSources(applied)
}

// observedTags reads a policy name's raw tags from set's source observations, refused and pending
// sources included, and nil for a name the set observed no source of. For a name more than one
// secret holds, they are the tags of one that protects its account (TagsProtectAccount), where any
// does, since refusing that name (ReasonNameDuplicated) refuses no other name of the account.
func (l Loader) observedTags(set *Set) func(string) map[string]string {
	return func(name string) map[string]string {
		observation := set.observed[l.Configuration.Prefix+slugOf(name)]
		if observation == nil {
			return nil
		}
		for _, tags := range observation.DuplicateTags {
			if TagsProtectAccount(tags) {
				return tags
			}
		}
		return observation.Tags
	}
}

func (l Loader) refuseUntaggedAccountAliases(set *Set) *Set {
	faults := oneLiveTokenAliasFaults(l.Configuration.ServiceAccounts, l.observedTags(set), set.Secrets)
	if len(faults) == 0 {
		return set
	}
	next := *set
	next.Secrets, next.Refused, next.versions = maps.Clone(set.Secrets), maps.Clone(set.Refused), maps.Clone(set.versions)
	for name, fault := range faults {
		secret := set.Secrets[name]
		delete(next.Secrets, name)
		delete(next.versions, name)
		next.Refused[l.Configuration.Prefix+slugOf(name)] = Refusal{
			Reason: fault.Reason, Owner: secret.Owner, SupersededBy: secret.SupersededBy, Detail: fault.Detail,
		}
	}
	return setOf(l.Profiles, &next)
}

// refuseOneLiveTokenMintSources refuses each name set serves whose minting source is a protected
// account (OneLiveTokenMintSourceFaults): a profile under its profile key and in profileRefused,
// as the profiles' apply refuses one, and a stored secret by its own id. Load calls it on the set
// before any profile is applied, so it refuses stored names alone there, and effective calls it on
// the set after the profiles are applied, since a minting source is keyed by the name a session
// asks for, which can be a profile's. A refused profile leaves the set's redundant-proxy list
// (redundantProxy), which holds only profiles the set serves.
func (l Loader) refuseOneLiveTokenMintSources(set *Set) *Set {
	faults := OneLiveTokenMintSourceFaults(l.Configuration, l.observedTags(set))
	var refuse []string
	for name := range faults {
		if _, served := set.Secrets[name]; served {
			refuse = append(refuse, name)
		}
	}
	if len(refuse) == 0 {
		return set
	}
	next := *set
	next.Secrets, next.Refused, next.versions = maps.Clone(set.Secrets), maps.Clone(set.Refused), maps.Clone(set.versions)
	profileRefused := maps.Clone(set.profileRefused)
	for _, name := range refuse {
		secret, fault := set.Secrets[name], faults[name]
		refusal := Refusal{Reason: fault.Reason, Owner: secret.Owner, SupersededBy: secret.SupersededBy, Detail: fault.Detail}
		delete(next.Secrets, name)
		delete(next.versions, name)
		if secret.Profile == nil {
			next.Refused[l.Configuration.Prefix+slugOf(name)] = refusal
			continue
		}
		next.Refused[profileKey(name)] = refusal
		if profileRefused == nil {
			profileRefused = make(map[string]Refusal)
		}
		profileRefused[name] = refusal
	}
	refused := setOf(l.Profiles, &next)
	refused.profiles, refused.profileRefused = set.profiles, profileRefused
	refused.redundantProxy = slices.DeleteFunc(slices.Clone(set.redundantProxy), func(name string) bool {
		_, served := next.Secrets[name]
		return !served
	})
	return refused
}

// OneLiveTokenMintSourceFaults is the fault of each name whose minting source, its entry in
// c.GoogleMintSources (BROKER_SERVICE_ACCOUNT_MINT_SOURCES), is an account c.ServiceAccounts binds
// a one-live-token google-service-account secret to, read from tagsOf's raw tags as the alias rule
// reads them: a release of that name would mint a token of the protected account to call IAM
// with, outside the account's one-token limit. Each fault's detail names the name, the account
// and the tagged secret. The load refuses each such name it serves
// (Loader.refuseOneLiveTokenMintSources), and `envoy-broker profiles check --config` refuses the
// same names from the descriptor's minting sources.
func OneLiveTokenMintSourceFaults(c Configuration, tagsOf func(string) map[string]string) map[string]ProfileFault {
	if len(c.GoogleMintSources) == 0 {
		return nil
	}
	protected := protectedAccounts(c.ServiceAccounts, tagsOf)
	faults := make(map[string]ProfileFault)
	for name, source := range c.GoogleMintSources {
		if tagged := protected[source]; tagged != "" {
			faults[name] = ProfileFault{
				Reason: ReasonOneLiveTokenMintSource,
				Detail: fmt.Sprintf("BROKER_SERVICE_ACCOUNT_MINT_SOURCES names %s as the minting source of %s, and %s, which carries one-live-token, is bound to that account", source, name, tagged),
			}
		}
	}
	return faults
}

// OneLiveTokenAccountFaults is, for the offline profile checker, the fault of each source in
// sources that the load refuses under c's account rules: an untagged secret bound to a protected
// account (ReasonOneLiveTokenAccount), and a tagged secret c.ServiceAccounts binds to no account
// (ReasonOneLiveTokenBinding). tagsOf reads a name's raw tags.
func OneLiveTokenAccountFaults(c Configuration, tagsOf func(string) map[string]string, sources map[string]Secret) map[string]ProfileFault {
	faults := oneLiveTokenAliasFaults(c.ServiceAccounts, tagsOf, sources)
	for name, source := range sources {
		if reason := oneLiveTokenBinding(source, c.ServiceAccounts[name]); reason != "" {
			faults[name] = ProfileFault{Reason: reason}
		}
	}
	return faults
}

// protectedAccounts is each account accounts binds a google-service-account secret carrying
// one-live-token to, read from tagsOf's raw tags (TagsProtectAccount) so a tagged secret refused
// for another reason still protects its account, with the first such secret's name in name order.
func protectedAccounts(accounts map[string]string, tagsOf func(string) map[string]string) map[string]string {
	protected := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		if _, held := protected[accounts[name]]; !held && TagsProtectAccount(tagsOf(name)) {
			protected[accounts[name]] = name
		}
	}
	return protected
}

func oneLiveTokenAliasFaults(accounts map[string]string, tagsOf func(string) map[string]string, sources map[string]Secret) map[string]ProfileFault {
	protected := protectedAccounts(accounts, tagsOf)
	faults := make(map[string]ProfileFault)
	for name, account := range accounts {
		if source, found := sources[name]; found && protected[account] != "" && !source.OneLiveToken {
			faults[name] = ProfileFault{
				Reason: ReasonOneLiveTokenAccount,
				Detail: "another secret bound to this Google service account carries one-live-token",
			}
		}
	}
	return faults
}

// listAnswer is how one List answered: whether the store gave its last result rather than what it
// lists now (secretstore.HeldLister).
type listAnswer struct{ held bool }

// fresh reports whether the List answered what the store lists now, whatever it listed: an empty
// fresh answer says no source is under the prefix.
func (a listAnswer) fresh() bool { return !a.held }

// list is the load's one List of the namespace, and whether the store answered it from its last
// result: a store that keeps one answers that through secretstore.HeldLister, and every other
// store's List reads the store.
func (l Loader) list(ctx context.Context) ([]secretstore.Listing, bool, error) {
	if held, ok := l.Store.(secretstore.HeldLister); ok {
		return held.ListHeld(ctx, l.Configuration.Prefix, secretstore.ReadOptions{})
	}
	listings, err := l.Store.List(ctx, l.Configuration.Prefix, secretstore.ReadOptions{})
	return listings, false, err
}

// load is Load, with how its List answered.
func (l Loader) load(ctx context.Context) (*Set, listAnswer, error) {
	now := l.clock()
	l.StoreReads.Inc(readList)
	listings, held, err := l.list(ctx)
	if err != nil {
		return nil, listAnswer{}, err
	}
	answered := listAnswer{held: held}
	served, refused, pending, versions := map[string]Secret{}, map[string]Refusal{}, map[string]Pending{}, map[string]string{}
	observed := make(map[string]*sourceMetadata, len(listings))
	for _, ls := range listings {
		// The namespace is the prefix as written: a name outside it is skipped, whatever the
		// lister answered.
		slug, ok := strings.CutPrefix(ls.ID, l.Configuration.Prefix)
		if !ok {
			continue
		}
		var observation *sourceMetadata
		ls, observation = observeSource(ls)
		observed[ls.ID] = observation
		secret, reason, detail, err := l.secret(ctx, slug, ls, now)
		if err != nil {
			return nil, listAnswer{}, err
		}
		switch reason {
		case "":
		case ReasonPendingValue:
			pending[ls.ID] = pendingOf(ls)
			continue
		default:
			refused[ls.ID] = refusalOf(ls, reason, detail)
			continue
		}
		served[secret.Name] = secret
		if secret.Type() != "" {
			versions[secret.Name] = ls.Version
		}
	}
	return setOf(l.Profiles, &Set{Secrets: served, Refused: refused, Pending: pending, versions: versions, observed: observed}), answered, nil
}

// refusalOf is the Refusal of the secret ls lists for reason, with detail: its owner tag as the
// store holds it, or "" for the two reasons that tag is itself the fault, missing or malformed;
// its superseded-by tag as written; and, for ReasonNameDuplicated, a detail of its own naming the
// source of each secret that holds the name.
func refusalOf(ls secretstore.Listing, reason, detail string) Refusal {
	switch reason {
	case ReasonNameDuplicated:
		return Refusal{Reason: reason, Owner: ls.Tags[TagOwner], Detail: "items " + strings.Join(ls.Duplicates, ", ") + " hold this name", SupersededBy: ls.Tags[TagSupersededBy]}
	case ReasonOwnerTagMissing, ReasonOwnerTagMalformed:
		return Refusal{Reason: reason, Detail: detail, SupersededBy: ls.Tags[TagSupersededBy]}
	}
	return Refusal{Reason: reason, Owner: ls.Tags[TagOwner], Detail: detail, SupersededBy: ls.Tags[TagSupersededBy]}
}

// pendingOf is the Pending of the secret ls lists waiting for its value: its owner tag, when
// the store created it, and its superseded-by tag.
func pendingOf(ls secretstore.Listing) Pending {
	return Pending{Owner: ls.Tags[TagOwner], Created: ls.Created, SupersededBy: ls.Tags[TagSupersededBy]}
}

// BrokerCredentialFault says what keeps the secret ls lists from the shape of the broker's own
// GitHub App credential (the ordinary grades' App secret, which the broker reads itself and
// never serves), and is "" for a secret of that shape. Such a secret is the one secret of its
// name (ReasonNameDuplicated); it carries no owner tag and no tier tag, so no rule of the policy
// serves it to a caller; its type tag names a GitHub App type (ActsAsGitHubApp); the store names
// its source; and it holds a current value. A tag counts by its presence, an empty one included.
// It reads the listing's metadata alone and never calls ls.OnKey: whether the secret is on the
// agent-secrets key is the store's answer to a call, which the credential's reader makes beside
// this check, and whether its value decodes only a read of the value tells. The policy refuses a
// secret of this shape ReasonOwnerTagMissing, and broker_unservable_secrets leaves a private
// secret out only while it has this shape (NewUnservableSecrets).
func BrokerCredentialFault(ls secretstore.Listing) string {
	if len(ls.Duplicates) > 1 {
		return "more than one secret holds its name"
	}
	if _, tagged := ls.Tags[TagOwner]; tagged {
		return "it carries an owner tag"
	}
	if _, tagged := ls.Tags[TagTier]; tagged {
		return "it carries a tier tag"
	}
	if !ActsAsGitHubApp(ls.Tags[TagType]) {
		return "its type tag names no GitHub App type"
	}
	if ls.Source == "" {
		return "the store names no source for it"
	}
	if !ls.HasCurrentValue {
		return "it holds no current value"
	}
	return ""
}

// Lookup is LoadOne's answer: Served with the Secret; or Reason, a Reason* refusal constant, with
// Owner as a Refusal carries it; or ReasonAbsent or ReasonPendingValue, neither of which is a
// refusal. Current.RefreshOne answers one too, with Moved.
type Lookup struct {
	Secret Secret
	Served bool
	Reason string
	Owner  string
	// Moved is, in Current.RefreshOne's answer, every name whose value that reread may have
	// moved (movedByReread): the names the airlock's proxy drops what it holds of. LoadOne
	// leaves it nil.
	Moved []string
	// version is a served type secret's value's version, as Set's versions holds it, and "" for
	// every other answer.
	version     string
	readVersion string
	readInputs  *inputs
	// created is, for ReasonPendingValue, when the store created the secret.
	created time.Time
	// supersededBy is, for a refusal or ReasonPendingValue, the secret's superseded-by tag, as
	// Refusal and Pending carry it.
	supersededBy string
	// detail is, for a refusal, its Detail, as Refusal carries it.
	detail string
	// observed is raw metadata and the actual lazy key-check outcome, never a value.
	observed *sourceMetadata
	// held is a Describe's answer the store gave from its last result (secretstore.Listing.Held):
	// no evidence of a change, so a bound Current keeps the committed head's entry rather than it.
	held bool
}

// refusal is the Refusal lk answers, and the zero Refusal for a secret served, absent or pending.
func (lk Lookup) refusal() Refusal {
	if lk.Served || lk.Reason == ReasonAbsent || lk.Reason == ReasonPendingValue {
		return Refusal{}
	}
	return Refusal{Reason: lk.Reason, Owner: lk.Owner, Detail: lk.detail, SupersededBy: lk.supersededBy}
}

// pending is the Set.Pending entry lk answers, and the zero Pending for a secret not pending.
func (lk Lookup) pending() Pending {
	if lk.Reason != ReasonPendingValue {
		return Pending{}
	}
	return Pending{Owner: lk.Owner, Created: lk.created, SupersededBy: lk.supersededBy}
}

// secretName is the one place that answers whether name can name a secret under the prefix: its
// slug and its whole name in the store when it can, and ErrNameInvalid when it is a name of
// neither form (NameToSlug) or a name the store refuses (Store.ValidName: past its length limit,
// or outside its character set), so no lookup is made for one.
func (l Loader) secretName(name string) (slug, id string, err error) {
	slug, err = NameToSlug(name)
	if err != nil {
		return "", "", err
	}
	id = l.Configuration.Prefix + slug
	if err := l.Store.ValidName(id); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNameInvalid, err)
	}
	return slug, id, nil
}

// LoadOne describes one stored secret and applies the rules its metadata establishes.
// Current.RefreshOne also applies the account-alias and minting-source rules against the published
// namespace.
// It returns ErrNameInvalid for a name that cannot be described.
func (l Loader) LoadOne(ctx context.Context, name string) (Lookup, error) {
	return l.loadOne(ctx, name, secretstore.ReadOptions{})
}

// loadOne is LoadOne, its Describe asked with opts (Current.RefreshUnserved sets FromLastList).
func (l Loader) loadOne(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, error) {
	_, id, err := l.secretName(name)
	if err != nil {
		return Lookup{}, err
	}
	return l.loadID(ctx, id, opts)
}

// loadID also reads a malformed source id returned by List: its raw metadata and refusal must
// be re-described when they differ from the head, even though no request can name that source.
// Its Describe is asked with opts, and its answer is marked held where the store answered it from
// its last result (secretstore.Listing.Held), absent or not.
func (l Loader) loadID(ctx context.Context, id string, opts secretstore.ReadOptions) (Lookup, error) {
	l.StoreReads.Inc(readDescribe)
	ls, err := l.Store.Describe(ctx, id, opts)
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		return Lookup{Reason: ReasonAbsent, held: ls.Held}, nil
	case err != nil:
		return Lookup{}, err
	}
	lk, err := l.lookupOf(ctx, id, ls)
	lk.held = ls.Held
	return lk, err
}

// entryOf is the Lookup the committed head records for the source id, observed as the head
// observed it: absent where the head observed no such source, and otherwise its observation
// classified as a Describe's listing of it is, with the key check the head recorded (the head
// records no value version, so a served type secret takes version, the store's own, or none). It
// asks the store nothing, so a reload whose answer for the source is held keeps the head's entry
// for it, with its observation, its refusal and the secret it serves.
func (l Loader) entryOf(ctx context.Context, id string, observed *sourceMetadata, version string) (Lookup, error) {
	if observed == nil {
		return Lookup{Reason: ReasonAbsent}, nil
	}
	ls := observed.listing()
	ls.Version = version
	return l.lookupOf(ctx, id, ls)
}

// lookupOf is the Lookup of ls, the listing of the source id, by the rules Load applies to each
// secret it lists, at the loader's clock.
func (l Loader) lookupOf(ctx context.Context, id string, ls secretstore.Listing) (Lookup, error) {
	slug := strings.TrimPrefix(id, l.Configuration.Prefix)
	ls, observation := observeSource(ls)
	secret, reason, detail, err := l.secret(ctx, slug, ls, l.clock())
	if err != nil {
		return Lookup{}, err
	}
	if reason == ReasonPendingValue {
		waiting := pendingOf(ls)
		return Lookup{Reason: reason, Owner: waiting.Owner, created: waiting.Created, supersededBy: waiting.SupersededBy, observed: observation}, nil
	}
	if reason != "" {
		refusal := refusalOf(ls, reason, detail)
		return Lookup{Reason: refusal.Reason, Owner: refusal.Owner, supersededBy: refusal.SupersededBy, detail: refusal.Detail, observed: observation}, nil
	}
	lk := Lookup{Secret: secret, Served: true, observed: observation}
	if secret.Type() != "" {
		lk.version = ls.Version
	}
	return lk, nil
}

// secret reads one secret under the prefix at now, answering the reason it is refused when it is,
// and that refusal's detail where it has one: the namespace rule's (namespaceFault), or a proxy
// tag's or the kind rule's (proxyTags). It asks the store whether the secret is on the
// agent-secrets key after the name, owner, namespace and tier checks, before later tag rules.
// It preserves that lazy order; a failed key lookup fails the load. A name more than one secret
// holds is refused before any of that (ReasonNameDuplicated), since the store cannot say which
// secret the name means.
func (l Loader) secret(ctx context.Context, slug string, ls secretstore.Listing, now time.Time) (Secret, string, string, error) {
	if len(ls.Duplicates) > 1 {
		return Secret{}, ReasonNameDuplicated, "", nil
	}
	s, reason, detail, err := l.storedSecret(ctx, slug, ls)
	if err != nil || reason != "" {
		return Secret{}, reason, detail, err
	}
	if reason, detail := proxyTags(l.Profiles, &s, ls.Tags); reason != "" {
		return Secret{}, reason, detail, nil
	}
	s.ProfileDigest = oneLiveTokenDigest(s)
	if !ls.HasCurrentValue {
		// A secret `agent-secrets secret create` made before its value (Unfilled: the create label,
		// no version) is a create waiting for that value for PendingValueWindow (pendingAt), whose
		// comment says when the create deletes it; past the window it is refused here
		// no-current-value until then. Any other secret without a value, and one whose creation
		// time the store did not name, is refused so at once.
		if ls.Unfilled && pendingAt(ls.Created, now) {
			return Secret{}, ReasonPendingValue, "", nil
		}
		return Secret{}, ReasonNoCurrentValue, "", nil
	}
	return s, "", "", nil
}

// proxyTags reads the secret's proxy tags into s, a secret whose Name is set, against rules'
// kinds (the profiles file's, Loader.Profiles), after every other tag, so the type and max-grant
// they weigh are read, and before the value, which only a fault no tag can fix is checked after:
// proxy-narrowed, whose one value is "true" (ReasonProxyNarrowedMalformed); and proxy, which names
// a kind the file declares (Profiles.Kinds, ReasonProxyKindUnknown), whose ways hold the way the
// secret's type takes (WayOf, ReasonProxyWay) and whose max_grant the secret's max-grant is within
// (kindMaxGrant, ReasonProxyMaxGrant). A secret behind a kind takes that kind, its way, and the
// fingerprint of its proxy tags, its kind's allow and its scopes tag (proxyDigest), which ends the
// grants of its name when either tag, that allow or its scopes change, and is then held to the
// kind rule (nameKindFault); a secret behind no kind takes the fingerprint of its scopes tag
// (scopesDigest) and no kind rule. Either fingerprint also holds the secret's requester role
// where it has one (requesterRoleDigest). It answers the reason and detail of the first
// refusal, or "" for a secret its tags serve. A secret that carries a proxy tag and no kinds
// rollback guard in its requesters tag (KindsRollbackGuard) is served all the same, as one that
// carries a project tag without the project tags' guard is: the guard keeps an older broker from
// serving it, and `agent-secrets secret list --json` reports a secret written without it.
func proxyTags(file Profiles, s *Secret, tags map[string]string) (reason, detail string) {
	if raw, tagged := tags[TagProxyNarrowed]; tagged {
		if raw != ProxyNarrowedTrue {
			return ReasonProxyNarrowedMalformed, fmt.Sprintf("%s is %q, and its one value is %s", TagProxyNarrowed, raw, ProxyNarrowedTrue)
		}
		s.ProxyNarrowed = true
	}
	raw, tagged := tags[TagProxy]
	if !tagged {
		s.ProfileDigest = requesterRoleDigest(scopesDigest(s.Scopes), s.RequesterRole)
		return "", ""
	}
	kind := proxyrules.Rules{Kinds: file.Kinds()}.Kind(raw)
	if kind == nil {
		return ReasonProxyKindUnknown, fmt.Sprintf("the %s tag names %q, which is no kind of the profiles file", TagProxy, raw)
	}
	way, ok := WayOf(*kind, s.Type())
	if !ok {
		return ReasonProxyWay, wayRefusal(*kind, s.Type(), way)
	}
	if why := kindMaxGrant(*kind, s.MaxGrant); why != "" {
		return ReasonProxyMaxGrant, why
	}
	s.Proxy, s.Way = kind.Name, way
	s.ProfileDigest = requesterRoleDigest(proxyDigest(kind.Name, s.ProxyNarrowed, file.kindAllowForm(kind.Name), s.Scopes), s.RequesterRole)
	return nameKindFault(*s)
}

// nameKindFault is the kind rule of the stored secret s, whose proxy tags proxyTags has read: the
// reason and detail it is refused for where the first label of its dotted name is not the kind its
// proxy tag names (ReasonNameKindMismatch), and "" for a secret the rule serves, which is one
// behind no kind, one of an uppercase name, or a dotted name whose first label is its kind.
// proxyTags holds a secret behind a kind to it, so the load (Loader.secret) and SecretOfTags, which
// both read the tags through it, refuse a secret for it alike, and `envoy-broker profiles check`
// refuses one for it as the load does.
func nameKindFault(s Secret) (reason, detail string) {
	label, mismatch := kindMismatch(s.Name, s.Proxy)
	if !mismatch {
		return "", ""
	}
	return ReasonNameKindMismatch, fmt.Sprintf("the first label is %s, and the %s tag names %s", label, TagProxy, s.Proxy)
}

// SecretOfTags is the stored secret a session asks for as name, whose store source is storeSource
// and whose store tags are tags, as far as Cipher's proxy and the name rules read it, read as the
// policy load reads it under p (Loader.storedSecret, Loader.secret), through the load's own
// readers, in the load's order: its name against the access words' shape (wordNameFault); its
// owner tag as the load reads it (ownerTag), so a secret with no owner tag is refused
// ReasonOwnerTagMissing as the load refuses it, and an owner is held to its name's namespace under
// p's (namespaceFault); its max-grant, default-grant and type tags, the type with
// the old kind tag beside it, frozen into its Source (grantAndType); its one-live-token tag
// against its type, tier and proxy tags (oneLiveTokenTag); its requester-role tag against
// its type, tier and ownership (requesterRoleTag); and its proxy-narrowed and
// proxy tags against p's kinds (proxyTags), which give it its kind, its way and its fingerprint,
// and hold its name to that kind (nameKindFault). It answers the reason and detail the load
// refuses the secret for by one of those, and "" for none. The load reads the tier tag right
// after the owner tag and refuses a missing or malformed tier before these rules. This check
// reads the tier only for one-live-token and requester-role, so it can report a tag-specific
// refusal or no fault where the load would refuse the tier. It reads no other tag and writes
// no line where the load writes LegacyTypeTagMessage.
// The one-live-token account rules read the configured bindings, so
// the check holds a source to them apart (OneLiveTokenAccountFaults), and the minting-source rule
// reads BROKER_SERVICE_ACCOUNT_MINT_SOURCES (OneLiveTokenMintSourceFaults). The check lists
// no registered service, so an owner of no other form is read as a service, which is no person,
// and is refused for none. storeSource is not "": a typed secret's Source holds it after its type,
// and Secret.Type reads none from a Source with no store source. `envoy-broker profiles check`
// reads a store's names and tags through it, so a source it holds a profile to (ProxyFaults,
// NamespaceFault) is the Secret the load would hold it to.
func (p Profiles) SecretOfTags(name, storeSource string, tags map[string]string) (Secret, string, string) {
	if fault := wordNameFault(name); fault.Reason != "" {
		return Secret{}, fault.Reason, fault.Detail
	}
	s := Secret{Name: name, Source: storeSource}
	var reason, detail string
	if s.Owner, s.ownership, reason, detail = ownerTag(name, tags, nil, p.namespaces); reason != "" {
		return Secret{}, reason, detail
	}
	if _, reason = grantAndType(&s, tags, func() string { return TypeFromTags(tags) }); reason != "" {
		return Secret{}, reason, ""
	}
	if reason = oneLiveTokenTag(&s, tags); reason != "" {
		return Secret{}, reason, ""
	}
	if reason, detail = requesterRoleTag(&s, tags); reason != "" {
		return Secret{}, reason, detail
	}
	if reason, detail = proxyTags(p, &s, tags); reason != "" {
		return Secret{}, reason, detail
	}
	return s, "", ""
}

func oneLiveTokenTag(s *Secret, tags map[string]string) string {
	if raw, tagged := tags[TagOneLiveToken]; tagged {
		_, proxied := tags[TagProxy]
		_, narrowed := tags[TagProxyNarrowed]
		switch {
		case raw != oneLiveTokenValue:
			return ReasonOneLiveTokenMalformed
		case s.Type() != TypeGoogleServiceAccount:
			return ReasonOneLiveTokenType
		case tags[TagTier] != TierHuman:
			return ReasonOneLiveTokenTier
		case proxied || narrowed:
			return ReasonOneLiveTokenProxy
		}
		s.OneLiveToken = true
	}
	return ""
}

func oneLiveTokenBinding(secret Secret, account string) string {
	if secret.OneLiveToken && account == "" {
		return ReasonOneLiveTokenBinding
	}
	return ""
}

// oneLiveTokenValue is the one value of the one-live-token tag the load accepts.
const oneLiveTokenValue = "true"

// TagsProtectAccount reports whether a secret's raw store tags protect the account it is bound to:
// a google-service-account secret whose one-live-token tag holds the one value the load accepts.
// It reads the tags alone, so a tagged secret the load refuses for another reason still answers
// true. It is the one reader of the tag's value beside oneLiveTokenTag: the account rules
// (observedTags, protectedAccounts) and `envoy-broker profiles check` ask it.
func TagsProtectAccount(tags map[string]string) bool {
	return tags[TagOneLiveToken] == oneLiveTokenValue && TypeFromTags(tags) == TypeGoogleServiceAccount
}

// ownerTag reads the owner tag of the secret name from tags, in the order the policy load refuses
// a secret for it, and is the one reader of that tag: the load's (Loader.storedSecret) and
// SecretOfTags'. It answers the owner, the kind of owner it names (ownershipOf), and the reason
// and detail of the first refusal, "" for none: no owner tag (ReasonOwnerTagMissing), so no
// reader takes an absent tag for the zero kind of owner, which is a person's; an owner of no
// other form whom registered does not name (ReasonOwnerTagMalformed), where registered is not nil,
// as the load's is (Configuration.RegisteredServices); and the namespace rule (namespaceFault)
// under namespaces.
func ownerTag(name string, tags map[string]string, registered func(string) bool, namespaces []string) (owner string, ownership ownerKind, reason, detail string) {
	owner, tagged := tags[TagOwner]
	if !tagged {
		return "", ownership, ReasonOwnerTagMissing, ""
	}
	if ownership = ownershipOf(owner); ownership == ownerService && registered != nil && !registered(owner) {
		return "", ownership, ReasonOwnerTagMalformed, ""
	}
	if reason, detail = namespaceFault(name, owner, ownership, namespaces); reason != "" {
		return "", ownership, reason, detail
	}
	return owner, ownership, "", ""
}

// grantAndType reads a secret's max-grant (ParseMaxGrant), default-grant and type tags from tags
// into s, in that order, which is the order the load refuses a secret for them in, and answers the
// type it read ("" for none) and the reason of the first tag it is refused for
// (ReasonMaxGrantMalformed, ReasonDefaultGrantMalformed, ReasonTypeUnknown), "" for none. typeOf
// reads the secret's type from tags, once and only after the two grant tags pass: the load's
// listingType, which writes LegacyTypeTagMessage for an old kind tag, so a secret refused for a
// grant tag writes no such line, as before; SecretOfTags' TypeFromTags, which writes nothing. A
// valid type is frozen into s.Source, which holds the store source, so Secret.Type reads it back.
// It is the one reader of these tags, the load's (storedSecret) and SecretOfTags'.
func grantAndType(s *Secret, tags map[string]string, typeOf func() string) (secretType, reason string) {
	if raw, tagged := tags[TagMaxGrant]; tagged {
		maxGrant, err := ParseMaxGrant(raw)
		if err != nil {
			return "", ReasonMaxGrantMalformed
		}
		s.MaxGrant = maxGrant
	}
	if raw, tagged := tags[TagDefaultGrant]; tagged {
		if raw != DefaultGrantSession {
			return "", ReasonDefaultGrantMalformed
		}
		s.SessionDefault = true
	}
	if secretType = typeOf(); secretType == "" {
		return "", ""
	}
	if !ValidType(secretType) {
		return secretType, ReasonTypeUnknown
	}
	s.Source = TypeSource(secretType, s.Source)
	return secretType, ""
}

// wayRefusal is ReasonProxyWay's detail: the way a secret of secretType takes, "" for a type that
// takes none, and the ways kind holds.
func wayRefusal(kind proxyrules.Kind, secretType, way string) string {
	return fmt.Sprintf("a %s secret goes into a call by way %s, which the kind %s's ways (%s) do not hold", kindOf(secretType), cmp.Or(way, "of none"), kind.Name, strings.Join(kind.Ways, ", "))
}

// kindMaxGrant says how a grant cap of maxGrant, 0 for none, is not within kind's max_grant, and
// is "" when it is or the kind sets none. A max_grant that is no duration, which ParseProfiles
// refuses (proxyrules.CheckKind), keeps nothing within it.
func kindMaxGrant(kind proxyrules.Kind, maxGrant time.Duration) string {
	if kind.MaxGrant == "" {
		return ""
	}
	limit, err := time.ParseDuration(kind.MaxGrant)
	switch {
	case err != nil:
		return fmt.Sprintf("the kind %s's max_grant %q is no duration", kind.Name, kind.MaxGrant)
	case maxGrant == 0:
		return fmt.Sprintf("it sets no max-grant, and the kind %s caps each grant of it at %s", kind.Name, limit)
	case maxGrant > limit:
		return fmt.Sprintf("its max-grant %s is above the kind %s's max_grant %s", maxGrant, kind.Name, limit)
	}
	return ""
}

// ownershipOf is the kind of owner the owner tag owner names: shared, a group (ValidGroupOwner), a
// person (ValidPersonOwner), and else a service. The load registers its services
// (Configuration.RegisteredServices) and refuses an owner of no form that none of them is
// (ReasonOwnerTagMalformed), so the one it leaves a service is a registered one; SecretOfTags
// lists none, so for the check an owner of no other form is a service, which is no person.
func ownershipOf(owner string) ownerKind {
	switch {
	case owner == OwnerShared:
		return ownerShared
	case ValidGroupOwner(owner):
		return ownerGroup
	case ValidPersonOwner(owner):
		return ownerPerson
	}
	return ownerService
}

func requesterRoleTag(s *Secret, tags map[string]string) (reason, detail string) {
	role, tagged := tags[TagRequesterRole]
	if !tagged {
		return "", ""
	}
	if !ValidRequesterRole(role) {
		return ReasonRequesterRoleMalformed, "requester-role must be one lowercase role label"
	}
	if s.Type() != TypeGoogleServiceAccount || tags[TagTier] != TierAgent || s.ownership != ownerGroup {
		return ReasonRequesterRoleSource, "requester-role requires a group-owned agent-tier google-service-account source"
	}
	s.RequesterRole = role
	return "", ""
}

// storedSecret is secret up to its proxy tags and its value: the secret's name and every tag but
// proxy and proxy-narrowed, whose presence alone it reads, for the one-live-token rule
// (oneLiveTokenTag), answering the reason it is refused when it is, and the detail for a
// refusal of the word-name or namespace rule. Its name is the one its slug gives back
// (SlugToName), of either form; a slug that gives back none, and an uppercase name in a deployment
// whose uppercase names are off (Configuration.UppercaseNamesOff), is ReasonNameMalformed; a
// dotted name of a GitHub access word's shape (wordNameFault) is ReasonNameIsAccessWord, whatever
// else the store holds. Its owner is then held to its name's namespace (namespaceFault), before
// any other tag, since which owner may hold a name is the name's own rule.
func (l Loader) storedSecret(ctx context.Context, slug string, ls secretstore.Listing) (Secret, string, string, error) {
	name, named := NameOfSlug(slug)
	if !named || l.Configuration.UppercaseNamesOff && !isDotted(name) {
		return Secret{}, ReasonNameMalformed, "", nil
	}
	if fault := wordNameFault(name); fault.Reason != "" {
		return Secret{}, fault.Reason, fault.Detail, nil
	}
	s := Secret{Name: name, Source: ls.Source}
	registered := func(owner string) bool { return slices.Contains(l.Configuration.RegisteredServices, owner) }
	var reason, detail string
	if s.Owner, s.ownership, reason, detail = ownerTag(name, ls.Tags, registered, l.Profiles.namespaces); reason != "" {
		return Secret{}, reason, detail, nil
	}
	var ok bool
	if s.Tier, ok = ls.Tags[TagTier]; !ok {
		return Secret{}, ReasonTierTagMissing, "", nil
	}
	if s.Tier != TierAgent && s.Tier != TierHuman {
		return Secret{}, ReasonTierTagMalformed, "", nil
	}
	if s.ownership == ownerService && s.Tier == TierHuman {
		return Secret{}, ReasonServiceOwnerHumanTier, "", nil
	}
	onKey, err := ls.OnKey(ctx)
	if err != nil {
		return Secret{}, "", "", err
	}
	if !onKey {
		return Secret{}, ReasonNotOnAgentSecretsKey, "", nil
	}
	secretType, reason := grantAndType(&s, ls.Tags, func() string { return listingType(ls) })
	if reason != "" {
		return Secret{}, reason, "", nil
	}
	if secretType != "" {
		if s.GitHubOwners, err = GitHubOwnersFor(secretType, ls.Tags[TagGitHubOwners]); errors.Is(err, ErrGitHubOwnersMissing) {
			return Secret{}, ReasonGitHubOwnersMissing, "", nil
		} else if err != nil {
			return Secret{}, ReasonGitHubOwnersMalformed, "", nil
		}
	}
	if reason, detail := requesterRoleTag(&s, ls.Tags); reason != "" {
		return Secret{}, reason, detail, nil
	}
	// Read after max-grant and type, both of which the tag rules weigh: Secret.Type reads the type
	// back off the Source grantAndType froze it into. The admin and scopes tags are
	// read here too, since the rules weigh them against the type, the tier and the requesters
	// alike, and so is the guidance tag, whose length they weigh, beside the judge tag it goes
	// with. A type whose own rules demand a list is refused for a missing one, so TagRules runs
	// whether the tags are there or not.
	// The project tags' rollback guard and the kinds' are no requesters (RequestersRollbackGuard,
	// KindsRollbackGuard): SplitGuards takes each out before the list is read, and a tag that held
	// only guards is no list.
	if raw, tagged := ls.Tags[TagRequesters]; tagged {
		if rest, project, kinds := SplitGuards(raw); !(project || kinds) || rest != "" {
			if s.Requesters, err = ParseRequesters(rest, l.Configuration.RegisteredServices); err != nil {
				return Secret{}, ReasonRequestersMalformed, "", nil
			}
		}
	}
	if raw, tagged := ls.Tags[TagAdmin]; tagged {
		if raw != AdminTrue {
			return Secret{}, ReasonAdminMalformed, "", nil
		}
		s.Admin = true
	}
	switch secretType {
	case TypeGoogleServiceAccount, TypeAnthropicFederation, TypeUserData:
		s.GoogleAccount = l.Configuration.ServiceAccounts[s.Name]
	}
	if reason := oneLiveTokenTag(&s, ls.Tags); reason != "" {
		return Secret{}, reason, "", nil
	}
	if reason := oneLiveTokenBinding(s, s.GoogleAccount); reason != "" {
		return Secret{}, reason, "", nil
	}
	if raw, tagged := ls.Tags[TagScopes]; tagged {
		if s.Scopes, err = ParseScopes(raw); err != nil {
			return Secret{}, ReasonScopesMalformed, "", nil
		}
	}
	if raw, tagged := ls.Tags[TagJudge]; tagged {
		if s.Judge, err = ParseJudge(raw); err != nil {
			return Secret{}, ReasonJudgeOutOfRange, "", nil
		}
	}
	s.Guidance = ls.Tags[TagGuidance]
	if reason := TagRules(TagSet{
		Type:         s.Type(),
		Owner:        s.Owner,
		Tier:         s.Tier,
		Requesters:   s.Requesters,
		Scopes:       s.Scopes,
		Admin:        s.Admin,
		MaxGrant:     s.MaxGrant,
		Guidance:     s.Guidance,
		BoundAccount: l.Configuration.ServiceAccounts[s.Name],
	}); reason != "" {
		return Secret{}, reason, "", nil
	}
	// Read after the rules that weigh the other tags: no rule of TagRules reads the project.
	// A misspelled key, and then a malformed tag, is the tag's own fault, refused before whether
	// the broker could check it.
	if misspelledProjectKey(ls.Tags) {
		return Secret{}, ReasonProjectTagMisspelled, "", nil
	}
	if raw, tagged := ls.Tags[TagProject]; tagged {
		if s.Project, err = ParseProject(raw); err != nil {
			return Secret{}, ReasonProjectMalformed, "", nil
		}
		if !l.Configuration.ProjectChecks {
			return Secret{}, ReasonProjectUnchecked, "", nil
		}
	}
	// The same place, for the same reason: no rule of TagRules reads it, and a value the broker
	// cannot read names no limit it could apply.
	if raw, tagged := ls.Tags[TagProjectChannels]; tagged {
		if raw != ProjectChannelsSlack {
			return Secret{}, ReasonProjectChannelsMalformed, "", nil
		}
		s.ProjectChannels = raw
	}
	// Read as written: only a profile's claim on this secret's name reads it (supersededBy), and a
	// value that is no profile's source matches none, so the name stays the stored secret's.
	s.SupersededBy = ls.Tags[TagSupersededBy]
	return s, "", "", nil
}

// namespaceFault is the namespace rule of the secret of name owned by owner, of the kind
// ownership, under declared, the namespaces the profiles file declares (Profiles.Namespaces),
// sorted: the reason and detail it is refused for, and "" for a secret the rule serves. It holds a
// stored secret (Loader.storedSecret) and a profile, whose owner is its source's (Profiles.serve),
// alike. Its rules, in their order:
//
//   - an uppercase name has no namespace, and takes no rule;
//   - a dotted name's namespace is its second label (Dotted.Namespace), and a namespace the file
//     declares takes any owner, the one infrastructure code gives it;
//   - a namespace the file does not declare is a person's, the local part of the owner's email,
//     so an owner that is no person, shared, a service or a group, is ReasonNamespaceUndeclared.
//     It is weighed first, since the loader cannot tell a person's namespace from one the file
//     left out: github.bob owned by shared is refused as slack.spend is;
//   - a person whose email's local part is not the namespace is ReasonNamespaceOwnerMismatch. A
//     person whose local part is no label, such as first.last@example.com, owns no namespace,
//     since every namespace is a label.
func namespaceFault(name, owner string, ownership ownerKind, declared []string) (reason, detail string) {
	dotted, err := ParseDotted(name)
	if err != nil {
		// The one other form a name the policy serves takes is the uppercase one, which has no
		// namespace.
		return "", ""
	}
	namespace := dotted.Namespace
	if _, held := slices.BinarySearch(declared, namespace); held {
		return "", ""
	}
	const personal = "the namespace %s is not one the profiles file declares, so it is "
	if ownership != ownerPerson {
		return ReasonNamespaceUndeclared, fmt.Sprintf(personal+"a person's, and its owner %s is no person", namespace, owner)
	}
	if local, _, _ := strings.Cut(owner, "@"); local != namespace {
		return ReasonNamespaceOwnerMismatch, fmt.Sprintf(personal+"the namespace of the person whose email's local part is %s, and its owner is %s", namespace, namespace, owner)
	}
	return "", ""
}

// misspelledProjectKey reports whether tags hold a key that is not TagProject or
// TagProjectChannels as written but is one of them once both are read without case and without
// any character that is not a letter or a digit (ReasonProjectTagMisspelled).
func misspelledProjectKey(tags map[string]string) bool {
	fold := func(key string) string {
		return strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				return r
			case r >= 'A' && r <= 'Z':
				return r + ('a' - 'A')
			}
			return -1
		}, key)
	}
	for key := range tags {
		if key == TagProject || key == TagProjectChannels {
			continue
		}
		if folded := fold(key); folded == fold(TagProject) || folded == fold(TagProjectChannels) {
			return true
		}
	}
	return false
}
