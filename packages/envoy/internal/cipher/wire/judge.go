package wire

import "time"

// JudgeTier is the tier the judge's routes give a key the model judge decides: one whose judge tag
// gives the judge seconds of it and of whose releases a person approves none
// (policy.Secret.PersonApprovesEveryRelease). Every other key answers its policy tier, agent or
// human.
const JudgeTier = "judge"

// The outcomes of a verdict (JudgeVerdict.Outcome).
const (
	// VerdictDecide is a run that asked the model, or that a check refused for good: its keys'
	// words, or its final check, decide the request.
	VerdictDecide = "decide"
	// VerdictHandOver is a run that ended before the model was asked anything (a check that
	// failed other than finally, a read of Dispatch that failed, a bound of the judge process):
	// cipherd hands the request to its person.
	VerdictHandOver = "hand-over"
)

// The words of one key's decision (JudgeVerdictKey.Word): the three the model answers. A word
// outside them is no verdict, and cipherd hands the request to its person.
const (
	VerdictGrant  = "grant"
	VerdictDeny   = "deny"
	VerdictPerson = "person"
)

// The bounds of one judge process a request can meet before any run of it starts
// (JudgeVerdict.Bound), each the detail of the one check, CheckBound, of the request.judged row
// that hands the request to its person.
const (
	// BoundKeys is a request with more keys for the judge than one run may ask the model about.
	BoundKeys = "keys"
	// BoundQueue is a request that found the judge's queue full.
	BoundQueue = "queue"
	// BoundRequesterQueue is a request whose requester already holds its places in the queue.
	BoundRequesterQueue = "requester-queue"
	// BoundHold is a request that cannot start a run with the run's whole budget of its hold left.
	BoundHold = "hold"
)

// The checks cipherd itself names in a request.judged row it writes for a verdict
// (JudgeCheck.Check).
const (
	// CheckBound is the one check of a hand-over that met a bound of the judge process, with the
	// bound's name as its detail.
	CheckBound = "bound"
	// CheckIssue is the judge's fixed check issue (R10), which hands a request to its person
	// before the model unless its reason names an open issue of a project the requester's
	// credential names, its detail starting with what failed (IssueNoKey, IssueNotFound,
	// IssueDone or IssueProject); and cipherd's name for a grant whose verdict reason names
	// another issue than the request's signed reason, or none, which cipherd does not take.
	CheckIssue = "issue"
)

// What the judge's issue check (CheckIssue) found failed, the word its detail starts with.
const (
	// IssueNoKey is a reason that names no issue key (record.IssueKeyInReason).
	IssueNoKey = "no-key"
	// IssueNotFound is a reason whose first issue key names no issue Dispatch holds.
	IssueNotFound = "not-found"
	// IssueDone is a reason that names an issue whose status is done.
	IssueDone = "done"
	// IssueProject is a reason that names an issue of a project the requester's credential does
	// not name (JudgeHeldRecord.Projects).
	IssueProject = "project"
)

// The answer codes of POST /v1/judge/verdicts that cipher-judge reads, each spelled out again as a
// literal in the broker's handler, since the broker's generated HTTP reference reads each
// refusal's code from a literal; the api package's tests hold the two to one spelling.
const (
	// CodeScopeChanged is the 409 of a grant or a refusal whose scope digest or policy revision is
	// not the record's current digest and the latest committed revision: cipherd handed the
	// request to its person in the verdict's own transaction, with one request.judged row.
	CodeScopeChanged = "SCOPE_CHANGED"
	// CodeVerdictIssueMismatch is the 409 of a grant whose verdict reason names another issue
	// than the request's signed reason, or none: cipherd took no grant and handed the request to
	// its person, with one request.judged row naming CheckIssue.
	CodeVerdictIssueMismatch = "VERDICT_ISSUE_MISMATCH"
	// CodeJudgeNotHolding is the 409 of a verdict for a record the judge does not hold (decided,
	// cancelled, expired, its hold ended, or a verdict sent again after one landed): cipherd wrote
	// nothing. GET /v1/judge/held?record= answers it with 404 for such a record.
	CodeJudgeNotHolding = "JUDGE_NOT_HOLDING"
)

