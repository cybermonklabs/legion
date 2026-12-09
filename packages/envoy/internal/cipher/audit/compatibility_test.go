package audit

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"
)

// existingKinds are the 18 kinds of row the broker writes, as the table's kind column holds them.
var existingKinds = []string{
	"launcher_credential.token_login", "launcher_credential.retired", "launcher_credential.revoked",
	"enrollment.created", "enrollment.adopted", "enrollment.revoked", "enrollment.expired", "enrollment.carry_expired",
	"grant.moved", "grant.revoked", "grant.withheld", "grant.used",
	"request.created", "request.judged", "request.granted", "request.denied", "request.cancelled", "request.expired",
}

// The synthetic ids and actors the cases write. Each id is written out again, as text, in the
// detail JSON a case expects.
const (
	keptCredential = "11111111-1111-4111-8111-111111111111"
	keptEnrollment = "22222222-2222-4222-8222-222222222222"
	keptOther      = "33333333-3333-4333-8333-333333333333"
	keptThird      = "44444444-4444-4444-8444-444444444444"
	keptRequest    = "55555555-5555-4555-8555-555555555555"
	keptGrant      = "66666666-6666-4666-8666-666666666666"
	keptRecord     = "77777777-7777-4777-8777-777777777777"
	keptPod        = "88888888-8888-4888-8888-888888888888"

	keptLauncher = "launcher:" + keptCredential
	keptSession  = "session:" + keptEnrollment
	keptHuman    = "human:ada@example.com"
	keptJudge    = "judge:model-id"
)

// The synthetic times, release redactor and judge results the cases write.
var (
	keptExpires      = time.Date(2026, time.March, 4, 5, 6, 7, 123456000, time.UTC)
	keptTokenExpires = time.Date(2026, time.March, 4, 4, 6, 7, 0, time.UTC)
	keptRedactor     = NewRedactor([]string{"handed-out-value-1"})
	keptChecks       = []JudgedCheck{{Check: "judge-tag", Passed: true}, {Check: "lifetime", Passed: true}}
	keptTokens       = JudgedTokens{Input: 1200, Output: 80, Metered: true}
	keptCall         = JudgedCall{Key: "WORKER_TOKEN", Reason: "the task deploys the worker", Verdict: CallGranted}
)

// keptShape pairs a synthetic typed input with concrete expected row columns, detail JSON and
// timestamp metadata. Producer labels map the cases to store's everyAuditRow inventory; labels
// beginning with audit name additional encoding rules, not reachable producer scenarios.
// These are declared unit contracts, not captured previous-release or system-output fixtures.
type keptShape struct {
	kind, site, variant        string
	event                      Event
	enrollment, request, grant string
	actor                      string
	detail                     string
	times                      []Time
}

