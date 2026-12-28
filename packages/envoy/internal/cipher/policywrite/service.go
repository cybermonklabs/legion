package policywrite

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// DefaultWindow is how far back a dry run reads the decisions it replays: the 30 days the
// decision records are kept for.
const DefaultWindow = 30 * 24 * time.Hour

// DefaultExpiry is how long a pending change waits for its confirmation: a dry-run report older
// than a day no longer describes the records it read.
const DefaultExpiry = 24 * time.Hour

// hooks are the seams the checks build their controls on; production leaves every one false or
// nil. They are package-private on purpose: no exported field, no setting and no environment of a
// deployment skips a check, and only a test binary of this package reaches them (export_test.go).
// Each one names the build a check requires to fail, so the check proves that the production
// path, and not something before it, is what refuses.
type hooks struct {
	// SkipCedarValidation drops cedarpolicy.ParsePolicy and CheckAnnotations from the save path
	// (TestCedarValidationRefusesFaultyPoliciesOnSaves).
	SkipCedarValidation bool
	// SkipProfileChecks drops today's profile checks (TestProfileWriteRunsTodaysChecks).
	SkipProfileChecks bool
	// SkipProfileMoved drops the refusal of a profile whose credential changed
	// (TestProfileMoveRefused).
	SkipProfileMoved bool
	// SkipStoredOwnerCheck drops the creation rule's reading of the stored secret's owner tag
	// (TestCreateRowOnlyForTheSecretsOwnOwner).
	SkipStoredOwnerCheck bool
	// ApplyWithoutApprovals applies a confirmed change before the owners it waits for have
	// approved (TestControlAppliesANonOwnersChangeEarly).
	ApplyWithoutApprovals bool
	// OmitRequestDecisions leaves the recorded request decisions out of the report, and
	// ListEveryRequestDecision lists each of them whether its answer changed or not: the two controls
	// of the report.
	OmitRequestDecisions     bool
	ListEveryRequestDecision bool
	// IgnoreDropCounts reads a window that dropped records as complete
	// (TestDryRunUnknownWhenRecordsDropped).
	IgnoreDropCounts bool
	// SkipAdminRules drops the two rules of an admin credential that no row carries
	// (TestAdminCredentialKeepsItsRequesters, TestAdminCredentialKeepsItsGrantCap).
	SkipAdminRules bool
	// BeforeTransaction runs after the caller's session has been read and before the write
	// transaction opens, which is where a sign-out lands in
	// TestSignOutBeforeTransactionAppliesNothing.
	BeforeTransaction func(ctx context.Context)
}

// Service is the write path. Every field but Store and BrowserSession has a default that makes a
// test rig work; the boot fills them all.
type Service struct {
	Store *store.Store
	// Kinds answers the deployment's proxy kind definitions, which no conversion moves and
	// which a profile's checks read (policy.ProfileServedAs).
	Kinds func() policy.Profiles
	// Services answers the services BROKER_SERVICES and BROKER_VM_SERVICES register, which a
	// profile's requesters may name and an owner may not.
	Services func() []string
	// Groups reads group membership live, for every approval and every authority check.
	Groups func(ctx context.Context) (record.Groups, error)
	// StoredSecret reads the stored secret of a credential name: its owner tag for the creation rule,
	// and the address, type and App id that a new row is written with and that no person's file may
	// set.
	StoredSecret StoredCredential
	// BrowserSession is the sign-in the page authenticated, which Confirm and Approve hand to the
	// store to hold inside the write transaction. A caller with no browser session, which is every
	// JSON and machine-login caller, neither confirms nor approves.
	BrowserSession func(ctx context.Context) (store.BrowserSessionRef, bool)
	// ReadGroup reads the members of one group the deployment's wanted list need not hold, and
	// keeps it wanted (groups.Reader.ReadNamed). A change that hands a credential to a group
	// nobody has named in a tag, a policy or a roster waits for a group whose members nothing has
	// read, and without this nobody could approve for it. An error refuses the call that needed
	// it; only the owners of a pending change are ever read this way.
	ReadGroup func(ctx context.Context, address string) error
	// RequesterOf is whom each of sessions is decided as, by enrollment id, which the dry run asks
	// its cases about: requests.(*Machine).RequesterOf, built by the one function every release of a
	// credential is built by. The value of a session is the credentials its cases are decided on,
	// before the change and after it, whose projects its project facts must cover. unread is why a
	// session has no requester or, where it has one, why that one lacks its project facts. Without
	// RequesterOf a dry run compares nothing and the proposal fails, since an enrollment's stored
	// owner is another string for a pod and carries no person, no service, no withheld name and no
	// restriction.
	RequesterOf func(ctx context.Context, sessions map[string][]policyrev.CredentialAttributes) (requesters map[string]policy.Requester, unread map[string]error)
	// Candidate is the revision a confirmed change commits: (*policy.Current).PolicyChangeCandidate,
	// which computes it by the function a load does, so that the revision records what the new rows
	// serve and its audit names each served policy that changed. It is refused where this process's
	// listing or configuration is not the head's. Without it no change is confirmed.
	Candidate func(ctx context.Context, head policyrev.Head, policies policy.CredentialPolicies) (policyrev.Candidate, error)
	// Unconverted answers whether this broker still serves the rules from before the policy store:
	// (*policy.Set).Unconverted, true only while no conversion has committed. Until one has, there
	// is no policy to change, and one written row would move every GitHub App at once, with no
	// comparison and no conversion behind it — any row at all counts as converted to the load. An
	// empty conversion counts, and after it changes are allowed. A service without it changes
	// nothing, since it cannot tell whether it has a policy store to write to.
	Unconverted func(ctx context.Context) (bool, error)
	// ConfirmURL is where a change waits for its author's confirmation.
	ConfirmURL func(id uuid.UUID) string
	Now        func() time.Time
	Window     time.Duration
	Expiry     time.Duration
	hooks      hooks
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) window() time.Duration {
	if s.Window != 0 {
		return s.Window
	}
	return DefaultWindow
}