// JudgeHeldResponse is GET /v1/judge/held's answer: the requests the model judge holds now, each
// with the facts the judge's six checks read and the data the model is shown of each key, and no
// secret value. A poll reads the whole set, page by page, each answer holding the page after the
// record id ?after= names.
type JudgeHeldResponse struct {
	// The held requests of this page, in record id order: each pending request whose judge_until
	// lies ahead and whose record id is past ?after=, at most 16 of them; with ?record=, that one
	// record. An empty array when none is.
	Records []JudgeHeldRecord `json:"records"`
	// Whether the broker's secret store is a development store (the memory store), the one store
	// beside which cipher-judge honours BROKER_JUDGE_TEST_SKIP_CHECKS.
	TestStore bool `json:"test_store"`
	// The record id to send as ?after= for the next page of this poll: the last record of a full
	// page. Empty once the page is the set's last, and with ?record=.
	NextAfter string `json:"next_after"`
}

// JudgeHeldRecord is one request the model judge holds, as GET /v1/judge/held answers it.
type JudgeHeldRecord struct {
	// The credential-request record the verdict names (JudgeVerdict.RecordID).
	RecordID string `json:"record_id"`
	// The request row the record belongs to.
	RequestID string `json:"request_id"`
	// The names the request asks for, in name order.
	Names []string `json:"names"`
	// The requester's own signed reason, which names the Dispatch issue.
	Reason string `json:"reason"`
	// The record's approver, the secret's owner or "anyone" for a shared secret, in whose place
	// the judge decides.
	Approver string `json:"approver"`
	// The enrollment that made the request, as it hangs off it now.
	Requester JudgeRequester `json:"requester"`
	// The projects the requester's credential names (the enrollment's projects, or those its
	// operator's entry maps its account to), which the judge's project check reads; an empty array
	// for none.
	Projects []string `json:"projects"`
	// The target the record's signed request names, which the judge's target check reads and the
	// model is shown; absent for a request that names none.
	Target *JudgeTarget `json:"target,omitempty"`
	// The grant's lifetime as the record holds it; null for a grant that lasts until its session
	// ends, which the judge decides none of.
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// When the judge's hold ends (requests.judge_until), after which cipherd takes no verdict of
	// the request and it is its person's.
	HoldEnds time.Time `json:"hold_ends"`
	// Each name's data the model is shown, in names' order, off the same policy snapshot as
	// scope_digest.
	Keys []JudgeKey `json:"keys"`
	// Each name's facts the judge's six checks read, in names' order.
	Checks []JudgeKeyChecks `json:"checks"`
	// The record's scope digest (requests.ScopeDigest), which a grant or a refusal must give back
	// unchanged.
	ScopeDigest string `json:"scope_digest"`
	// The committed policy revision the scope digest was computed under, which a grant or a
	// refusal must give back as the latest committed revision.
	PolicyRevision int64 `json:"policy_revision"`
}

// JudgeRequester is the enrollment that made a held request.
type JudgeRequester struct {
	// The enrollment's id: the judge's bounds count a requester's runs by it.
	EnrollmentID string `json:"enrollment_id"`
	// The Envoy session the enrollment recorded, "" for one that names none.
	SessionID string `json:"session_id"`
}

// JudgeTarget is the target a held request's signed locations name (R12): its kind and the
// locations as the request signed them.
type JudgeTarget struct {
	// github-repository, azure-resource-group, google-project or tailscale-device.
	Kind string `json:"kind"`
	// The signed locations: the GitHub URL of each repository, or of the account alone for
	// GitHub's account form, or the one location of a target of another kind.
	Locations []string `json:"locations"`
}

