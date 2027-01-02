//go:build testhooks

package core

import (
	"bytes"
	"container/list"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/sightkit.
type (
	AdmittedCallerKeyForTest        = sightkit.AdmittedCallerKeyForTest
	AgentResponseForTest            = sightkit.AgentResponseForTest
	ArtifactTargetForTest           = sightkit.ArtifactTargetForTest
	AuthCredentialForTest           = sightkit.AuthCredentialForTest
	AuthTimeForTest                 = sightkit.AuthTimeForTest
	AuthTimeKeyForTest              = sightkit.AuthTimeKeyForTest
	BrokerSocketKeptForTest         = sightkit.BrokerSocketKeptForTest
	BrokerSocketKeptKeyForTest      = sightkit.BrokerSocketKeptKeyForTest
	KeyedAnswerFieldsForTest        = sightkit.KeyedAnswerFieldsForTest
	OwnerForTest                    = sightkit.OwnerForTest
	ProjectPathForAPI               = sightkit.ProjectPathForAPI
	ProjectResolverForTest          = sightkit.ProjectResolverForTest
	PullRequestSight                = sightkit.PullRequestSight
	RefusedBatchFieldsForTest       = sightkit.RefusedBatchFieldsForTest
	ServiceListForTest              = sightkit.ServiceListForTest
	ServiceSubjectListFieldsForTest = sightkit.ServiceSubjectListFieldsForTest
	ServiceSubjectListsForTest      = sightkit.ServiceSubjectListsForTest
	SessionRecordForTest            = sightkit.SessionRecordForTest
	SessionRecordsForTest           = sightkit.SessionRecordsForTest
	WriteEventCaptureForTest        = sightkit.WriteEventCaptureForTest
	WriteRecipientFieldsForTest     = sightkit.WriteRecipientFieldsForTest
)

const (
	AgentTokenUseForTest                       = sightkit.AgentTokenUseForTest
	AuthBrokerTokenForTest                     = sightkit.AuthBrokerTokenForTest
	AuthCookieForTest                          = sightkit.AuthCookieForTest
	AuthHeaderForTest                          = sightkit.AuthHeaderForTest
	AuthIAPForTest                             = sightkit.AuthIAPForTest
	AuthNoneForTest                            = sightkit.AuthNoneForTest
	AuthPersonalTokenForTest                   = sightkit.AuthPersonalTokenForTest
	AuthServiceTokenForTest                    = sightkit.AuthServiceTokenForTest
	AuthSharedTokenForTest                     = sightkit.AuthSharedTokenForTest
	CanonicalWriteValueHeaderForTest           = sightkit.CanonicalWriteValueHeaderForTest
	CredentialBrokerTokenForTest               = sightkit.CredentialBrokerTokenForTest
	CredentialPersonalTokenForTest             = sightkit.CredentialPersonalTokenForTest
	CredentialSharedTokenForTest               = sightkit.CredentialSharedTokenForTest
	IssueStatusReadForTest                     = sightkit.IssueStatusReadForTest
	KnownSessionIDMaxForTest                   = sightkit.KnownSessionIDMaxForTest
	LegionDaemonSessionPrefixForTest           = sightkit.LegionDaemonSessionPrefixForTest
	OwnedPodSessionsStatementForTest           = sightkit.OwnedPodSessionsStatementForTest
	PullRequestIssuesSQLForTest                = sightkit.PullRequestIssuesSQLForTest
	ResolutionAttemptsForTest                  = sightkit.ResolutionAttemptsForTest
	ServiceListAccessAccountsForTest           = sightkit.ServiceListAccessAccountsForTest
	ServiceListNoneForTest                     = sightkit.ServiceListNoneForTest
	ServiceListPrivacyStoresForTest            = sightkit.ServiceListPrivacyStoresForTest
	ServiceListProjectRepositoryReadersForTest = sightkit.ServiceListProjectRepositoryReadersForTest
	SessionRecordsLimitForTest                 = sightkit.SessionRecordsLimitForTest
	SessionUseTimeoutForTest                   = sightkit.SessionUseTimeoutForTest
	TokenExpiresHeaderForTest                  = sightkit.TokenExpiresHeaderForTest
)

var (
	AdmitCallerForTest               = sightkit.AdmitCallerForTest
	AgentOwnerKeyForTest             = sightkit.AgentOwnerKeyForTest
	ArtifactDeletedErrorForTest      = sightkit.ArtifactDeletedErrorForTest
	AuthTimeNameForTest              = sightkit.AuthTimeNameForTest
	AuthTimeObserveForTest           = sightkit.AuthTimeObserveForTest
	AuthTimeOfForTest                = sightkit.AuthTimeOfForTest
	AuthTimeSpanForTest              = sightkit.AuthTimeSpanForTest
	AuthTimeStartForTest             = sightkit.AuthTimeStartForTest
	AuthTimeStopForTest              = sightkit.AuthTimeStopForTest
	BrokerSocketKeptGetForTest       = sightkit.BrokerSocketKeptGetForTest
	CurrentSessionMoveForTest        = sightkit.CurrentSessionMoveForTest
	CurrentTaskArchitectForTest      = sightkit.CurrentTaskArchitectForTest
	DeliverWriteAnswerForTest        = sightkit.DeliverWriteAnswerForTest
	DerefForTest                     = sightkit.DerefForTest
	DocumentOwnerForTest             = sightkit.DocumentOwnerForTest
	IssueOwnerForTest                = sightkit.IssueOwnerForTest
	KeyedAnswerDeliverForTest        = sightkit.KeyedAnswerDeliverForTest
	KeyedAnswerFinalStatusForTest    = sightkit.KeyedAnswerFinalStatusForTest
	ListAnswerSightForTest           = sightkit.ListAnswerSightForTest
	LockProvenSessionsSharedForTest  = sightkit.LockProvenSessionsSharedForTest
	MissedRecordReasonForTest        = sightkit.MissedRecordReasonForTest
	OwnerOfForTest                   = sightkit.OwnerOfForTest
	PersonCredentialForTest          = sightkit.PersonCredentialForTest
	ProofStoreFaultForTest           = sightkit.ProofStoreFaultForTest
	ProvesServiceAloneForTest        = sightkit.ProvesServiceAloneForTest
	ReadSightRowForTest              = sightkit.ReadSightRowForTest
	ReadTaskPlanHolderForTest        = sightkit.ReadTaskPlanHolderForTest
	SeenAskStatementForTest          = sightkit.SeenAskStatementForTest
	ServesServiceTokenForTest        = sightkit.ServesServiceTokenForTest
	SessionRecordsMissForTest        = sightkit.SessionRecordsMissForTest
	SessionRecordsRememberForTest    = sightkit.SessionRecordsRememberForTest
	SightArtifactNowStatementForTest = sightkit.SightArtifactNowStatementForTest
	SightIssueNowStatementForTest    = sightkit.SightIssueNowStatementForTest
	SightIssueStatementForTest       = sightkit.SightIssueStatementForTest
	SightRowsForTest                 = sightkit.SightRowsForTest
	UnaddressedForTest               = sightkit.UnaddressedForTest
	ViewerFromForTest                = sightkit.ViewerFromForTest
	WithoutAuthTimeForTest           = sightkit.WithoutAuthTimeForTest
	WriteEventCaptureFinishForTest   = sightkit.WriteEventCaptureFinishForTest
)

func AuthTimeCredentialForTest(v *sightkit.AuthTime) sightkit.AuthCredential {
	return sightkit.AuthTimeCredentialForTest(v)
}

func AuthTimeMuForTest(v *sightkit.AuthTime) *sync.Mutex {
	return sightkit.AuthTimeMuForTest(v)
}

func AuthTimeObservedForTest(v *sightkit.AuthTime) bool {
	return sightkit.AuthTimeObservedForTest(v)
}

func AuthTimeOpenForTest(v *sightkit.AuthTime) int {
	return sightkit.AuthTimeOpenForTest(v)
}

func AuthTimeSpentForTest(v *sightkit.AuthTime) time.Duration {
	return sightkit.AuthTimeSpentForTest(v)
}

func KeyedAnswerBodyForTest(v *sightkit.KeyedAnswer) *bytes.Buffer {
	return sightkit.KeyedAnswerBodyForTest(v)
}

func KeyedAnswerPassedForTest(v *sightkit.KeyedAnswer) bool {
	return sightkit.KeyedAnswerPassedForTest(v)
}

func KeyedAnswerRecipientsForTest(v *sightkit.KeyedAnswer) *model.WriteRecipients {
	return sightkit.KeyedAnswerRecipientsForTest(v)
}

func NewKeyedAnswerForTest(f sightkit.KeyedAnswerFieldsForTest) *sightkit.KeyedAnswer {
	return sightkit.NewKeyedAnswerForTest(f)
}

func NewRefusedBatchForTest(f sightkit.RefusedBatchFieldsForTest) *sightkit.RefusedBatch {
	return sightkit.NewRefusedBatchForTest(f)
}

func NewServiceSubjectListForTest(f sightkit.ServiceSubjectListFieldsForTest) *sightkit.ServiceSubjectList {
	return sightkit.NewServiceSubjectListForTest(f)
}

func OwnerEventForTest(own sightkit.Owner, eventType string, actor model.Actor, payload any) model.Event {
	return sightkit.OwnerEventForTest(own, eventType, actor, payload)
}

func SessionMoveCurrentSandboxForTest(v *sightkit.SessionMoveCurrent) string {
	return sightkit.SessionMoveCurrentSandboxForTest(v)
}

func SessionRecordPersonForTest(v *sightkit.SessionRecord) string {
	return sightkit.SessionRecordPersonForTest(v)
}

func SessionRecordsGroupedForTest(v *sightkit.SessionRecords) int {
	return sightkit.SessionRecordsGroupedForTest(v)
}

func SessionRecordsItemsForTest(v *sightkit.SessionRecords) map[string]*list.Element {
	return sightkit.SessionRecordsItemsForTest(v)
}

func SessionRecordsMuForTest(v *sightkit.SessionRecords) *sync.Mutex {
	return sightkit.SessionRecordsMuForTest(v)
}

func SessionRecordsOrderForTest(v *sightkit.SessionRecords) *list.List {
	return sightkit.SessionRecordsOrderForTest(v)
}

func SessionRecordsTiesForTest(v *sightkit.SessionRecords) int {
	return sightkit.SessionRecordsTiesForTest(v)
}

func SightRowKindForTest(v *sightkit.SightRow) string {
	return sightkit.SightRowKindForTest(v)
}

func SightRowNounForTest(v *sightkit.SightRow) string {
	return sightkit.SightRowNounForTest(v)
}

func SightRowValueForTest(v *sightkit.SightRow) string {
	return sightkit.SightRowValueForTest(v)
}

func SightRowValueOfForTest(v sightkit.SightRow) string {
	return sightkit.SightRowValueOfForTest(v)
}

func WriteEventCaptureIdsForTest(v *sightkit.WriteEventCapture) []int64 {
	return sightkit.WriteEventCaptureIdsForTest(v)
}

func WriteEventCaptureObserveFuncForTest(v *sightkit.WriteEventCapture) func(int64) {
	return sightkit.WriteEventCaptureObserveFuncForTest(v)
}
