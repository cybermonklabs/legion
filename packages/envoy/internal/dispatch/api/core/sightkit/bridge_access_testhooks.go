//go:build testhooks

package sightkit

import (
	"container/list"
	"sync"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AuthHeaderForTest = authHeader

var AuthTimeNameForTest = (*AuthTime).Name

var AuthTimeObserveForTest = (*AuthTime).Observe

var AuthTimeSpanForTest = (*AuthTime).Span

var AuthTimeStartForTest = (*AuthTime).Start

var AuthTimeStopForTest = (*AuthTime).Stop

type BrokerSocketKeptForTest = BrokerSocketKept

var BrokerSocketKeptGetForTest = (*BrokerSocketKept).Get

type BrokerSocketKeptKeyForTest = BrokerSocketKeptKey

const CredentialBrokerTokenForTest = CredentialBrokerToken

const CredentialPersonalTokenForTest = CredentialPersonalToken

const CredentialSharedTokenForTest = CredentialSharedToken

var ListAnswerSightForTest = ListAnswerSight

func NewRefusedBatchForTest(f RefusedBatchFieldsForTest) *RefusedBatch {
	return &RefusedBatch{Err: f.Err}
}

type RefusedBatchFieldsForTest struct {
	Err error
}

func SessionMoveCurrentSandboxForTest(v *SessionMoveCurrent) string { return v.Sandbox }

type SessionRecordForTest = SessionRecord

func SessionRecordPersonForTest(v *SessionRecord) string { return v.Person }

type SessionRecordsForTest = SessionRecords

func SessionRecordsItemsForTest(v *SessionRecords) map[string]*list.Element { return v.Items }

func SessionRecordsGroupedForTest(v *SessionRecords) int {
	grouped := 0
	for _, group := range v.groups {
		grouped += len(group)
	}
	return grouped
}

func SessionRecordsTiesForTest(v *SessionRecords) int { return len(v.ties) }

const SessionRecordsLimitForTest = sessionRecordsLimit

var SessionRecordsMissForTest = (*SessionRecords).Miss

const SessionUseTimeoutForTest = SessionUseTimeout

var MissedRecordReasonForTest = MissedRecordReason

func SessionRecordsMuForTest(v *SessionRecords) *sync.Mutex { return &v.Mu }

func SessionRecordsOrderForTest(v *SessionRecords) *list.List { return &v.Order }

var SessionRecordsRememberForTest = (*SessionRecords).Remember

func SightRowNounForTest(v *SightRow) string { return v.Noun }

func SightRowValueForTest(v *SightRow) string { return v.value }

var WithoutAuthTimeForTest = WithoutAuthTime

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