// JudgeKey is one key as the judge reads it: an entry of a held request's keys, and GET
// /v1/judge/scopes's answer for a name of tier judge.
type JudgeKey struct {
	// The key's name.
	Name string `json:"name"`
	// "judge" for a key the judge decides, else the key's policy tier, agent or human; "" for a
	// name the policy serves no longer.
	Tier string `json:"tier"`
	// The key owner's guidance tag, as the served policy holds it, "" for none: the instruction
	// the model follows for this key alone.
	Guidance string `json:"guidance"`
	// "sha256:" and the lowercase hex of the SHA-256 of the guidance's exact UTF-8 bytes, nothing
	// trimmed: the digest an admission names.
	GuidanceDigest string `json:"guidance_digest"`
	// The longest grant of the key the judge may make, its judge seconds; 0 for a key of any
	// other tier.
	MaxGrantSeconds int64 `json:"max_grant_seconds"`
	// For a profile, the stored secret it is made from, as the broker resolves it, whose judge and
	// guidance tags these are; absent for a name served as itself.
	Source string `json:"source,omitempty"`
	// The kind of target a request for the key names (its target tag, R12): github-repository,
	// azure-resource-group, google-project or tailscale-device; "" for a key that declares none.
	// The judge hands a request that names no target of it to its person, with no model call.
	TargetKind string `json:"target_kind"`
}

// JudgeKeyChecks is what the judge's six checks read of one name of a held request, as cipherd
// reads it for the answer, so the judge makes the same checks from the answer alone: the
// judge-tag and lifetime checks read judge_seconds beside the record's lifetime_seconds, the
// policy check outcome, decided, withheld and policy_error, the admin check admin, the withheld
// check withheld, and the project check private and project_error.
type JudgeKeyChecks struct {
	// The name.
	Name string `json:"name"`
	// Whether the name needs a decision, so the judge decides it; false for a name the session got
	// at once, which the grant releases beside the others.
	Decided bool `json:"decided"`
	// The name's judge tag in seconds as the policy serves it now, 0 for a name carrying none.
	JudgeSeconds int64 `json:"judge_seconds"`
	// What the policy answers for this name to the requester now: "automatic", "approval" or
	// "deny"; "" where policy_error says why it could not be read.
	Outcome string `json:"outcome"`
	// Whether the session's operator withheld the name from the session.
	Withheld bool `json:"withheld"`
	// Whether a person approves every release of the secret: one tagged admin, or an
	// anthropic-federation secret.
	Admin bool `json:"admin"`
	// Why the policy could not be read for this name (the enrollment is no longer live, Dispatch
	// could not be asked); absent when it was.
	PolicyError string `json:"policy_error,omitempty"`
	// Whether the request for this name belongs to a private project, by the secret, the
	// credential that asked or an issue its reason names, or the secret to one Dispatch does not
	// hold: a request the judge leaves to its person.
	Private bool `json:"private"`
	// Why the project of the request for this name could not be read; absent when it was.
	ProjectError string `json:"project_error,omitempty"`
}

