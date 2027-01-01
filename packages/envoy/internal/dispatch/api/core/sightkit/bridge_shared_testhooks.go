//go:build testhooks

package sightkit

import (
	"bytes"

	"net/http"
	"sync"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AdmittedCallerKeyForTest = admittedCallerKey

const AgentTokenUseForTest = AgentTokenUse

const AuthBrokerTokenForTest = authBrokerToken

const AuthCookieForTest = authCookie

type AuthCredentialForTest = AuthCredential

const AuthIAPForTest = authIAP

const AuthNoneForTest = authNone

const AuthPersonalTokenForTest = authPersonalToken

const AuthServiceTokenForTest = authServiceToken

const AuthSharedTokenForTest = authSharedToken

func AuthTimeCredentialForTest(v *AuthTime) AuthCredential { return v.credential }

type AuthTimeForTest = AuthTime

type AuthTimeKeyForTest = AuthTimeKey

func AuthTimeMuForTest(v *AuthTime) *sync.Mutex { return &v.mu }

func AuthTimeObservedForTest(v *AuthTime) bool { return v.observed }

var AuthTimeOfForTest = AuthTimeOf

func AuthTimeOpenForTest(v *AuthTime) int { return v.open }

func AuthTimeSpentForTest(v *AuthTime) time.Duration { return v.spent }

var CurrentSessionMoveForTest = CurrentSessionMove

var DerefForTest = Deref

var DocumentOwnerForTest = DocumentOwner

var IssueOwnerForTest = IssueOwner

func KeyedAnswerBodyForTest(v *KeyedAnswer) *bytes.Buffer { return &v.Body }

type KeyedAnswerFieldsForTest struct {
	Request *http.Request
	W       http.ResponseWriter
	Unkeyed bool
}

const KnownSessionIDMaxForTest = KnownSessionIDMax

const LegionDaemonSessionPrefixForTest = LegionDaemonSessionPrefix

func NewKeyedAnswerForTest(f KeyedAnswerFieldsForTest) *KeyedAnswer {
	return &KeyedAnswer{Request: f.Request, W: f.W, Unkeyed: f.Unkeyed}
}

func OwnerEventForTest(own Owner, eventType string, actor model.Actor, payload any) model.Event {
	event := own.Event(actor)
	event.Type, event.Payload = eventType, payload
	return event
}

type OwnerForTest = Owner

var OwnerOfForTest = OwnerOf

var PersonCredentialForTest = PersonCredential

const PullRequestIssuesSQLForTest = pullRequestIssuesSQL

var ReadSightRowForTest = ReadSightRow

const ResolutionAttemptsForTest = ResolutionAttempts

var SeenAskNowStatementForTest = seenAskNowStatement

var SeenAskStatementForTest = SeenAskStatement

var SightIssueStatementForTest = sightIssueStatement

var SightIssueNowStatementForTest = sightIssueNowStatement

var SightArtifactNowStatementForTest = sightArtifactNowStatement

func SightRowKindForTest(v *SightRow) string { return v.Kind }

func SightRowValueOfForTest(v SightRow) string { return v.value }

var SightRowsForTest = SightRows

const TokenExpiresHeaderForTest = TokenExpiresHeader

var ViewerFromForTest = ViewerFrom

type WriteRecipientFieldsForTest = WriteRecipientFields

var AdmitCallerForTest = AdmitCaller

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const OwnedPodSessionsStatementForTest = OwnedPodSessionsStatement

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