func (s *Service) expiry() time.Duration {
	if s.Expiry != 0 {
		return s.Expiry
	}
	return DefaultExpiry
}

func (s *Service) kinds() policy.Profiles {
	if s.Kinds == nil {
		return policy.Profiles{}
	}
	return s.Kinds()
}

func (s *Service) services() []string {
	if s.Services == nil {
		return nil
	}
	return s.Services()
}

// groups answers who is in a group. Inside a confirmation's transaction it is the answer that the check
// before it got, which still reads each membership when asked: a new one takes the policy at the head, and
// that needs a second connection of the pool.
func (s *Service) groups(ctx context.Context) (record.Groups, error) {
	if s.Groups == nil {
		return nil, nil
	}
	kept, keeps := ctx.Value(keptReads{}).(*confirmReads)
	if keeps && kept.grouped && !readsGroups(ctx) {
		return kept.groups, nil
	}
	groups, err := s.Groups(ctx)
	if keeps && err == nil {
		kept.groups, kept.grouped = groups, true
	}
	return groups, err
}

// lockedTx is the key of the apply transaction in the context of the checks that run inside it.
type lockedTx struct{}

// policyRows is where a check reads the policy store: the apply transaction inside one, else the pool.
func (s *Service) policyRows(ctx context.Context) store.PolicyQueryer {
	if tx, held := ctx.Value(lockedTx{}).(pgx.Tx); held {
		return tx
	}
	return s.Store.Pool
}

func (s *Service) confirmURL(id uuid.UUID) string {
	if s.ConfirmURL == nil {
		return "/policy/changes/" + id.String()
	}
	return s.ConfirmURL(id)
}