// JudgeVerdict is POST /v1/judge/verdicts's body: one run's verdict on one held request, with what
// its request.judged row records. cipherd commits a grant or a refusal only at the record's
// current scope digest and the latest committed policy revision, and hands every other verdict's
// request to its person.
type JudgeVerdict struct {
	// The held record the verdict decides (JudgeHeldRecord.RecordID).
	RecordID string `json:"record_id"`
	// The scope digest the judge read (JudgeHeldRecord.ScopeDigest).
	ScopeDigest string `json:"scope_digest"`
	// The policy revision the judge read (JudgeHeldRecord.PolicyRevision).
	PolicyRevision int64 `json:"policy_revision"`
	// The model the judge asked, which the verdict's rows name as judge:<model>.
	Model string `json:"model"`
	// The prompt digest of the judge that asked: "sha256:" and lowercase hex.
	PromptDigest string `json:"prompt_digest"`
	// "decide" for a run that asked the model or that a check refused for good, "hand-over" for
	// one that ended before the model.
	Outcome string `json:"outcome"`
	// Each key's word and reason, for a run that asked the model: grant only when every key the
	// request needs a decision for is granted, a refusal when any is denied, and the request to its
	// person otherwise.
	Keys []JudgeVerdictKey `json:"keys"`
	// The checks the run made, in order, as its request.judged row records them; a failed check
	// marked final refuses the request.
	Checks []JudgeCheck `json:"checks"`
	// Each key's own model call, in the request's key order, as the row records them.
	Calls []JudgeCall `json:"calls"`
	// The token counts of the run's model calls together; null for a run that asked nothing.
	Usage *JudgeUsage `json:"usage"`
	// The model's reply where it did not parse, clamped; absent for none.
	RawAnswer string `json:"raw_answer,omitempty"`
	// What failed where the model gave no verdict; absent for none.
	Error string `json:"error,omitempty"`
	// The bound of the judge process a hand-over met before any run (keys, queue,
	// requester-queue or hold), which its row names as its one check; absent for any other run.
	Bound string `json:"bound,omitempty"`
}

// JudgeVerdictKey is one key's decision in a verdict.
type JudgeVerdictKey struct {
	// The key.
	Name string `json:"name"`
	// "grant", "deny" or "person", the model's word; any other is no verdict.
	Word string `json:"word"`
	// The model's reason, which for a grant names the issue of the request's signed reason.
	Reason string `json:"reason"`
}

// JudgeCheck is one check a run made, as a request.judged row records it.
type JudgeCheck struct {
	// The check's name: judge-tag, lifetime, policy, admin, withheld, project, dispatch, issue,
	// target, admitted or bound.
	Check string `json:"check"`
	// Whether it passed.
	Passed bool `json:"passed"`
	// What a check that failed read; absent for one that passed. An issue check's detail starts
	// no-key, not-found, done or project, for a reason with no issue key, an issue Dispatch does
	// not hold, a done issue or one outside the requester's credential projects.
	Detail string `json:"detail,omitempty"`
	// Whether a failed check refuses the request for good rather than handing it to its person.
	Final bool `json:"final,omitempty"`
}

// JudgeCall is one key's model call, as a request.judged row records it.
type JudgeCall struct {
	// The key the call decided.
	Key string `json:"key"`
	// What the call did: "granted", "denied", "person", or "failed" for no verdict.
	Verdict string `json:"verdict"`
	// The call's reason.
	Reason string `json:"reason"`
	// What failed where the call gave no verdict; absent for none.
	Error string `json:"error,omitempty"`
	// The call's reply where it did not parse; absent for none.
	RawAnswer string `json:"raw_answer,omitempty"`
}

// JudgeUsage is the token counts a run's model calls reported together.
type JudgeUsage struct {
	// The prompt's tokens.
	Input int64 `json:"input"`
	// The reply's tokens.
	Output int64 `json:"output"`
	// The prompt tokens written to the provider's cache.
	CacheWrite int64 `json:"cache_write"`
	// The prompt tokens read from the provider's cache.
	CacheRead int64 `json:"cache_read"`
	// The reasoning tokens.
	Reasoning int64 `json:"reasoning"`
	// Whether the provider reported any counts at all, so zeros read as its silence otherwise.
	Metered bool `json:"metered"`
}

// JudgeVerdictResponse is POST /v1/judge/verdicts's answer for a verdict cipherd committed.
type JudgeVerdictResponse struct {
	// What became of the request, as its request.judged row says: "granted", "refused" (the
	// judge's refusal, or an approval the current policy turned into the request's own denial),
	// "handed to the person", or "unknown" where the approval's COMMIT failed and whether it
	// applied could not be read.
	Verdict string `json:"verdict"`
}