var keptShapes = []keptShape{
	{
		kind: "launcher_credential.token_login", site: "enroll.Service.IssueTokenLoginTx", variant: "with pod_uid/operator",
		event: TokenLogin{
			Actor: keptLauncher, CredentialID: keptCredential, Service: "worker", Subject: "system:serviceaccount:agents:worker",
			PodUID: keptPod, Operator: "ada@example.com", KeyThumbprint: "launcher-thumbprint-1",
			Expires: keptExpires, TokenExpires: keptTokenExpires,
		},
		actor: keptLauncher,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","key_thumbprint":"launcher-thumbprint-1",` +
			`"operator":"ada@example.com","pod_uid":"88888888-8888-4888-8888-888888888888","service":"worker",` +
			`"subject":"system:serviceaccount:agents:worker"}`,
		times: []Time{{"expires_at", keptExpires}, {"token_expires_at", keptTokenExpires}},
	},
	{
		kind: "launcher_credential.token_login", site: "enroll.Service.IssueTokenLoginTx", variant: "without pod_uid/operator",
		event: TokenLogin{
			Actor: keptLauncher, CredentialID: keptCredential, Service: "worker", Subject: "system:serviceaccount:agents:worker",
			KeyThumbprint: "launcher-thumbprint-1", Expires: keptExpires, TokenExpires: keptTokenExpires,
		},
		actor: keptLauncher,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","key_thumbprint":"launcher-thumbprint-1",` +
			`"service":"worker","subject":"system:serviceaccount:agents:worker"}`,
		times: []Time{{"expires_at", keptExpires}, {"token_expires_at", keptTokenExpires}},
	},
	{
		kind: "enrollment.created", site: "enroll.Service.createAttempt", variant: "with slot/claim",
		event: EnrollmentCreated{
			EnrollmentID: keptEnrollment, Actor: keptLauncher, EnrollmentKind: "pod", RuntimeID: keptPod,
			Thumbprint: "enrollment-thumbprint-1", Slot: "slot-1", Claim: "claim-1",
		},
		enrollment: keptEnrollment, actor: keptLauncher,
		detail: `{"claim":"claim-1","kind":"pod","runtime_id":"88888888-8888-4888-8888-888888888888","slot":"slot-1",` +
			`"thumbprint":"enrollment-thumbprint-1"}`,
	},
	{
		kind: "enrollment.created", site: "enroll.Service.createAttempt", variant: "without slot/claim",
		event: EnrollmentCreated{
			EnrollmentID: keptEnrollment, Actor: keptLauncher, EnrollmentKind: "session", RuntimeID: "runtime-1",
			Thumbprint: "enrollment-thumbprint-1",
		},
		enrollment: keptEnrollment, actor: keptLauncher,
		detail: `{"kind":"session","runtime_id":"runtime-1","thumbprint":"enrollment-thumbprint-1"}`,
	},
	{
		kind: "grant.moved", site: "enroll.moveHeld", variant: "{from,to}",
		event:      GrantMoved{GrantID: keptGrant, Actor: keptLauncher, From: keptEnrollment, To: keptOther},
		enrollment: keptOther, grant: keptGrant, actor: keptLauncher,
		detail: `{"from":"22222222-2222-4222-8222-222222222222","to":"33333333-3333-4333-8333-333333333333"}`,
	},
	{
		kind: "enrollment.adopted", site: "enroll.auditAdoption", variant: "rule session, dormant true",
		event: EnrollmentAdopted{
			EnrollmentID: keptOther, Actor: keptLauncher, From: keptEnrollment, Dormant: true, Rule: RuleSession,
			Grants: 2, Requests: 1, WithheldSecrets: 3,
		},
		enrollment: keptOther, actor: keptLauncher,
		detail: `{"dormant":true,"from":"22222222-2222-4222-8222-222222222222","grants":2,"requests":1,"rule":"session",` +
			`"to":"33333333-3333-4333-8333-333333333333","withheld_secrets":3}`,
	},
	{
		kind: "enrollment.adopted", site: "enroll.auditAdoption", variant: "rule claim, dormant false",
		event: EnrollmentAdopted{
			EnrollmentID: keptOther, Actor: keptLauncher, From: keptEnrollment, Rule: RuleClaim, Grants: 1,
		},
		enrollment: keptOther, actor: keptLauncher,
		detail: `{"dormant":false,"from":"22222222-2222-4222-8222-222222222222","grants":1,"requests":0,"rule":"claim",` +
			`"to":"33333333-3333-4333-8333-333333333333","withheld_secrets":0}`,
	},
	{
		kind: "enrollment.revoked", site: "enroll.endEnrollment, dormant branch", variant: "{reason, dormant:true}",
		event: EnrollmentEnded{
			Kind: KindEnrollmentRevoked, EnrollmentID: keptEnrollment, Actor: keptHuman, Reason: "revoked by its operator", Dormant: true,
		},
		enrollment: keptEnrollment, actor: keptHuman,
		detail: `{"dormant":true,"reason":"revoked by its operator"}`,
	},
	{
		kind: "enrollment.expired", site: "enroll.endEnrollment, dormant branch", variant: "{reason, dormant:true}",
		event: EnrollmentEnded{
			Kind: KindEnrollmentExpired, EnrollmentID: keptEnrollment, Actor: "broker", Reason: "its lease ran out", Dormant: true,
		},
		enrollment: keptEnrollment, actor: "broker",
		detail: `{"dormant":true,"reason":"its lease ran out"}`,
	},
	{
		kind: "enrollment.revoked", site: "enroll.endEnrollment, terminal branch", variant: "{reason}",
		event:      EnrollmentEnded{Kind: KindEnrollmentRevoked, EnrollmentID: keptEnrollment, Actor: keptHuman, Reason: "revoked by its operator"},
		enrollment: keptEnrollment, actor: keptHuman,
		detail: `{"reason":"revoked by its operator"}`,
	},
	{
		kind: "enrollment.expired", site: "enroll.endEnrollment, terminal branch", variant: "{reason}",
		event:      EnrollmentEnded{Kind: KindEnrollmentExpired, EnrollmentID: keptEnrollment, Actor: "broker", Reason: "its lease ran out"},
		enrollment: keptEnrollment, actor: "broker",
		detail: `{"reason":"its lease ran out"}`,
	},
	{
		kind: "enrollment.carry_expired", site: "enroll.endEnrollment, terminal branch", variant: "{reason}",
		event:      EnrollmentEnded{Kind: KindEnrollmentCarryExpired, EnrollmentID: keptEnrollment, Actor: "broker", Reason: "its carry window ran out"},
		enrollment: keptEnrollment, actor: "broker",
		detail: `{"reason":"its carry window ran out"}`,
	},
	{
		kind: "enrollment.revoked", site: "enroll.handOver", variant: "{reason, handed_to}",
		event: EnrollmentEnded{
			Kind: KindEnrollmentRevoked, EnrollmentID: keptEnrollment, Actor: keptHuman, Reason: "revoked by its operator", HandedTo: keptOther,
		},
		enrollment: keptEnrollment, actor: keptHuman,
		detail: `{"handed_to":"33333333-3333-4333-8333-333333333333","reason":"revoked by its operator"}`,
	},
	{
		kind: "enrollment.expired", site: "enroll.handOver", variant: "{reason, handed_to}",
		event: EnrollmentEnded{
			Kind: KindEnrollmentExpired, EnrollmentID: keptEnrollment, Actor: "broker", Reason: "its lease ran out", HandedTo: keptOther,
		},
		enrollment: keptEnrollment, actor: "broker",
		detail: `{"handed_to":"33333333-3333-4333-8333-333333333333","reason":"its lease ran out"}`,
	},
	{
		kind: "launcher_credential.retired", site: "enroll.Service.RetireCredential", variant: "with service",
		event:  CredentialRetired{Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1", Service: new("worker")},
		actor:  keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","host":"build-host-1","service":"worker"}`,
	},
	{
		kind: "launcher_credential.retired", site: "enroll.Service.RetireCredential", variant: "without service",
		event:  CredentialRetired{Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1"},
		actor:  keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","host":"build-host-1"}`,
	},
	{
		kind: "launcher_credential.revoked", site: "enroll.endCredential", variant: "with service, enrollments non-empty",
		event: CredentialRevoked{
			Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1", Service: new("worker"),
			Enrollments: []string{keptEnrollment, keptOther},
		},
		actor: keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111",` +
			`"enrollments":["22222222-2222-4222-8222-222222222222","33333333-3333-4333-8333-333333333333"],` +
			`"host":"build-host-1","service":"worker"}`,
	},
	{
		kind: "launcher_credential.revoked", site: "enroll.endCredential", variant: "without service, enrollments empty",
		event:  CredentialRevoked{Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1"},
		actor:  keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","enrollments":[],"host":"build-host-1"}`,
	},
	{
		kind: "grant.revoked", site: "requests.withhold", variant: "{withheld:[names]}",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptOther, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{"DEPLOY_KEY", "WORKER_TOKEN"}},
		},
		enrollment: keptOther, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"withheld":["DEPLOY_KEY","WORKER_TOKEN"]}`,
	},
	{
		kind: "request.cancelled", site: "store.EndPendingRequests via requests.Machine.Cancel", variant: "{}",
		event:      RequestEnded{Kind: KindRequestCancelled, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{}`,
	},
	{
		kind: "request.cancelled", site: "store.EndPendingRequests via requests.brokerMovedEnd", variant: "{reason: BrokerMovedDetail}",
		event: RequestEnded{
			Kind: KindRequestCancelled, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: "broker",
			Detail: RequestEndDetail{Reason: "the broker moved: the request was signed for another broker address"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: "broker",
		detail: `{"reason":"the broker moved: the request was signed for another broker address"}`,
	},
	{
		kind: "request.cancelled", site: "store.EndPendingRequests via enroll.endEnrollment", variant: "{reason: the requesting enrollment ended: …}",
		event: RequestEnded{
			Kind: KindRequestCancelled, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptHuman,
			Detail: RequestEndDetail{Reason: "the requesting enrollment ended: revoked by its operator"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptHuman,
		detail: `{"reason":"the requesting enrollment ended: revoked by its operator"}`,
	},
	{
		kind: "request.expired", site: "store.EndPendingRequests via requests.Machine.expirePending", variant: "{}",
		event:      RequestEnded{Kind: KindRequestExpired, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: "broker"},
		enrollment: keptEnrollment, request: keptRequest, actor: "broker",
		detail: `{}`,
	},
	{
		kind: "request.denied", site: "store.EndPendingRequests via requests.Machine.denyUndecidable", variant: "{}, actor broker:signin-off",
		event:      RequestEnded{Kind: KindRequestDenied, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: "broker:signin-off"},
		enrollment: keptEnrollment, request: keptRequest, actor: "broker:signin-off",
		detail: `{}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.endGrant", variant: "{reason}, actor broker:release-recheck",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: "broker:release-recheck",
			Detail: GrantEndDetail{Reason: new("the policy no longer gives this session its names")},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: "broker:release-recheck",
		detail: `{"reason":"the policy no longer gives this session its names"}`,
	},
	{
		kind: "grant.revoked", site: "audit.GrantEndDetail", variant: "a reason set to the empty string is written",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: "broker:release-recheck",
			Detail: GrantEndDetail{Reason: new("")},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: "broker:release-recheck",
		detail: `{"reason":""}`,
	},
	{
		kind: "request.created", site: "requests.Machine.insertRequest", variant: "state granted, with person, with service, without project_missing",
		event: RequestCreated{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RequestCreatedDetail{Person: "ada@example.com", Secrets: []string{"WORKER_TOKEN"}, Service: "worker", State: "granted"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{"person":"ada@example.com","secrets":["WORKER_TOKEN"],"service":"worker","state":"granted"}`,
	},
	{
		kind: "request.created", site: "requests.Machine.insertRequest", variant: "state pending, with person, without service, without project_missing",
		event: RequestCreated{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RequestCreatedDetail{Person: "ada@example.com", Secrets: []string{"DEPLOY_KEY", "WORKER_TOKEN"}, State: "pending"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{"person":"ada@example.com","secrets":["DEPLOY_KEY","WORKER_TOKEN"],"state":"pending"}`,
	},
	{
		kind: "request.created", site: "requests.Machine.insertRequest", variant: "state denied, without person, with service, with project_missing",
		event: RequestCreated{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RequestCreatedDetail{ProjectMissing: []string{"DEPLOY_KEY"}, Secrets: []string{"DEPLOY_KEY"}, Service: "worker", State: "denied"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{"project_missing":["DEPLOY_KEY"],"secrets":["DEPLOY_KEY"],"service":"worker","state":"denied"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: "applied absent",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Checks: []JudgedCheck{{Check: "judge-tag", Passed: true}, {Check: "project", Passed: false, Detail: "the reason names no project"}},
				Model:  "model-id", Verdict: "handed to the person",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"asked":false,"checks":[{"check":"judge-tag","passed":true},` +
			`{"check":"project","passed":false,"detail":"the reason names no project"}],"model":"model-id","priced":false,` +
			`"reason":"","verdict":"handed to the person"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: "applied false, with not_applied",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedFalse, Asked: true, Calls: []JudgedCall{keptCall}, Checks: keptChecks, Model: "model-id",
				NotApplied: new("the policy changed before the approval"), Reason: "the task deploys the worker",
				Tokens: &keptTokens, Verdict: "handed to the person",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":false,"asked":true,` +
			`"calls":[{"key":"WORKER_TOKEN","reason":"the task deploys the worker","verdict":"granted"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"not_applied":"the policy changed before the approval","priced":false,"reason":"the task deploys the worker",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":1200,"metered":true,"output":80,"reasoning":0},` +
			`"verdict":"handed to the person"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: `applied "unknown", with applied_unknown`,
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedUnknown, AppliedUnknown: new("the read of the approval's own row timed out"), Asked: true,
				Calls: []JudgedCall{keptCall}, Checks: keptChecks, Model: "model-id", NotApplied: new("the approval's COMMIT failed"),
				Reason: "the task deploys the worker", Tokens: &keptTokens, Verdict: "unknown",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":"unknown","applied_unknown":"the read of the approval's own row timed out","asked":true,` +
			`"calls":[{"key":"WORKER_TOKEN","reason":"the task deploys the worker","verdict":"granted"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"not_applied":"the approval's COMMIT failed","priced":false,"reason":"the task deploys the worker",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":1200,"metered":true,"output":80,"reasoning":0},"verdict":"unknown"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: "with not_pending",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Checks: keptChecks, Model: "model-id", NotPending: "the request is no longer pending: it is cancelled", Verdict: "not pending",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"asked":false,"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],` +
			`"model":"model-id","not_pending":"the request is no longer pending: it is cancelled","priced":false,"reason":"",` +
			`"verdict":"not pending"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: "with error",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Asked: true, Calls: []JudgedCall{{Error: new("the model did not answer in time"), Key: "WORKER_TOKEN", Verdict: CallFailed}},
				Checks: keptChecks, Error: new("the model did not answer in time"), Model: "model-id",
				Tokens: &JudgedTokens{}, Verdict: "handed to the person",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"asked":true,"calls":[{"error":"the model did not answer in time","key":"WORKER_TOKEN","reason":"","verdict":"failed"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],` +
			`"error":"the model did not answer in time","model":"model-id","priced":false,"reason":"",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":0,"metered":false,"output":0,"reasoning":0},` +
			`"verdict":"handed to the person"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.LogJudged", variant: "with raw_answer",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Asked: true, Calls: []JudgedCall{{
					Error: new("the answer is neither granted nor denied"), Key: "WORKER_TOKEN", RawAnswer: "perhaps", Verdict: CallFailed,
				}},
				Checks: keptChecks, Model: "model-id", RawAnswer: "perhaps", Tokens: &keptTokens, Verdict: "handed to the person",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"asked":true,"calls":[{"error":"the answer is neither granted nor denied","key":"WORKER_TOKEN",` +
			`"raw_answer":"perhaps","reason":"","verdict":"failed"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"priced":false,"raw_answer":"perhaps","reason":"",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":1200,"metered":true,"output":80,"reasoning":0},` +
			`"verdict":"handed to the person"}`,
	},
	{
		kind: "request.judged", site: "audit.Judged",
		variant: "checks null where a run made none; applied_unknown, error and not_applied set to the empty string are written",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedUnknown, AppliedUnknown: new(""), Asked: true,
				Calls: []JudgedCall{{Error: new(""), Key: "WORKER_TOKEN", Verdict: CallFailed}},
				Error: new(""), Model: "model-id", NotApplied: new(""),
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":"unknown","applied_unknown":"","asked":true,` +
			`"calls":[{"error":"","key":"WORKER_TOKEN","reason":"","verdict":"failed"}],"checks":null,"error":"",` +
			`"model":"model-id","not_applied":"","priced":false,"reason":""}`,
	},
	{
		kind: "request.granted", site: "requests.Machine.applyDecisionAttempt", variant: "{detail, record_id}, actor human",
		event: RequestDecided{
			Kind: KindRequestGranted, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: RequestDecisionDetail{RecordID: keptRecord},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"detail":"","record_id":"77777777-7777-4777-8777-777777777777"}`,
	},
	{
		kind: "request.granted", site: "requests.Machine.applyDecisionAttempt", variant: "{detail, record_id}, actor judge",
		event: RequestDecided{
			Kind: KindRequestGranted, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptJudge,
			Detail: RequestDecisionDetail{RecordID: keptRecord},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptJudge,
		detail: `{"detail":"","record_id":"77777777-7777-4777-8777-777777777777"}`,
	},
	{
		kind: "request.denied", site: "requests.Machine.applyDecisionAttempt", variant: "{detail, record_id}, actor human",
		event: RequestDecided{
			Kind: KindRequestDenied, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptHuman,
			Detail: RequestDecisionDetail{Detail: "not needed for this task", RecordID: keptRecord},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptHuman,
		detail: `{"detail":"not needed for this task","record_id":"77777777-7777-4777-8777-777777777777"}`,
	},
	{
		kind: "request.denied", site: "requests.Machine.applyDecisionAttempt", variant: "{detail, record_id}, actor judge",
		event: RequestDecided{
			Kind: KindRequestDenied, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Detail: RequestDecisionDetail{Detail: "the reason names no task that needs the key", RecordID: keptRecord},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"detail":"the reason names no task that needs the key","record_id":"77777777-7777-4777-8777-777777777777"}`,
	},
	{
		kind: "request.denied", site: "requests.Machine.applyDecisionAttempt", variant: "{detail, record_id}, actor broker:policy",
		event: RequestDecided{
			Kind: KindRequestDenied, EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: "broker:policy",
			Detail: RequestDecisionDetail{Detail: "the current policy does not give this requester its names", RecordID: keptRecord},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: "broker:policy",
		detail: `{"detail":"the current policy does not give this requester its names",` +
			`"record_id":"77777777-7777-4777-8777-777777777777"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.applyDecisionAttempt", variant: "applied true, verdict granted",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedTrue, Asked: true, Calls: []JudgedCall{keptCall}, Checks: keptChecks, Model: "model-id",
				Reason: "the task deploys the worker", Tokens: &keptTokens, Verdict: "granted",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptJudge,
		detail: `{"applied":true,"asked":true,` +
			`"calls":[{"key":"WORKER_TOKEN","reason":"the task deploys the worker","verdict":"granted"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"priced":false,"reason":"the task deploys the worker",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":1200,"metered":true,"output":80,"reasoning":0},"verdict":"granted"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.applyDecisionAttempt", variant: "applied false, verdict refused",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedFalse, Asked: true, Calls: []JudgedCall{keptCall}, Checks: keptChecks, Model: "model-id",
				Reason: "the task deploys the worker", Tokens: &keptTokens, Verdict: "refused",
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":false,"asked":true,` +
			`"calls":[{"key":"WORKER_TOKEN","reason":"the task deploys the worker","verdict":"granted"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"priced":false,"reason":"the task deploys the worker",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":1200,"metered":true,"output":80,"reasoning":0},"verdict":"refused"}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.RevokeGrant", variant: "{}",
		event:      GrantEnded{Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{}`,
	},
	{
		kind: "grant.used", site: "requests.Machine.auditGrantUsed", variant: "session {names, reason, command}",
		event: GrantUsed{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Names: []string{"WORKER_TOKEN"}, Reason: keptRedactor.Text("deploy the worker"),
			Session:  &SessionRelease{Command: keptRedactor.Command([]string{"deploy", "--env", "staging"})},
			Redactor: keptRedactor,
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"command":["deploy","--env","staging"],"names":["WORKER_TOKEN"],"reason":"deploy the worker"}`,
	},
	{
		kind: "grant.used", site: "requests.Machine.auditGrantUsed", variant: "session with call_reason",
		event: GrantUsed{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Names: []string{"WORKER_TOKEN"}, Reason: keptRedactor.Text("deploy the worker"),
			Session: &SessionRelease{
				CallReason: keptRedactor.Text("roll out the fix"), Command: keptRedactor.Command([]string{"deploy", "--env", "staging"}),
			},
			Redactor: keptRedactor,
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"call_reason":"roll out the fix","command":["deploy","--env","staging"],"names":["WORKER_TOKEN"],` +
			`"reason":"deploy the worker"}`,
	},
	{
		kind: "grant.used", site: "audit.Command", variant: "a session release that named no command writes an empty command",
		event: GrantUsed{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Names: []string{"WORKER_TOKEN"}, Reason: keptRedactor.Text("deploy the worker"), Session: &SessionRelease{},
			Redactor: keptRedactor,
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"command":[],"names":["WORKER_TOKEN"],"reason":"deploy the worker"}`,
	},
	{
		kind: "grant.used", site: "requests.Machine.auditGrantUsed", variant: "airlock {names, reason, airlock:true}",
		event: GrantUsed{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Names: []string{"WORKER_TOKEN"}, Reason: keptRedactor.Text("deploy the worker"), Redactor: keptRedactor,
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"airlock":true,"names":["WORKER_TOKEN"],"reason":"deploy the worker"}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.revokeJudged", variant: "{}",
		event:      GrantEnded{Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.revokeJudged", variant: "{member_kind_unchecked}",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{MemberKindUnchecked: true},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"member_kind_unchecked":true}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.revokeJudged", variant: "{withheld}",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{"WORKER_TOKEN"}},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"withheld":["WORKER_TOKEN"]}`,
	},
	{
		kind: "grant.revoked", site: "requests.Machine.revokeJudged", variant: "{withheld, withheld_on}",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{"WORKER_TOKEN"}, WithheldOn: []string{keptThird}},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"withheld":["WORKER_TOKEN"],"withheld_on":["44444444-4444-4444-8444-444444444444"]}`,
	},
	{
		kind: "grant.withheld", site: "requests.Machine.revokeJudged", variant: "{withheld}",
		event: GrantEnded{
			Kind: KindGrantWithheld, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{"WORKER_TOKEN"}},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"withheld":["WORKER_TOKEN"]}`,
	},
	{
		kind: "grant.withheld", site: "requests.Machine.revokeJudged", variant: "{withheld, withheld_on}",
		event: GrantEnded{
			Kind: KindGrantWithheld, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{"WORKER_TOKEN"}, WithheldOn: []string{keptThird}},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{"withheld":["WORKER_TOKEN"],"withheld_on":["44444444-4444-4444-8444-444444444444"]}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.applyDecisionAttempt", variant: "applied false, verdict refused, final policy check",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedFalse, Model: "model-id", Verdict: "refused",
				Checks: []JudgedCheck{
					{Check: "judge-tag", Passed: true}, {Check: "lifetime", Passed: true},
					{Check: "policy", Detail: "the policy denies WORKER_TOKEN to this session now", Final: true},
				},
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":false,"asked":false,"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true},` +
			`{"check":"policy","passed":false,"detail":"the policy denies WORKER_TOKEN to this session now","final":true}],` +
			`"model":"model-id","priced":false,"reason":"","verdict":"refused"}`,
	},
	{
		kind: "request.judged", site: "requests.Machine.applyDecisionAttempt", variant: "applied false, verdict refused, model denial with ordered calls",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{
				Applied: AppliedFalse, Asked: true, Checks: keptChecks, Model: "model-id",
				Calls: []JudgedCall{
					{Key: "DEPLOY_KEY", Reason: "the task needs no deployment key", Verdict: CallDenied},
					keptCall,
				},
				Reason: "the task needs no deployment key", Verdict: "refused",
				Tokens: &JudgedTokens{CacheRead: 17, CacheWrite: 3, Input: 1200, Metered: true, Output: 80, Reasoning: 9},
			},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"applied":false,"asked":true,` +
			`"calls":[{"key":"DEPLOY_KEY","reason":"the task needs no deployment key","verdict":"denied"},` +
			`{"key":"WORKER_TOKEN","reason":"the task deploys the worker","verdict":"granted"}],` +
			`"checks":[{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true}],"model":"model-id",` +
			`"priced":false,"reason":"the task needs no deployment key",` +
			`"tokens":{"cache_read":17,"cache_write":3,"input":1200,"metered":true,"output":80,"reasoning":9},"verdict":"refused"}`,
	},
	{
		kind: "launcher_credential.retired", site: "audit.CredentialRetired", variant: "an empty service pointer is present",
		event:  CredentialRetired{Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1", Service: new("")},
		actor:  keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","host":"build-host-1","service":""}`,
	},
	{
		kind: "launcher_credential.revoked", site: "audit.CredentialRevoked", variant: "empty service pointer and non-nil empty enrollments",
		event: CredentialRevoked{
			Actor: keptHuman, CredentialID: keptCredential, Host: "build-host-1", Service: new(""), Enrollments: []string{},
		},
		actor:  keptHuman,
		detail: `{"credential_id":"11111111-1111-4111-8111-111111111111","enrollments":[],"host":"build-host-1","service":""}`,
	},
	{
		kind: "enrollment.revoked", site: "audit.EnrollmentEnded", variant: "an empty reason is present",
		event:      EnrollmentEnded{Kind: KindEnrollmentRevoked, EnrollmentID: keptEnrollment, Actor: keptHuman},
		enrollment: keptEnrollment, actor: keptHuman,
		detail: `{"reason":""}`,
	},
	{
		kind: "grant.revoked", site: "audit.GrantEndDetail", variant: "non-nil empty withheld lists are omitted",
		event: GrantEnded{
			Kind: KindGrantRevoked, EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptHuman,
			Detail: GrantEndDetail{Withheld: []string{}, WithheldOn: []string{}},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptHuman,
		detail: `{}`,
	},
	{
		kind: "request.created", site: "audit.RequestCreatedDetail", variant: "empty project_missing is omitted, empty secrets stays an array",
		event: RequestCreated{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RequestCreatedDetail{ProjectMissing: []string{}, Secrets: []string{}, State: "pending"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{"secrets":[],"state":"pending"}`,
	},
	{
		kind: "request.created", site: "audit.RequestCreatedDetail", variant: "nil secrets stays null",
		event: RequestCreated{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RequestCreatedDetail{State: "pending"},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptSession,
		detail: `{"secrets":null,"state":"pending"}`,
	},
	{
		kind: "request.judged", site: "audit.Judged", variant: "non-nil empty calls and checks stay arrays",
		event: RequestJudged{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptJudge,
			Judged: Judged{Asked: true, Calls: []JudgedCall{}, Checks: []JudgedCheck{}, Model: "model-id", Tokens: &JudgedTokens{}},
		},
		enrollment: keptEnrollment, request: keptRequest, actor: keptJudge,
		detail: `{"asked":true,"calls":[],"checks":[],"model":"model-id","priced":false,"reason":"",` +
			`"tokens":{"cache_read":0,"cache_write":0,"input":0,"metered":false,"output":0,"reasoning":0}}`,
	},
	{
		kind: "grant.used", site: "audit.GrantUsed", variant: "empty names stays an array and an empty reason is present",
		event: GrantUsed{
			EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Names: []string{}, Session: &SessionRelease{},
		},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"command":[],"names":[],"reason":""}`,
	},
	{
		kind: "grant.used", site: "audit.GrantUsed", variant: "nil names stays null and an empty reason is present",
		event:      GrantUsed{EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession},
		enrollment: keptEnrollment, request: keptRequest, grant: keptGrant, actor: keptSession,
		detail: `{"airlock":true,"names":null,"reason":""}`,
	},
}

// TestEveryExistingKindKeepsItsShape checks all 18 existing kinds through their real Event.Row
// implementations. Each case pins the row columns, actor, detail values, JSON types, optional
// keys and array order. Explicit empty values, null and empty arrays remain distinct.
// Token-login timestamps stay outside Detail, with their keys and instants in Row.Times.
//
// The row's detail and ProjectDetail's answer for it are each compared with the case's detail as
// parsed JSON (holdsJSON), since jsonb keeps neither an object's key order nor its whitespace.
//
// Producer-labelled request.judged cases distinguish LogJudged's absent, false and "unknown"
// Applied forms from applyDecisionAttempt's true/granted and false/refused decision rows.
// ProjectDetail is checked at unit level only; no broker, database or previous-release process
// runs here, and PostgreSQL's timestamp formatting is not asserted.
func TestEveryExistingKindKeepsItsShape(t *testing.T) {
	t.Parallel()
	covered := map[string]bool{}
	for _, c := range keptShapes {
		covered[c.kind] = true
		t.Run(c.kind+"/"+c.site+"/"+c.variant, func(t *testing.T) {
			row, err := c.event.Row()
			if err != nil {
				t.Fatalf("%T writes no row: %v", c.event, err)
			}
			for _, column := range []struct{ name, got, want string }{
				{"kind", string(row.Kind), c.kind},
				{"enrollment_id", row.EnrollmentID, c.enrollment},
				{"request_id", row.RequestID, c.request},
				{"grant_id", row.GrantID, c.grant},
				{"actor", row.Actor, c.actor},
			} {
				if column.got != column.want {
					t.Errorf("the row's %s is %q; want %q", column.name, column.got, column.want)
				}
			}
			holdsJSON(t, "the row's detail", row.Detail, c.detail)
			projected, err := ProjectDetail(row.Kind, row.Detail)
			if err != nil {
				t.Fatalf("ProjectDetail(%s) = %v", row.Kind, err)
			}
			holdsJSON(t, "ProjectDetail", projected, c.detail)
			sameTime := func(got, want Time) bool { return got.Key == want.Key && got.At.Equal(want.At) }
			if !slices.EqualFunc(row.Times, c.times, sameTime) {
				t.Errorf("the row's timestamps for the database to render are %v; want %v", row.Times, c.times)
			}
		})
	}
	for _, kind := range existingKinds {
		if !covered[kind] {
			t.Errorf("no case holds the shape of a %s row: each kind the broker writes needs one", kind)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(covered)) {
		if !slices.Contains(existingKinds, kind) {
			t.Errorf("a case holds the shape of a %s row, which is none of the kinds the broker writes (existingKinds)", kind)
		}
	}
}

// TestRefusalDetailsKeepTheirShape adds the two refusal kinds without changing
// the existing-kind corpus above. All three metadata members remain strings,
// including an empty answer_id on a direct call without an HTTP recorder.
func TestRefusalDetailsKeepTheirShape(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		event                              Event
		kind                               Kind
		enrollment, request, grant, detail string
	}{
		{RequestRefused{EnrollmentID: keptEnrollment, RequestID: keptRequest, Actor: keptSession,
			Detail: RefusalDetail{AnswerID: "answer-1", Code: "REQUEST_PENDING", Stage: "pending"}},
			KindRequestRefused, keptEnrollment, keptRequest, "", `{"answer_id":"answer-1","code":"REQUEST_PENDING","stage":"pending"}`},
		{GrantReleaseRefused{EnrollmentID: keptEnrollment, RequestID: keptRequest, GrantID: keptGrant, Actor: keptSession,
			Detail: RefusalDetail{AnswerID: "answer-2", Code: "GRANT_CHAIN_INVALID", Stage: "chain"}},
			KindGrantReleaseRefused, keptEnrollment, keptRequest, keptGrant, `{"answer_id":"answer-2","code":"GRANT_CHAIN_INVALID","stage":"chain"}`},
		{GrantReleaseRefused{EnrollmentID: keptEnrollment, Actor: keptSession,
			Detail: RefusalDetail{Code: "NOT_YOURS", Stage: "owner"}},
			KindGrantReleaseRefused, keptEnrollment, "", "", `{"answer_id":"","code":"NOT_YOURS","stage":"owner"}`},
	} {
		t.Run(string(c.kind)+"/"+c.detail, func(t *testing.T) {
			row, err := c.event.Row()
			if err != nil {
				t.Fatal(err)
			}
			if row.Kind != c.kind || row.EnrollmentID != c.enrollment || row.RequestID != c.request || row.GrantID != c.grant || row.Actor != keptSession || len(row.Times) != 0 {
				t.Fatalf("refusal row columns: %+v", row)
			}
			holdsJSON(t, "the refusal's detail", row.Detail, c.detail)
			projected, err := ProjectDetail(row.Kind, row.Detail)
			if err != nil {
				t.Fatal(err)
			}
			holdsJSON(t, "the refusal's projected detail", projected, c.detail)
		})
	}
}

// holdsJSON compares complete parsed JSON values, ignoring object key order and whitespace.
// Missing keys, null, empty arrays, primitive types, number lexemes and array order remain distinct.
func holdsJSON(t *testing.T, what string, got []byte, want string) {
	t.Helper()
	if !reflect.DeepEqual(parsedJSON(t, got), parsedJSON(t, []byte(want))) {
		t.Errorf("%s: got JSON %s; want JSON %s", what, got, want)
	}
}

// parsedJSON is the one JSON value raw holds, each number in it read as a json.Number, so a
// number is compared as written and no integer is rounded.
func parsedJSON(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%s is no JSON: %v", raw, err)
	}
	// More is false before a stray `]` or `}` too, so the end of the input is read instead.
	if _, err := decoder.Token(); err != io.EOF {
		t.Fatalf("%s holds more than one JSON value", raw)
	}
	return value
}