// Problem is one item a validation refused, as the API answers it.
type Problem struct {
	Item   string `json:"item"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// Refusal is a refusal of the write path, which the API and the page read through PolicyRefusal
// without importing this package.
type Refusal struct {
	Status   int
	Code     string
	Detail   string
	Problems []Problem
	// Items are the items the author may not administer (403 POLICY_NOT_ADMINISTERED).
	Items []string
}

func (r *Refusal) Error() string {
	if len(r.Problems) == 1 {
		return fmt.Sprintf("%s: %s: %s", r.Code, r.Problems[0].Reason, r.Problems[0].Detail)
	}
	return r.Code + ": " + r.Detail
}

// PolicyRefusal is the status, code and detail an answer carries. The API adds the problems and
// the items from the Refusal itself.
func (r *Refusal) PolicyRefusal() (int, string, string) { return r.Status, r.Code, r.Detail }

// Reasons the validation gives for an item it refuses. Each one is a rule of the policy store, and
// a reader of a refusal gets the rule, not a sentence about Cedar.
const (
	ReasonPrivateKindInvalid      = "private-kind-invalid"
	ReasonPrivateKindWay          = "private-kind-way"
	ReasonPrivateKindRemoved      = "private-kind-removed"
	ReasonKindMissing             = "kind-missing"
	ReasonKindAmbiguous           = "kind-ambiguous"
	ReasonAdminRequesters         = "admin-requesters"
	ReasonMaxGrantRequired        = "max-grant-required"
	ReasonBindingProfileReserved  = "binding-profile-reserved"
	ReasonProfileInvalid          = "profile-invalid"
	ReasonProfileNameIsCredential = "profile-name-is-credential"
	ReasonProfileNameMinted       = "profile-name-minted"
	ReasonProfileMoved            = "profile-moved"
	ReasonCredentialNotConverted  = "credential-not-converted"
	ReasonPolicyInvalid           = "policy-invalid"
	ReasonCredentialInvalid       = "credential-invalid"
	ReasonOwnerNotPersonOrGroup   = "owner-not-person-or-group"
	ReasonProjectFactsUnresolved  = "project-facts-unresolved"
	ReasonCreateNotOwner          = "credential-create-not-owner"
	ReasonFileInvalid             = "file-invalid"
	ReasonUnknownItem             = "unknown-item"
	ReasonRowProvenanceReserved   = "row-provenance-reserved"
	ReasonCredentialRowReferenced = "credential-row-referenced"
	ReasonPolicyCoversNothing     = "policy-covers-nothing"
	ReasonCredentialStoreFact     = "credential-store-fact"
	ReasonProxyHostNotApproved    = "proxy-host-not-approved"
	ReasonProfileNeedsProxy       = "profile-needs-proxy"
)

func invalid(problems ...Problem) *Refusal {
	return &Refusal{Status: http.StatusBadRequest, Code: "POLICY_INVALID", Detail: problems[0].Reason, Problems: problems}
}

func problem(item, key, reason, format string, args ...any) Problem {
	return Problem{Item: item + " " + key, Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

func notAdministered(reason, detail string, items ...string) *Refusal {
	slices.Sort(items)
	return &Refusal{Status: http.StatusForbidden, Code: "POLICY_NOT_ADMINISTERED", Detail: reason + ": " + detail, Items: slices.Compact(items)}
}

func refuse(status int, code, detail string) *Refusal {
	return &Refusal{Status: status, Code: code, Detail: detail}
}

// converted refuses every way of changing policy until a conversion has committed. It is asked
// before any other check of an entry point, and again under the head's lock at the commit, where
// the fact is read from the store in that transaction: a proposal made before the conversion must
// not land because the answer was read a moment earlier.
func (s *Service) converted(ctx context.Context) error {
	if s.Unconverted == nil {
		return refuse(http.StatusConflict, "POLICY_NOT_CONVERTED",
			"this broker cannot say whether its policy store has been turned on, so it changes nothing")
	}
	unconverted, err := s.Unconverted(ctx)
	if err != nil {
		return err
	}
	if unconverted {
		return notConverted()
	}
	return nil
}

// notConverted is the one refusal, in the words a person reads.
func notConverted() *Refusal {
	return refuse(http.StatusConflict, "POLICY_NOT_CONVERTED",
		"this broker still serves the rules from before the policy store, so there is no policy to change yet; an operator turns the policy store on")
}

// proposal is one change checked against the revision it was made on: the rows it leaves, the
// items it touches and the snapshot those rows compile to.
type proposal struct {
	change policyrev.PolicyChange
	base   policyrev.Rows
	next   policyrev.Rows
	items  []policyrev.RowKey
	// current is the revision the change was made on, compiled, and snapshot the revision it
	// would leave. The authority is read on current and the dry run on both.
	current  *cedarpolicy.Snapshot
	snapshot *cedarpolicy.Snapshot
	// digest is the identity of the rows the change leaves, which the revision it commits holds.
	digest string
	// notCreated is each new credential whose stored secret is not the author's to write a row of,
	// as storeFacts read it. Its facts were not held to the store, so created refuses it whatever a
	// second read of the owner tag says.
	notCreated map[string]bool
}

// Propose checks a file against the current revision, dry-runs it and records it pending. It
// writes no policy row: only the author's browser confirmation does.
func (s *Service) Propose(ctx context.Context, author, via string, file policyfile.File) (policyfile.Change, error) {
	if err := s.converted(ctx); err != nil {
		return policyfile.Change{}, err
	}
	author = record.CanonicalLogin(author)
	switch via {
	case "page", "command", "api", "file":
	default:
		return policyfile.Change{}, invalid(Problem{Item: "file", Reason: ReasonFileInvalid, Detail: "via must be page, command, api or file"})
	}
	if author == "" {
		return policyfile.Change{}, refuse(http.StatusForbidden, "POLICY_AUTHOR_UNKNOWN", "a policy change needs the person proposing it")
	}
	head, err := s.Store.PolicyHead(ctx)
	if err != nil {
		return policyfile.Change{}, err
	}
	change, refusal := changeOfFile(author, via, file)
	if refusal != nil {
		return policyfile.Change{}, refusal
	}
	p, err := s.prepare(ctx, head, change)
	if err != nil {
		return policyfile.Change{}, err
	}
	if p.digest == p.current.Digest() {
		return policyfile.Change{}, refuse(http.StatusConflict, "POLICY_NO_CHANGE", "this change leaves the policy exactly as it is")
	}
	report, hash, err := s.dryRun(ctx, head, p)
	if err != nil {
		return policyfile.Change{}, err
	}
	owners, err := s.ownersWaiting(ctx, p, nil, hash)
	if err != nil {
		return policyfile.Change{}, err
	}
	now := s.now()
	rec := store.PolicyChangeRecord{ID: uuid.New(), Change: p.change, BaseRevision: head.Revision,
		Report: report, ReportHash: hash, ExpiresAt: now.Add(s.expiry())}
	if err := s.Store.CreatePolicyChange(ctx, rec); err != nil {
		return policyfile.Change{}, err
	}
	rec.State, rec.CreatedAt = "pending", now
	return s.view(rec, head.Revision, owners), nil
}

// Get is this package's own read of a change, by id alone. Every read on behalf of a person goes
// through View.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (policyfile.Change, error) {
	rec, err := s.Store.PolicyChange(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return policyfile.Change{}, policyfile.ErrChangeNotFound
		}
		return policyfile.Change{}, err
	}
	head, err := s.Store.PolicyHead(ctx)
	if err != nil {
		return policyfile.Change{}, err
	}
	owners, err := s.ownersOfRecord(ctx, rec)
	if err != nil {
		return policyfile.Change{}, err
	}
	return s.view(rec, head.Revision, owners), nil
}

// View answers the change to its author and to an owner it waits for, a group owner's member read
// live, and gives everyone else exactly the answer an id that does not exist gets, so no viewer
// learns that a change they may not see exists.
func (s *Service) View(ctx context.Context, id uuid.UUID, viewer string) (policyfile.Change, error) {
	change, err := s.Get(ctx, id)
	if err != nil {
		return policyfile.Change{}, err
	}
	viewer = record.CanonicalLogin(viewer)
	if viewer == "" {
		return policyfile.Change{}, policyfile.ErrChangeNotFound
	}
	if viewer == record.CanonicalLogin(change.Author) {
		return change, nil
	}
	groups, err := s.groups(ctx)
	if err != nil {
		return policyfile.Change{}, err
	}
	for _, owner := range change.OwnersWaiting {
		admits, err := s.ownerAdmits(ctx, groups, owner, viewer)
		if err != nil {
			return policyfile.Change{}, err
		}
		if admits {
			return change, nil
		}
	}
	for _, approval := range change.Approvals {
		admits, err := s.ownerAdmits(ctx, groups, approval.Owner, viewer)
		if err != nil {
			return policyfile.Change{}, err
		}
		if admits {
			return change, nil
		}
	}
	return policyfile.Change{}, policyfile.ErrChangeNotFound
}

// Confirm applies a pending change on its author's browser confirmation. The session is read
// before the transaction and held as its first statement, so a sign-out between the page's
// authentication and the transaction leaves nothing written.
func (s *Service) Confirm(ctx context.Context, id uuid.UUID, author, reportHash string) (policyrev.Head, error) {
	if err := s.converted(ctx); err != nil {
		return policyrev.Head{}, err
	}
	session, err := s.session(ctx, author)
	if err != nil {
		return policyrev.Head{}, err
	}
	rec, err := s.Store.PolicyChange(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return policyrev.Head{}, policyfile.ErrChangeNotFound
		}
		return policyrev.Head{}, err
	}
	if rec.State != "pending" {
		return policyrev.Head{}, refuse(http.StatusConflict, "POLICY_CHANGE_NOT_PENDING", "this change is "+rec.State)
	}
	if reportHash == "" || reportHash != rec.ReportHash {
		return policyrev.Head{}, refuse(http.StatusConflict, "POLICY_REPORT_STALE", "confirm the change with the hash of the report it was proposed with")
	}
	head, err := s.Store.PolicyHead(ctx)
	if err != nil {
		return policyrev.Head{}, err
	}
	if head.Revision != rec.BaseRevision {
		return policyrev.Head{}, refuse(http.StatusConflict, "POLICY_REPORT_STALE",
			"the policy revision moved to "+head.RevisionString()+" after this change was proposed; propose it again")
	}
	ctx = keepingReads(ctx)
	p, err := s.prepare(ctx, head, rec.Change)
	if err != nil {
		return policyrev.Head{}, err
	}
	if err := s.approved(ctx, p, rec.Approvals, reportHash); err != nil {
		return policyrev.Head{}, err
	}
	if s.Candidate == nil {
		return policyrev.Head{}, errors.New("the write path cannot build the revision this change commits")
	}
	candidate, err := s.Candidate(ctx, head, p.snapshot)
	if err != nil {
		return policyrev.Head{}, confirmError(err)
	}
	if s.hooks.BeforeTransaction != nil {
		s.hooks.BeforeTransaction(ctx)
	}
	applied, err := s.Store.ApplyPolicyChange(ctx, id, session, candidate, func(tx pgx.Tx, locked policyrev.Head) error {
		return s.recheck(ctx, tx, id, locked)
	})
	if err != nil {
		return policyrev.Head{}, confirmError(err)
	}
	return applied, nil
}

// recheck runs the authority and the approvals again under the head's lock, so a change applies
// only on what holds at the moment it is written: group membership is read live, and a credential
// row's creation is checked against the stored secret's owner tag as Confirm read it a moment earlier.
func (s *Service) recheck(ctx context.Context, tx pgx.Tx, id uuid.UUID, head policyrev.Head) error {
	ctx = context.WithValue(underTheHeadsLock(ctx), lockedTx{}, tx)
	// Read in this transaction, under the head's lock, and never from a set somebody read before
	// it: a proposal made while the broker was unconverted must not land because the conversion
	// committed in between, or because an answer from a moment earlier said it had.
	var converted bool
	if err := tx.QueryRow(ctx, convertedQuery).Scan(&converted); err != nil {
		return err
	}
	if !converted {
		return notConverted()
	}
	rec, err := store.ReadPolicyChange(ctx, tx, id)
	if err != nil {
		return err
	}
	base, err := store.ReadPolicyRows(ctx, tx, head.Revision)
	if err != nil {
		return err
	}
	p, err := s.check(ctx, head, base, rec.Change)
	if err != nil {
		return err
	}
	return s.approved(ctx, p, rec.Approvals, rec.ReportHash)
}

// Approve records one owner's approval of a pending change, as the person the browser session
// holds. The store records that session's login as the approver; no caller supplies one.
func (s *Service) Approve(ctx context.Context, id uuid.UUID, approver, reportHash string) error {
	if err := s.converted(ctx); err != nil {
		return err
	}
	session, err := s.session(ctx, approver)
	if err != nil {
		return err
	}
	change, err := s.View(ctx, id, session.Login)
	if err != nil {
		return err
	}
	if change.State != "pending" {
		return refuse(http.StatusConflict, "POLICY_CHANGE_NOT_PENDING", "this change is "+change.State)
	}
	if reportHash == "" || reportHash != change.ReportHash {
		return refuse(http.StatusConflict, "POLICY_REPORT_STALE", "approve the change with the hash of the report it shows")
	}
	groups, err := s.groups(ctx)
	if err != nil {
		return err
	}
	owner := ""
	for _, waiting := range change.OwnersWaiting {
		admits, err := s.ownerAdmits(ctx, groups, waiting, session.Login)
		if err != nil {
			return err
		}
		if admits {
			owner = waiting
			break
		}
	}
	if owner == "" {
		return notAdministered("not-an-owner", "this change waits for no owner you are")
	}
	if s.hooks.BeforeTransaction != nil {
		s.hooks.BeforeTransaction(ctx)
	}
	return confirmError(s.Store.ApprovePolicyChange(ctx, id, session, owner, reportHash))
}

// Withdraw ends a pending change at its author's or an owner's word. It carries no browser
// session: it writes no policy row.
func (s *Service) Withdraw(ctx context.Context, id uuid.UUID, by string) error {
	change, err := s.View(ctx, id, by)
	if err != nil {
		return err
	}
	if change.State != "pending" {
		return refuse(http.StatusConflict, "POLICY_CHANGE_NOT_PENDING", "this change is "+change.State)
	}
	return s.Store.WithdrawPolicyChange(ctx, id)
}

// Export is the policy file of one revision, the head's where revision is 0. It carries no
// provenance of the conversion: that is Cipher's own record of what a profile was converted from
// (policyfile.File.ForExport).
func (s *Service) Export(ctx context.Context, revision int64) (policyfile.File, error) {
	if revision < 0 {
		return policyfile.File{}, refuse(http.StatusBadRequest, "POLICY_REVISION_INPUT", "a revision is a positive decimal number")
	}
	if revision == 0 {
		head, err := s.Store.PolicyHead(ctx)
		if err != nil {
			return policyfile.File{}, err
		}
		revision = head.Revision
	}
	rows, err := store.ReadPolicyRows(ctx, s.Store.Pool, revision)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return policyfile.File{}, refuse(http.StatusNotFound, "POLICY_REVISION_NOT_FOUND", "no policy revision "+strconv.FormatInt(revision, 10))
		}
		return policyfile.File{}, err
	}
	return fileOfRows(revision, rows), nil
}

// session reads the browser session the page authenticated. A login the caller names that is not
// the session's is refused: what Cipher records is the person the session holds, so a call whose
// argument names anyone else is a call about the wrong person.
func (s *Service) session(ctx context.Context, login string) (store.BrowserSessionRef, error) {
	if s.BrowserSession == nil {
		return store.BrowserSessionRef{}, refuse(http.StatusForbidden, "POLICY_BROWSER_SESSION_REQUIRED",
			"confirming and approving a policy change is done in a browser, signed in to Cipher")
	}
	ref, ok := s.BrowserSession(ctx)
	if !ok || ref.Login == "" {
		return store.BrowserSessionRef{}, refuse(http.StatusForbidden, "POLICY_BROWSER_SESSION_REQUIRED",
			"confirming and approving a policy change is done in a browser, signed in to Cipher")
	}
	ref.Login = record.CanonicalLogin(ref.Login)
	if named := record.CanonicalLogin(login); named != "" && named != ref.Login {
		return store.BrowserSessionRef{}, refuse(http.StatusForbidden, "POLICY_SESSION_LOGIN_DIFFERS",
			"this request names "+named+" and its browser session is "+ref.Login)
	}
	return ref, nil
}

// confirmError gives the store's own refusals the form the page and the API answer.
func confirmError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrPolicyChangeNotAuthor):
		return refuse(http.StatusForbidden, "POLICY_NOT_AUTHOR", "only the person who proposed a change confirms it")
	case errors.Is(err, store.ErrBrowserSessionEnded):
		return refuse(http.StatusForbidden, "POLICY_BROWSER_SESSION_REQUIRED", "this browser session has ended; sign in again")
	case errors.Is(err, store.ErrPolicyChangeNotPending):
		return refuse(http.StatusConflict, "POLICY_CHANGE_NOT_PENDING", "this change is no longer pending")
	case errors.Is(err, store.ErrPolicyReportMismatch):
		return refuse(http.StatusConflict, "POLICY_REPORT_STALE", "the change's report hash has moved")
	case errors.Is(err, store.ErrPolicyNoChange):
		return refuse(http.StatusConflict, "POLICY_NO_CHANGE", "this change leaves the policy as it is")
	case errors.Is(err, policyrev.ErrHeadMoved):
		return refuse(http.StatusConflict, "POLICY_REPORT_STALE", "the policy revision moved; propose the change again")
	case errors.Is(err, policyrev.ErrConfiguration):
		return refuse(http.StatusConflict, "POLICY_CONFIGURATION_MOVED", "the deployment's profile generation or configuration moved; propose the change again")
	default:
		return err
	}
}

// prepare reads the rows of head and checks change against them.
func (s *Service) prepare(ctx context.Context, head policyrev.Head, change policyrev.PolicyChange) (*proposal, error) {
	base, err := store.ReadPolicyRows(ctx, s.Store.Pool, head.Revision)
	if err != nil {
		return nil, err
	}
	return s.check(ctx, head, base, change)
}

// check is the validation in its order, then the authority. It answers the proposal the change
// leaves, so a caller compiles and dry-runs exactly what it checked.
func (s *Service) check(ctx context.Context, head policyrev.Head, base policyrev.Rows, change policyrev.PolicyChange) (*proposal, error) {
	p := &proposal{change: change, base: base}
	if err := s.validate(ctx, p); err != nil {
		return nil, err
	}
	current, err := cedarpolicy.NewSnapshot(head.Revision, p.base)
	if err != nil {
		return nil, fmt.Errorf("compile the policy rows of revision %d: %w", head.Revision, err)
	}
	snapshot, digest, err := s.snapshotOf(head.Revision, p.next)
	if err != nil {
		return nil, err
	}
	p.current, p.snapshot, p.digest = current, snapshot, digest
	if err := s.adminRules(p); err != nil {
		return nil, err
	}
	if err := s.administers(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// snapshotOf compiles the rows a change leaves and answers their identity. Compiling a policy
// validates it, so the control that drops the Cedar validation from the save path
// (SkipCedarValidation) drops it here too: the policies that do not validate are left out of the
// compiled snapshot, and the identity is still taken from every row the change leaves, so the
// change reaches the revision with its rows stored, which is what that control must show a build
// without the validation doing.
func (s *Service) snapshotOf(revision int64, rows policyrev.Rows) (*cedarpolicy.Snapshot, string, error) {
	snapshot, err := cedarpolicy.NewSnapshot(revision, rows)
	if err == nil {
		return snapshot, snapshot.Digest(), nil
	}
	if !s.hooks.SkipCedarValidation {
		return nil, "", invalid(Problem{Item: "file", Reason: ReasonPolicyInvalid, Detail: err.Error()})
	}
	kept := rows
	kept.Policies = slices.DeleteFunc(slices.Clone(rows.Policies), func(row policyrev.PolicyRow) bool {
		_, err := cedarpolicy.ParsePolicy(row.ID, row.Text)
		return err != nil
	})
	// The identity is every row the change leaves, the policies left out of the snapshot
	// included: a control that stored a faulty policy under the identity of the rows without it
	// would commit a revision whose identity denies what it holds, and would be refused as no
	// change at all.
	served, err := cedarpolicy.NewSnapshot(revision, kept)
	if err != nil {
		return nil, "", err
	}
	_, digest, err := policy.CanonicalDigest(rows)
	if err != nil {
		return nil, "", err
	}
	return served, strings.TrimPrefix(digest, "sha256:"), nil
}

// view is the change as a person reads it.
func (s *Service) view(rec store.PolicyChangeRecord, current int64, owners []string) policyfile.Change {
	change := policyfile.Change{
		ID: rec.ID, State: rec.State, Author: rec.Change.Author, Via: rec.Change.Via,
		BaseRevision: rec.BaseRevision, CurrentRevision: current, AppliedRevision: rec.AppliedRevision,
		File: fileOfChange(rec.Change), ReportHash: rec.ReportHash, Report: rec.Report,
		ConfirmURL: s.confirmURL(rec.ID), OwnersWaiting: owners, ExpiresAt: rec.ExpiresAt,
	}
	if change.OwnersWaiting == nil {
		change.OwnersWaiting = []string{}
	}
	for _, a := range rec.Approvals {
		change.Approvals = append(change.Approvals, policyfile.Approval{Owner: a.Owner, Approver: a.Approver, ReportHash: a.ReportHash, At: a.At})
	}
	return change
}

// ownersOfRecord is the owners a recorded change still waits for, read against the current
// revision. A change that is no longer pending waits for nobody.
func (s *Service) ownersOfRecord(ctx context.Context, rec store.PolicyChangeRecord) ([]string, error) {
	if rec.State != "pending" {
		return nil, nil
	}
	head, err := s.Store.PolicyHead(ctx)
	if err != nil {
		return nil, err
	}
	base, err := store.ReadPolicyRows(ctx, s.Store.Pool, head.Revision)
	if err != nil {
		return nil, err
	}
	p := &proposal{change: rec.Change, base: base}
	// A change whose content the current revision refuses still waits for the owners of the items
	// it names: the page must say whose word it needs, and a refusal is what the confirmation
	// answers. So no name is asked of the secret store here, which may be away.
	if err := s.validate(withoutNameReads(ctx), p); err != nil {
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			return nil, err
		}
	}
	return s.ownersWaiting(ctx, p, rec.Approvals, rec.ReportHash)
}

// changeOfFile is the change a policy file asks for. It derives nothing from the file but its
// rows: a policy's effect and the credentials its scope covers are the validator's to read from
// the Cedar text.
func changeOfFile(author, via string, file policyfile.File) (policyrev.PolicyChange, *Refusal) {
	change := policyrev.PolicyChange{Author: author, Via: via}
	if file.Format != "" && file.Format != policyfile.Format {
		return change, invalid(Problem{Item: "file", Reason: ReasonFileInvalid, Detail: "format must be " + policyfile.Format})
	}
	if file.Revision != "" {
		return change, invalid(Problem{Item: "file", Reason: ReasonFileInvalid, Detail: "revision belongs only in an export"})
	}
	change.Put.Credentials = slices.Clone(file.Credentials)
	change.Put.Profiles = slices.Clone(file.Profiles)
	for _, row := range file.Profiles {
		if row.ConvertedDigest != "" || row.ConvertedContent != "" {
			return change, invalid(problem("profile", row.Name, ReasonRowProvenanceReserved,
				"converted_digest and converted_content are Cipher's own record of what a profile was converted from"))
		}
	}
	for _, p := range file.Policies {
		change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{ID: p.ID, Text: p.Text})
	}
	for _, name := range file.Remove.Credentials {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "credential", Key: name})
	}
	for _, name := range file.Remove.Profiles {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "profile", Key: name})
	}
	for _, id := range file.Remove.Policies {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "policy", Key: id})
	}
	return change, nil
}

// fileOfChange is the proposed content as the file format writes it.
func fileOfChange(change policyrev.PolicyChange) policyfile.File {
	file := policyfile.File{Format: policyfile.Format, Credentials: change.Put.Credentials, Profiles: change.Put.Profiles}
	for _, row := range change.Put.Policies {
		file.Policies = append(file.Policies, policyfile.Policy{ID: row.ID, Text: row.Text})
	}
	for _, key := range change.Removed {
		switch key.Item {
		case "credential":
			file.Remove.Credentials = append(file.Remove.Credentials, key.Key)
		case "profile":
			file.Remove.Profiles = append(file.Remove.Profiles, key.Key)
		case "policy":
			file.Remove.Policies = append(file.Remove.Policies, key.Key)
		}
	}
	return file.ForExport()
}

// fileOfRows is one revision's rows as an owner reads and reapplies them.
func fileOfRows(revision int64, rows policyrev.Rows) policyfile.File {
	file := policyfile.File{Format: policyfile.Format, Revision: strconv.FormatInt(revision, 10),
		Credentials: rows.Credentials, Profiles: rows.Profiles}
	for _, row := range rows.Policies {
		file.Policies = append(file.Policies, policyfile.Policy{ID: row.ID, Text: row.Text})
	}
	return file.ForExport()
}

// applyChange is rows with change applied: a put replaces the row of its key, a removal takes it
// out, and each list stays sorted by key.
func applyChange(rows policyrev.Rows, change policyrev.PolicyChange) policyrev.Rows {
	credentials := map[string]policyrev.CredentialRow{}
	profiles := map[string]policyrev.ProfileRow{}
	policies := map[string]policyrev.PolicyRow{}
	for _, row := range rows.Credentials {
		credentials[row.Name] = row
	}
	for _, row := range rows.Profiles {
		profiles[row.Name] = row
	}
	for _, row := range rows.Policies {
		policies[row.ID] = row
	}
	for _, row := range change.Put.Credentials {
		credentials[row.Name] = row
	}
	for _, row := range change.Put.Profiles {
		profiles[row.Name] = row
	}
	for _, row := range change.Put.Policies {
		policies[row.ID] = row
	}
	for _, key := range change.Removed {
		switch key.Item {
		case "credential":
			delete(credentials, key.Key)
		case "profile":
			delete(profiles, key.Key)
		case "policy":
			delete(policies, key.Key)
		}
	}
	next := policyrev.Rows{
		Credentials: make([]policyrev.CredentialRow, 0, len(credentials)),
		Profiles:    make([]policyrev.ProfileRow, 0, len(profiles)),
		Policies:    make([]policyrev.PolicyRow, 0, len(policies)),
	}
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		next.Credentials = append(next.Credentials, credentials[name])
	}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		next.Profiles = append(next.Profiles, profiles[name])
	}
	for _, id := range slices.Sorted(maps.Keys(policies)) {
		next.Policies = append(next.Policies, policies[id])
	}
	return next
}

// items are the keys a change touches, sorted, each once.
func itemsOf(change policyrev.PolicyChange) []policyrev.RowKey {
	items := make([]policyrev.RowKey, 0, len(change.Put.Credentials)+len(change.Put.Profiles)+len(change.Put.Policies)+len(change.Removed))
	for _, row := range change.Put.Credentials {
		items = append(items, policyrev.RowKey{Item: "credential", Key: row.Name})
	}
	for _, row := range change.Put.Profiles {
		items = append(items, policyrev.RowKey{Item: "profile", Key: row.Name})
	}
	for _, row := range change.Put.Policies {
		items = append(items, policyrev.RowKey{Item: "policy", Key: row.ID})
	}
	items = append(items, change.Removed...)
	slices.SortFunc(items, func(a, b policyrev.RowKey) int {
		return cmp.Or(cmp.Compare(a.Item, b.Item), cmp.Compare(a.Key, b.Key))
	})
	return slices.Compact(items)
}

// ownerAdmits reports whether login is the owner: that person, or a member of that group read
// live. A group the deployment lists nowhere — a tag, a policy, a roster — is read on demand
// through ReadGroup, since a change that hands a credential to a new group would otherwise find
// nobody a member of it and could be approved by no one. Only the owners of a pending change are
// ever read this way.
//
// A group that cannot be read refuses. It is never read as "not a member", which would tell an
// owner they are not one, and never as a member.
func (s *Service) ownerAdmits(ctx context.Context, groups record.Groups, owner, login string) (bool, error) {
	owner, login = record.CanonicalLogin(owner), record.CanonicalLogin(login)
	if owner == "" || login == "" {
		return false, nil
	}
	address, isGroup := record.GroupOf(owner)
	if !isGroup {
		return owner == login, nil
	}
	if _, _, fresh, held := record.GroupStanding(groups, owner, login); !held || !fresh {
		if !readsGroups(ctx) {
			// Under the head's lock: see underTheHeadsLock.
			return false, refuse(http.StatusServiceUnavailable, "POLICY_GROUP_UNREAD",
				"the members of "+owner+" were not read when this change was confirmed; confirm it again")
		}
		if s.ReadGroup == nil {
			return false, refuse(http.StatusServiceUnavailable, "POLICY_GROUP_UNREAD",
				"the members of "+owner+" could not be read, so Cipher cannot say who is one")
		}
		if err := s.ReadGroup(ctx, address); err != nil {
			return false, refuse(http.StatusServiceUnavailable, "POLICY_GROUP_UNREAD",
				"the members of "+owner+" could not be read, so Cipher cannot say who is one")
		}
	}
	return record.GroupAdmits(groups, owner, login), nil
}

// reportOf marshals the dry-run report; the hash the browser confirms with is its canonical
// digest.
func reportOf(v any) (json.RawMessage, string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	_, digest, err := policy.CanonicalDigest(v)
	if err != nil {
		return nil, "", err
	}
	return data, digest, nil
}

// ownerIs reports whether login is the owner by what has already been read: that person, or a
// member of that group as the deployment's own reads have it. The authority reads it this way,
// because the authority is read at the revision the change was made on, whose owners the
// deployment already wants; only the owners a pending change proposes need a read of their own.
func ownerIs(groups record.Groups, owner, login string) bool {
	owner, login = record.CanonicalLogin(owner), record.CanonicalLogin(login)
	if owner == "" || login == "" {
		return false
	}
	if _, isGroup := record.GroupOf(owner); isGroup {
		return record.GroupAdmits(groups, owner, login)
	}
	return owner == login
}

// noGroupRead marks a context that may read no group.
type noGroupRead struct{}

// underTheHeadsLock marks the context of the checks that run inside the apply transaction. That
// transaction holds the policy head, and a read of Directory or of the secret store there would hold it
// for as long as the read takes, with every decision and every other policy change waiting behind it. A
// stored secret is answered by what the confirmation read of it a moment earlier (storedSecret). The
// confirmation read the group outside the transaction too, so a group that goes stale in
// between refuses and the author confirms again. It asks the secret store for no name either
// (withoutNameReads). Nor does it take a second connection of the pool (groups, policyRows): the decisions
// that wait for the head can hold every other one, and each side would wait for the other until a deadline.
func underTheHeadsLock(ctx context.Context) context.Context {
	return context.WithValue(withoutNameReads(ctx), noGroupRead{}, true)
}

func readsGroups(ctx context.Context) bool {
	held, _ := ctx.Value(noGroupRead{}).(bool)
	return !held
}

// convertedQuery answers whether the store has converted, as policy's hasConverted does for the
// load and Set.Unconverted for the entry: a recorded conversion, or any live credential, profile or
// policy row. The check under the head's lock reads this and not the record alone, so it gives the
// same answer as the entry in every state, rows with no record among them.
const convertedQuery = `select exists (select 1 from policy_conversions)
	or exists (select 1 from cedar_credentials where removed_revision is null)
	or exists (select 1 from cedar_profiles where removed_revision is null)
	or exists (select 1 from cedar_policies where removed_revision is null)`
