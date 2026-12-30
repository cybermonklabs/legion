//go:build testhooks

package core

import (
	"container/list"
	"context"

	"sync"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AllowedProjectLoginForTest = AllowedProjectLogin

const AskReadersForTest = askReaders

const AuthBrokerTokenForTest = authBrokerToken

const AuthCookieForTest = authCookie

type AuthCredentialForTest = authCredential

const AuthHeaderForTest = authHeader

const AuthIAPForTest = authIAP

const AuthNoneForTest = authNone

const AuthPersonalTokenForTest = authPersonalToken

const AuthServiceTokenForTest = authServiceToken

const AuthSharedTokenForTest = authSharedToken

func AuthTimeCredentialForTest(v *AuthTime) authCredential { return v.credential }

type AuthTimeFieldsForTest struct {
	Seconds *metrics.Histogram
}

type AuthTimeForTest = AuthTime

type AuthTimeKeyForTest = AuthTimeKey

func AuthTimeMuForTest(v *AuthTime) *sync.Mutex { return &v.mu }

var AuthTimeNameForTest = (*AuthTime).Name

var AuthTimeObserveForTest = (*AuthTime).Observe

func AuthTimeOpenForTest(v *AuthTime) int { return v.open }

func AuthTimeSpentForTest(v *AuthTime) time.Duration { return v.spent }

var AuthTimeStartForTest = (*AuthTime).Start

var AuthTimeStopForTest = (*AuthTime).Stop

const BlockedByMemberForTest = blockedByMember

type BrokerSocketKeptForTest = BrokerSocketKept

var BrokerSocketKeptGetForTest = (*BrokerSocketKept).Get

type BrokerSocketKeptKeyForTest = BrokerSocketKeptKey

func CallerKindFactsBrowserLateOfForTest(v CallerKindFacts) bool { return v.BrowserLate }

const CredentialPersonalTokenForTest = credentialPersonalToken

const CredentialSharedTokenForTest = credentialSharedToken

const CredentialSignInForTest = CredentialSignIn

var ErrCredentialExpiredForTest = ErrCredentialExpired

type ForeignChildOpenErrorForTest = ForeignChildOpenError

type ForeignChildOpenForTest = foreignChildOpen

var HoldLegionIssueToSightForTest = holdLegionIssueToSight

type IssueWaitsInputFieldsForTest struct {
	Field    string
	Provided bool
	Targets  []string
}

type LegionIssueStateForTest = legionIssueState

type LegionIssueWaitingLineForTest = legionIssueWaitingLine

type LegionIssueWaitingOnForTest = legionIssueWaitingOn

var ListAnswerSightForTest = listAnswerSight

var LiveRefusalForTest = LiveRefusal

const LiveSocketCredentialExpiredReasonForTest = liveSocketCredentialExpiredReason

type LiveStreamFrameFieldsForTest struct {
	Frame any
	From  *LiveSubscriptionStream
}

type MountFieldsForTest struct {
	Route *ApiRoute
}

type MountKeyForTest = MountKey

func NewAuthTimeForTest(f AuthTimeFieldsForTest) *AuthTime {
	return &AuthTime{Seconds: f.Seconds}
}

func NewIssueWaitsInputForTest(f IssueWaitsInputFieldsForTest) *IssueWaitsInput {
	return &IssueWaitsInput{field: f.Field, Provided: f.Provided, targets: f.Targets}
}

func NewLiveStreamFrameForTest(f LiveStreamFrameFieldsForTest) *LiveStreamFrame {
	return &LiveStreamFrame{frame: f.Frame, from: f.From}
}

func NewMountForTest(f MountFieldsForTest) *Mount {
	return &Mount{Route: f.Route}
}

func NewParentStatusConflictForTest(f ParentStatusConflictFieldsForTest) *ParentStatusConflict {
	return &ParentStatusConflict{issues: f.Issues}
}

func NewParentStatusConflictIssueForTest(f ParentStatusConflictIssueFieldsForTest) *parentStatusConflictIssue {
	return &parentStatusConflictIssue{Key: f.Key, Relation: f.Relation, Status: f.Status, Title: f.Title, of: f.Of, reason: f.Reason}
}

func NewRefusedBatchForTest(f RefusedBatchFieldsForTest) *RefusedBatch {
	return &RefusedBatch{Err: f.Err}
}

type ParentStatusConflictBodyForTest = ParentStatusConflictBody

var ParentStatusConflictBodyForTest2 = (*ParentStatusConflict).Body

type ParentStatusConflictFieldsForTest struct {
	Issues []parentStatusConflictIssue
}

type ParentStatusConflictIssueFieldsForTest struct {
	Key      string
	Relation string
	Status   string
	Title    string
	Of       string
	Reason   string
}

type ParentStatusConflictIssueForTest = parentStatusConflictIssue

var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys

func ReadCreateParentForTest(ctx context.Context, q Queryer, caller, parent string) (string, *string, error) {
	return readCreateParent(ctx, q, TiedTo(caller), parent)
}

var ReadNoHistoryForTest = ReadNoHistory

type RefusedBatchFieldsForTest struct {
	Err error
}

const RelationParentForTest = relationParent

type RouteAnswerForTest = RouteAnswer

func RuleCallerSessionForTest(v *RuleCaller) string { return v.Session }

const SearchFallbackKeywordForTest = searchFallbackKeyword

var SeenDescendantsForTest = seenDescendants

var ServiceTokenClaimsTokenIDForTest = serviceTokenClaims.tokenID

func SessionMoveCurrentSandboxForTest(v *sessionMoveCurrent) string { return v.Sandbox }

type SessionRecordsForTest = sessionRecords

var ServerRecordSessionTokenForTest = (*Server).recordSessionToken

func SessionRecordsItemsForTest(v *sessionRecords) map[string]*list.Element { return v.items }

const SessionRecordsLimitForTest = sessionRecordsLimit

func SessionRecordsMuForTest(v *sessionRecords) *sync.Mutex { return &v.mu }

func SessionRecordsOrderForTest(v *sessionRecords) *list.List { return &v.order }

var SessionRecordsRememberForTest = (*sessionRecords).remember

type SightClassForTest = SightClassForAPI

const SightDeploymentForTest = SightDeploymentForAPI

const SightOwnForTest = SightOwnForAPI

func SightRowNounForTest(v *sightRow) string { return v.noun }

func SightRowValueForTest(v *sightRow) string { return v.value }

const SightUntilPrivateForTest = SightUntilPrivateForAPI

var SpecFormAnswerForForTest = SpecFormAnswerFor

type SpecFormListForTest = SpecFormList

var SpecFormRefusalHeldToForTest = (*specFormRefusal).heldTo

var SpecFormResultSummaryForForTest = specFormResult.SummaryFor

func ValidateIssueParentForTest(ctx context.Context, q Queryer, key, caller, parent string) error {
	return validateIssueParent(ctx, q, key, TiedTo(caller), parent)
}

var VerifyServiceTokenForTest = verifyServiceToken

func WriteBlockedByForTest(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits IssueWaitsInput) error {
	return writeBlockedBy(ctx, tx, issue, project, TiedTo(caller), waits)
}

type WriteScopeForTest = writeScope
