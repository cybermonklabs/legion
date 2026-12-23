package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// wToBCompatibilityListVersion is the version of the W-to-B compatibility list the registry
// encodes. Every rule the registry gives carries it, and the comparator refuses a rule that
// carries another, so a rule written outside the registry cannot pass as the list's.
const wToBCompatibilityListVersion = "w-to-b-compatibility-list-md@v2"

type identifierCredentialKind string

// credPersonalSettings presents idref-settings, the personal token the rows of B's settings writes
// present (identifierSettingsWrites): it holds person, and settings where the build knows that
// scope (signInAndMintTokens).
const (
	credPersonCookie     identifierCredentialKind = "person-cookie"
	credPersonalPerson   identifierCredentialKind = "personal-person"
	credPersonalRead     identifierCredentialKind = "personal-read"
	credPersonalSettings identifierCredentialKind = "personal-settings"
	credBrokerPerson     identifierCredentialKind = "broker-person"
	credSharedAgent      identifierCredentialKind = "shared-agent"
	credUnauthenticated  identifierCredentialKind = "unauthenticated"
)

// identifierWToBReplay is how a request stands to its idempotency key. The first four values are
// the key origins of the list's keyed-answer table; the last three name a repeat whose answer
// does not come from the stored row alone, and such a request names its key origin in
// identifierWToBRequest.KeyOrigin.
type identifierWToBReplay int

const (
	wtobReplayNone identifierWToBReplay = iota
	wtobReplayFresh
	wtobReplayBCreated
	wtobReplayWCreated
	wtobReplayRecovered
	wtobReplayLostAnswer
	wtobReplayResumed
)

func (r identifierWToBReplay) String() string {
	switch r {
	case wtobReplayNone:
		return "none"
	case wtobReplayFresh:
		return "fresh"
	case wtobReplayBCreated:
		return "B-created"
	case wtobReplayWCreated:
		return "W-created"
	case wtobReplayRecovered:
		return "recovered"
	case wtobReplayLostAnswer:
		return "lost-answer"
	case wtobReplayResumed:
		return "resumed"
	}
	return "replay(" + strconv.Itoa(int(r)) + ")"
}

// identifierWToBShape is the answer-shape row of the list's keyed-answer table a case stands in
// (identifierWToBClassify). wtobShapeNone is no row: a read, or a pair of answers no row names.
// wtobShapeRefusedWriteRepeat is the route table's repeat of a key B created where W refused before
// its keyed layer, in the one cell an entry names. wtobShapeGap is a row the list marks as not
// exercised, where no entry applies.
type identifierWToBShape int

const (
	wtobShapeNone identifierWToBShape = iota
	wtobShapeObject
	wtobShapeEmptyOrArray
	wtobShapeRefusal
	wtobShapeRecovered
	wtobShapeLostOrResumed
	wtobShapeRefusedWrite
	wtobShapeRefusedWriteRepeat
	wtobShapeGap
)

func (s identifierWToBShape) String() string {
	switch s {
	case wtobShapeNone:
		return "none"
	case wtobShapeObject:
		return "object 2xx"
	case wtobShapeEmptyOrArray:
		return "204 or bare array"
	case wtobShapeRefusal:
		return "refusal"
	case wtobShapeRecovered:
		return "recovered or re-read answer"
	case wtobShapeLostOrResumed:
		return "lost-answer or resumed status change"
	case wtobShapeRefusedWrite:
		return "write W refused and B handles"
	case wtobShapeRefusedWriteRepeat:
		return "repeat of a write W refused and B handled"
	case wtobShapeGap:
		return "gap"
	}
	return "shape(" + strconv.Itoa(int(s)) + ")"
}

// identifierWToBEntry is one entry of the list: its id as the list names it and its two builders,
// one for a case's answer and one for an R4 observation's own tables, logs and probes. A builder
// adds to out only the rules its entry's text gives for the case, and answers an error where the
// case is in the entry's state but a clause cannot be met exactly.
type identifierWToBEntry struct {
	ID          string
	Answer      func(c *identifierWToBCase, out *identifierWToBRules) error
	Observation func(c *identifierWToBObservationCase, out *identifierWToBRules) error
}

// identifierWToBList is the list, entry by entry in the list's order, which is also the order in
// which several path rules at one location run.
var identifierWToBList = []identifierWToBEntry{
	{"WB-1", wtobWB1Answer, wtobWB1Observation},
	{"WB-2", wtobWB2Answer, wtobWB2Observation},
	{"WB-3", wtobWB3Answer, wtobWB3Observation},
	{"WB-4a", wtobWB4aAnswer, wtobWB4aObservation},
	{"WB-4b", wtobWB4bAnswer, wtobWB4bObservation},
	{"WB-4c", wtobWB4cAnswer, wtobWB4cObservation},
	{"WB-4d", wtobWB4dAnswer, wtobWB4dObservation},
	{"WB-5", wtobWB5Answer, wtobWB5Observation},
	{"WB-6a", wtobWB6aAnswer, wtobWB6aObservation},
	{"WB-6b", wtobWB6bAnswer, wtobWB6bObservation},
	{"WB-6c", wtobWB6cAnswer, wtobWB6cObservation},
	{"WB-6d", wtobWB6dAnswer, wtobWB6dObservation},
	{"WB-6f", wtobWB6fAnswer, wtobWB6fObservation},
	{"WB-6e", wtobWB6eAnswer, wtobWB6eObservation},
	{"WB-7", wtobWB7Answer, wtobWB7Observation},
	{"WB-8", wtobWB8Answer, wtobWB8Observation},
	{"WB-9a", wtobWB9aAnswer, wtobWB9aObservation},
	{"WB-9b", wtobWB9bAnswer, wtobWB9bObservation},
	{"WB-9c", wtobWB9cAnswer, wtobWB9cObservation},
	{"WB-9d", wtobWB9dAnswer, wtobWB9dObservation},
	{"WB-10a", wtobWB10aAnswer, wtobWB10aObservation},
	{"WB-10b", wtobWB10bAnswer, wtobWB10bObservation},
	{"WB-10c", wtobWB10cAnswer, wtobWB10cObservation},
	{"WB-11a", wtobWB11aAnswer, wtobWB11aObservation},
	{"WB-11b", wtobWB11bAnswer, wtobWB11bObservation},
	{"WB-11c", wtobWB11cAnswer, wtobWB11cObservation},
	{"WB-11d", wtobWB11dAnswer, wtobWB11dObservation},
	{"WB-12a", wtobWB12aAnswer, wtobWB12aObservation},
	{"WB-12b", wtobWB12bAnswer, wtobWB12bObservation},
	{"WB-12c", wtobWB12cAnswer, wtobWB12cObservation},
	{"WB-12d", wtobWB12dAnswer, wtobWB12dObservation},
	{"WB-12e", wtobWB12eAnswer, wtobWB12eObservation},
	{"WB-13", wtobWB13Answer, wtobWB13Observation},
	{"WB-14a", wtobWB14aAnswer, wtobWB14aObservation},
	{"WB-14c", wtobWB14cAnswer, wtobWB14cObservation},
	{"WB-15", wtobWB15Answer, wtobWB15Observation},
	{"WB-16", wtobWB16Answer, wtobWB16Observation},
	{"WB-17", wtobWB17Answer, wtobWB17Observation},
	{"WB-18", wtobWB18Answer, wtobWB18Observation},
	{"WB-19", wtobWB19Answer, wtobWB19Observation},
	{"WB-20", wtobWB20Answer, wtobWB20Observation},
	{"WB-21", wtobWB21Answer, wtobWB21Observation},
	{"WB-23", wtobWB23Answer, wtobWB23Observation},
	{"WB-24", wtobWB24Answer, wtobWB24Observation},
	{"WB-25", wtobWB25Answer, wtobWB25Observation},
	{"WB-26", wtobWB26Answer, wtobWB26Observation},
	{"WB-27", wtobWB27Answer, wtobWB27Observation},
	{"WB-29", wtobWB29Answer, wtobWB29Observation},
	{"WB-30", wtobWB30Answer, wtobWB30Observation},
	{"WB-31", wtobWB31Answer, wtobWB31Observation},
	{"WB-32", wtobWB32Answer, wtobWB32Observation},
	{"WB-33", wtobWB33Answer, wtobWB33Observation},
	{"WB-34", wtobWB34Answer, wtobWB34Observation},
	{"WB-35", wtobWB35Answer, wtobWB35Observation},
	{"WB-36", wtobWB36Answer, wtobWB36Observation},
	{"WB-38", wtobWB38Answer, wtobWB38Observation},
	{"WB-39", wtobWB39Answer, wtobWB39Observation},
	{"WB-40", wtobWB40Answer, wtobWB40Observation},
	{"WB-41", wtobWB41Answer, wtobWB41Observation},
	{"WB-42", wtobWB42Answer, wtobWB42Observation},
	{"WB-43", wtobWB43Answer, wtobWB43Observation},
	{"WB-44", wtobWB44Answer, wtobWB44Observation},
	{"WB-45", wtobWB45Answer, wtobWB45Observation},
	{"WB-48", wtobWB48Answer, wtobWB48Observation},
	{"WB-49", wtobWB49Answer, wtobWB49Observation},
	{"WB-50", wtobWB50Answer, wtobWB50Observation},
	{"WB-51", wtobWB51Answer, wtobWB51Observation},
	{"WB-52", wtobWB52Answer, wtobWB52Observation},
	{"WB-53", wtobWB53Answer, wtobWB53Observation},
	{"WB-54", wtobWB54Answer, wtobWB54Observation},
	{"WB-55", wtobWB55Answer, wtobWB55Observation},
	{"WB-56", wtobWB56Answer, wtobWB56Observation},
	{"WB-57", wtobWB57Answer, wtobWB57Observation},
	{"WB-58", wtobWB58Answer, wtobWB58Observation},
	{"WB-59", wtobWB59Answer, wtobWB59Observation},
	{"WB-60", wtobWB60Answer, wtobWB60Observation},
	{"WB-61", wtobWB61Answer, wtobWB61Observation},
	{"WB-62", wtobWB62Answer, wtobWB62Observation},
	{"WB-63", wtobWB63Answer, wtobWB63Observation},
	{"WB-64", wtobWB64Answer, wtobWB64Observation},
	{"WB-65", wtobWB65Answer, wtobWB65Observation},
	{"WB-66", wtobWB66Answer, wtobWB66Observation},
	{"WB-67", wtobWB67Answer, wtobWB67Observation},
	{"WB-68", wtobWB68Answer, wtobWB68Observation},
	{"WB-69", wtobWB69Answer, wtobWB69Observation},
	{"WB-70", wtobWB70Answer, wtobWB70Observation},
	{"WB-71", wtobWB71Answer, wtobWB71Observation},
	{"WB-72", wtobWB72Answer, wtobWB72Observation},
	{"WB-73", wtobWB73Answer, wtobWB73Observation},
	{"WB-74", wtobWB74Answer, wtobWB74Observation},
	{"WB-75", wtobWB75Answer, wtobWB75Observation},
	{"WB-76", wtobWB76Answer, wtobWB76Observation},
	{"WB-77", wtobWB77Answer, wtobWB77Observation},
	{"WB-79", wtobWB79Answer, wtobWB79Observation},
	{"WB-80", wtobWB80Answer, wtobWB80Observation},
	{"WB-81", wtobWB81Answer, wtobWB81Observation},
	{"WB-82", wtobWB82Answer, wtobWB82Observation},
	{"WB-83", wtobWB83Answer, wtobWB83Observation},
	{"WB-84", wtobWB84Answer, wtobWB84Observation},
	{"WB-85", wtobWB85Answer, wtobWB85Observation},
	{"WB-86", wtobWB86Answer, wtobWB86Observation},
	{"WB-87", wtobWB87Answer, wtobWB87Observation},
	{"WB-88", wtobWB88Answer, wtobWB88Observation},
	{"WB-89", wtobWB89Answer, wtobWB89Observation},
	{"WB-90", wtobWB90Answer, wtobWB90Observation},
	{"WB-91", wtobWB91Answer, wtobWB91Observation},
}

// identifierWToBAfterTables are the tables whose rows after a request the list's builders bind
// members to (identifierWToBCase.LeftAfter): the comments, mentions and deliveries a write's
// recipients come from, the documents with the rows their approval state is derived from
// (api/reviews.go applyApprovals: the newest review, the open approval asks, the newest version and
// any retirement) and their deletions, the Inbox's threads, the messages a reply's thread root is
// found through, the asks and projects an ask's asked-of person is read from, a document's
// question-map revisions, the rows a revision bump's fold keeps beside those it deletes, and a
// project's delivery-rank setting and revision, which WB-34 and WB-17 bind a project's rank_order
// and rank_revision to. Only these tables' rows outlive a comparison's delta
// (identifierRequestEffectDelta.AfterRows): an R4 window's snapshot reads every table of the
// schema, and keeping it whole for every answer would multiply a shard's memory.
var identifierWToBAfterTables = []string{
	"artifact_deletions",
	"artifact_retirements",
	"artifact_reviews",
	"artifact_versions",
	"artifacts",
	"ask_followers",
	"asks",
	"comment_deliveries",
	"comment_mentions",
	"comments",
	"delivery_rank_project_revisions",
	"messages",
	"project_rank_orders",
	"projects",
	"question_document_revisions",
	"user_threads",
}

// identifierWToBCase is one answer of a case as the registry chooses entries by: the comparison's
// mode, the case and answer names, both answers (left W, right B, or H in a W-to-H comparison),
// the request and the fixture values the case fixes. Shape, Origin and Preference are the case's
// coordinates in the keyed-answer table, which identifierWToBRulesFor sets before any builder
// runs. LeftAfter and RightAfter are each side's rows after the request, by table, of each table
// of identifierWToBAfterTables that side's after snapshot read, unchanged rows included
// (identifierWToBAfterRows), so a builder can bind a member to a row the write read but did not
// change; nil where the side has no snapshot. WTables and BTables are the own tables of the R4
// observation that holds the answer, each side's, so a builder can bind a member to what that
// side's own observation recorded beside the answer; nil outside an R4 observation.
type identifierWToBCase struct {
	Mode                  identifierComparisonMode
	CaseID                string
	Answer                string
	W, B                  identifierObservedAnswer
	Request               identifierWToBRequest
	Fixture               identifierWToBFixture
	Shape                 identifierWToBShape
	Origin                identifierWToBReplay
	Preference            bool
	LeftAfter, RightAfter map[string]identifierSnapshotTable
	WTables, BTables      map[string][]r4TableRow
}

// identifierWToBRequest is the request of a case. Prefer is the exact
// `return=representation; include="dispatch-recipients"`. Token is the personal token the
// request's Authorization presented to the right side (B, or H in a W-to-H comparison), as that
// side's database holds it. LoneCRValues is each decoded value of an identifier field of the
// request (H's identifier inventory) that holds a CR not followed by LF: in a W-to-H comparison no
// entry lets through a difference whose value holds one of them. WindowAnswers is how many
// answers' effects the answer's window holds where the case gives one window to answers that share
// one flight, and so name the same events; zero or one is the answer's own alone. BrokerTie is the
// tie the verification of the broker token the request presented writes (identifierBrokerTies),
// zero where it presented none.
type identifierWToBRequest struct {
	Method, Pattern, Path, RawQuery string
	Body                            []byte
	IdempotencyKey                  string
	Prefer                          bool
	Credential                      identifierCredentialKind
	Token                           identifierSentToken
	ProvedSession                   string
	BrokerTie                       identifierBrokerTie
	Replay                          identifierWToBReplay
	KeyOrigin                       identifierWToBReplay
	LoneCRValues                    []string
	WindowAnswers                   int
}

// identifierWToBFixture holds the values a case's fixture fixes that neither side's delta holds.
type identifierWToBFixture struct {
	Recipients *expectedWriteRecipients
	// AnswerRecipients is, by R4 answer name, the recipients the fixture fixes for that answer's
	// write, where they differ from answer to answer.
	AnswerRecipients map[string]expectedWriteRecipients
	// InboxPerson is, by event id, the logins whose Inbox the fixture makes the event reach.
	InboxPerson map[int64][]string
	// EventSubjects is, by event id, the owner topic subjects of an event the case's earlier window
	// appended, which a repeat's recipients name.
	EventSubjects map[int64][]string
	Roster        []map[string]any
	RetryAfter    string
	// SessionListStatus is the status the case's listener stand-in answers each session-list read
	// with, bodiless, where it refuses the list that way; zero where it serves the list.
	SessionListStatus int
	// AsksBySession and WaitingCount are the case's stored asks as the Inbox's filters read them.
	AsksBySession []map[string]any
	WaitingCount  *int64
	Project       string
	// RoleRoutes is, by answer name, the role the case's setup routed an issue to or claimed before
	// that answer's request, with the role's claim when the request was sent, which WB-1's kept-role,
	// pending-role, unresolved-role and unrecorded-holder patterns are built from.
	RoleRoutes map[string]identifierWToBRoleRoute
	// RoleClaims is, by answer name, the right side's envoy_roles record of the role that answer
	// names, read once the answer came back, which WB-73 holds the answer's claimed_at and
	// holder_epoch to.
	RoleClaims map[string]identifierWToBRoleClaim
	// ModelTexts is, W's first, the text each side's model stand-in got for the case's own model
	// calls, in the order sent (modeltest.Request.Text), as the case's exchange hook read it at the
	// request; nil where the case reads none. WB-75 holds each call's input_tokens to its own side's.
	ModelTexts *[2][]string
	// InterestReadsFailed is, by answer name, each answer sent on a stack whose interest reads through
	// Envoy fail by the stack's own setup: its Envoy URL refused a connection when the stack started
	// (r4NativeEnvoyRefuses), or the case's stub answered every interest read of the answer's window
	// in place of the listener (r4NativeFaultProxy.StubbedInterestReads). WB-1's unknown audience
	// where the listener read failed is built from it.
	InterestReadsFailed map[string]bool
	// AttemptPlans is, by answer name, the attempts the case's own inputs make B record for the one
	// session or role its write targets, in order: the mode the request asks for, the attempts its
	// stand-ins force and the state its listener answers (r4NativeListenerAttempt and its siblings).
	// WB-1's planned-attempts pattern holds each attempted item to it.
	AttemptPlans map[string][]identifierWToBPlannedAttempt
	// Predicted is, by answer name ("" for a case of one answer: a refusal-build form, a reply step),
	// the write_recipients value the case's inputs predict (identifierWToBPrediction,
	// wtobPredictedWant).
	Predicted map[string]identifierWToBPrediction
	// Nested is, by answer name, the answers whose requests the case sends inside that answer's
	// window, whose own events' interest reads B makes there too (wtobWriteReads).
	Nested map[string][]string
	// DirectRoot is the direct message a reply case sent a session, from the values the case sends
	// it with, which WB-5 reads on a replay of a session's reply in its thread
	// (wtobDirectReplyReplay).
	DirectRoot *identifierWToBDirectRoot
	// RereadRoutes are the keyed routes whose replay re-reads its post at B, as the harness pins
	// them (identifierKeyedRereadRoutesAtB), and StoredHeaders the headers B's request_keys row
	// stored when the key's first request wrote it: WB-4b holds the replay of such a route to the
	// Vary those headers hold.
	RereadRoutes  map[identifierWToBRouteKey]bool
	StoredHeaders http.Header
	// IssueRoot is the root a reply case's seed posted on an issue, as the case sent it, which WB-5
	// reads on a replay of the reply (wtobIssueReplyReplay); nil where the root is on no issue.
	IssueRoot *identifierWToBIssueRoot
	// KeptReply is a step of a reply case whose seed sent its item to a role no session held, as the
	// case sent it, which WB-51 is built from; nil on every other case.
	KeptReply *identifierWToBKeptReply
	// DefinitionSeed is, on a step of a reply case that answers a definition, the definition the
	// case's seed created on B, which WB-52 and WB-53 are built from; nil on every other case.
	DefinitionSeed *identifierWToBDefinitionSeed
	// RewriteRun is, on a case that starts an ask's rewrite, the run the case's model stand-in
	// scripts, which WB-52's ask_rewrites rule is built from; nil on every other case.
	RewriteRun *identifierWToBRewriteRun
}

// identifierWToBIssueRoot is a root a case posted on an issue: the login of the person it was sent
// as (Author), the issue's key and its project's, and the type of the event a reply to it appends
// (Event: comment.answered or message.answered).
type identifierWToBIssueRoot struct {
	Author, Issue, Project, Event string
}

// identifierWToBKeptReply is a reply step whose seed sent its item to role:<Role> while no session
// held the role, waited until the attempt settled and then had the session Replier claim the role
// with no previous holder: the step's name (lf, crlf, first, replay or repeat, in the order the
// case sends them), whether the item is a comment mention (else a message), and the item W's seed
// sent and B's, by side.
type identifierWToBKeptReply struct {
	Role, Replier, Step string
	Comment             bool
	Items               [2]string
}

// identifierWToBDefinitionSeed is a definition a case's seed created on B: the span of its POST
// from the harness's send to its answer, and the endpoint the stacks run Define's model group at.
type identifierWToBDefinitionSeed struct {
	Span          identifierTimeWindow
	ModelEndpoint string
}

// identifierWToBRewriteRun is an ask's rewrite run as the case scripts it: Outcome is the
// ask_rewrites state the stand-in's scripted reply leaves the run in, "failed" or "rewritten".
type identifierWToBRewriteRun struct {
	Outcome string
}

// identifierWToBPlannedAttempt is one attempt a case's inputs plan: its number, its delivery mode,
// its state and whether the listener kept the copy. Role is the role a role target names, "" where
// the write targets a session; Holder is the session the case makes that role resolve to, "" where
// it resolves to none. Held is a pending attempt whose last send the case holds at the listener,
// which accepts it and answers it only later, so B's relay has not counted that send as a failed
// try; every other pending attempt's sends each failed.
type identifierWToBPlannedAttempt struct {
	Attempt         int64
	Delivery, State string
	Kept, Held      bool
	Role, Holder    string
}

// identifierWToBRoleRoute is a role the case's setup routed an issue to (Issue) or claimed, and the
// claim of the role the case held when its request was sent: wtobRoleUnclaimed where it seeded
// none, wtobRoleClaimed where it seeded one, held by the session Holder; wtobRoleUnresolved where
// it seeded one for Holder and kept the listener from resolving the role (the session bucket
// withheld); wtobRoleHolderUnrecorded where it claimed the role for Holder, a session no session
// registration names.
type identifierWToBRoleRoute struct {
	Issue, Role, Claim, Holder string
}

// identifierWToBDirectRoot is a person's message on no issue, replying to nothing, that a case sent:
// the login of the person it was sent as (Author), its target and its body, and whether the case
// accepted a delivery of it as the session's user turn (TakenAsTurn).
type identifierWToBDirectRoot struct {
	Author, Target, Body string
	TakenAsTurn          bool
}

// identifierWToBObservationCase is an R4 observation as the registry chooses entries by.
// Requests is, by answer name, what the case knows of each answer's request beyond its Sent
// (replay state, proved session, lone-CR values); LoneCRValues holds for every answer. LeftAfter
// and RightAfter are each side's rows at the end of its last window (identifierWToBObservationAfter),
// nil where the side kept no window snapshot.
type identifierWToBObservationCase struct {
	Mode                  identifierComparisonMode
	CaseID                string
	W, B                  r4Observation
	Fixture               identifierWToBFixture
	LoneCRValues          []string
	Requests              map[string]identifierWToBRequest
	LeftAfter, RightAfter map[string]identifierSnapshotTable
}

// identifierWToBRules is what the list permits for one case: answer rules, path rules and
// take-outs.
type identifierWToBRules struct {
	Answer   []identifierCompatibilityRule
	Paths    []identifierWToBPathRule
	TakeOuts []identifierWToBTakeOut
}

// identifierWToBObservationRules is the list for an R4 observation: the rules of its own tables,
// logs and probes, and each answer's by name.
type identifierWToBObservationRules struct {
	Observation identifierWToBRules
	Answers     map[string]identifierWToBRules
}

// identifierWToBPathRule is a rule at each location At matches (identifierPathMatches): an answer
// body ("$..."), a row ("table:<table>[*]..."), a call ("effect:<log>-calls[*]...") or a log
// attribute ("log:<stream>[*].<attr>").
type identifierWToBPathRule struct {
	At   string
	Rule identifierCompatibilityRule
}

// identifierWToBTakeOut removes from one side (0 left, 1 right) items only that side holds, before
// the comparison: calls of an answer's call log by index as captured, rows by key or a whole table,
// lines of an R4 log stream by index or, where Attrs names any, only those attributes of each line,
// and amounts of that side's counters. Each item must exist and be taken once; Source names what
// the entry takes, for the binding each removal records.
type identifierWToBTakeOut struct {
	Entry, Source string
	Side          int
	Log           string
	Calls         []int
	Table         string
	Rows          []string
	WholeTable    bool
	Stream        string
	Lines         []int
	Attrs         []string
	Probes        map[string]int64
}

// identifierWToBRulesFor runs every entry's answer builder on c, after setting c's keyed-answer
// coordinates, and answers the union of their rules and every builder's error, named by its entry.
func identifierWToBRulesFor(c identifierWToBCase) (identifierWToBRules, []string) {
	var out identifierWToBRules
	var errs []string
	if err := identifierWToBClassify(&c); err != nil {
		errs = append(errs, "compat list keyed-answer table: "+err.Error())
	}
	for _, entry := range identifierWToBList {
		entryCase := c
		var rules identifierWToBRules
		if err := entry.Answer(&entryCase, &rules); err != nil {
			errs = append(errs, fmt.Sprintf("compat rule %s: %v", entry.ID, err))
		}
		identifierWToBStamp(entry.ID, &rules)
		out.Answer = append(out.Answer, rules.Answer...)
		out.Paths = append(out.Paths, rules.Paths...)
		out.TakeOuts = append(out.TakeOuts, rules.TakeOuts...)
	}
	return out, errs
}

// identifierWToBObservationRulesFor runs every entry's observation builder on c and, for each
// answer both sides hold, every answer builder; an answer's errors are named by the answer.
func identifierWToBObservationRulesFor(c identifierWToBObservationCase) (identifierWToBObservationRules, []string) {
	out := identifierWToBObservationRules{Answers: map[string]identifierWToBRules{}}
	var errs []string
	for _, entry := range identifierWToBList {
		entryCase := c
		var rules identifierWToBRules
		if err := entry.Observation(&entryCase, &rules); err != nil {
			errs = append(errs, fmt.Sprintf("compat rule %s: %v", entry.ID, err))
		}
		identifierWToBStamp(entry.ID, &rules)
		out.Observation.Answer = append(out.Observation.Answer, rules.Answer...)
		out.Observation.Paths = append(out.Observation.Paths, rules.Paths...)
		out.Observation.TakeOuts = append(out.Observation.TakeOuts, rules.TakeOuts...)
	}
	for _, name := range sortedMapKeys(c.W.Answers, c.B.Answers) {
		answerCase, ok := identifierWToBObservationAnswer(c, name)
		if !ok {
			continue
		}
		rules, answerErrs := identifierWToBRulesFor(answerCase)
		out.Answers[name] = rules
		for _, err := range answerErrs {
			errs = append(errs, "answer:"+name+": "+err)
		}
	}
	return out, errs
}

// identifierWToBAnswerCaseOf is the case cfg.WToB names, as a comparison of the answers left and
// right in cfg's mode runs the registry on it: with both answers, each side's after rows and the
// request filled from the answers' Sent.
func identifierWToBAnswerCaseOf(cfg identifierComparisonConfig, left, right identifierObservedAnswer) identifierWToBCase {
	c := *cfg.WToB
	c.Mode, c.W, c.B = cfg.Mode, left, right
	c.LeftAfter, c.RightAfter = identifierWToBAfterRows(left), identifierWToBAfterRows(right)
	c.Request = identifierWToBFillRequest(c.Request, right.Sent, left.Sent)
	return c
}

// identifierWToBObservationCaseOf is the case cfg.WToB names, as a comparison of the observations
// left and right in cfg's mode runs the registry on it: with both observations and each side's
// rows at the end of its last window.
func identifierWToBObservationCaseOf(cfg r4ComparisonConfig, left, right r4Observation) identifierWToBObservationCase {
	c := *cfg.WToB
	c.Mode, c.W, c.B = cfg.Mode, left, right
	c.LeftAfter, c.RightAfter = identifierWToBObservationAfter(left), identifierWToBObservationAfter(right)
	return c
}

// identifierWToBObservationAnswer is answer name of c as a case of its own, its request what c's
// Requests holds for it filled from the answers' Sent, false where a side lacks the answer.
func identifierWToBObservationAnswer(c identifierWToBObservationCase, name string) (identifierWToBCase, bool) {
	w, wOK := c.W.Answers[name]
	b, bOK := c.B.Answers[name]
	if !wOK || !bOK {
		return identifierWToBCase{}, false
	}
	request := identifierWToBFillRequest(c.Requests[name], b.Sent, w.Sent)
	request.LoneCRValues = slices.Concat(c.LoneCRValues, request.LoneCRValues)
	return identifierWToBCase{
		Mode: c.Mode, CaseID: c.CaseID, Answer: name, W: w, B: b, Request: request, Fixture: c.Fixture,
		LeftAfter: identifierWToBAfterRows(w), RightAfter: identifierWToBAfterRows(b), WTables: c.W.Tables, BTables: c.B.Tables,
	}, true
}

// identifierWToBAfterRows is the rows of a's after snapshot, as its effect capture kept them
// (identifierRequestEffectDelta.AfterRows), nil where a has no capture.
func identifierWToBAfterRows(a identifierObservedAnswer) map[string]identifierSnapshotTable {
	if a.RequestEffects == nil {
		return nil
	}
	return a.RequestEffects.AfterRows
}

// identifierWToBObservationAfter is the rows of obs's storage at the end of its last window: the
// after snapshot of the answer whose window ends last, a later name winning a tie. A side's
// windows run one after another on one stack, so no earlier window saw a later row; an observation
// with no window snapshot gives nil.
func identifierWToBObservationAfter(obs r4Observation) map[string]identifierSnapshotTable {
	var after map[string]identifierSnapshotTable
	var end time.Time
	for _, name := range slices.Sorted(maps.Keys(obs.Answers)) {
		d := obs.Answers[name].RequestEffects
		if d == nil || d.AfterRows == nil || d.Window.End.Before(end) {
			continue
		}
		after, end = d.AfterRows, d.Window.End
	}
	return after
}

// identifierWToBRequestOf is the part of a case's request its sent request gives.
func identifierWToBRequestOf(sent *identifierSentRequest) identifierWToBRequest {
	return identifierWToBFillRequest(identifierWToBRequest{}, sent)
}

// identifierWToBFillRequest is request with each field its sent requests give, the first that
// gives it, where request leaves the field empty; Prefer holds where any of them carries it.
func identifierWToBFillRequest(request identifierWToBRequest, sent ...*identifierSentRequest) identifierWToBRequest {
	for _, s := range sent {
		if s == nil {
			continue
		}
		fill := func(field *string, value string) {
			if *field == "" {
				*field = value
			}
		}
		fill(&request.Method, s.Method)
		fill(&request.Pattern, s.Pattern)
		fill(&request.Path, s.Path)
		fill(&request.RawQuery, s.RawQuery)
		fill(&request.IdempotencyKey, s.IdempotencyKey)
		if request.Body == nil {
			request.Body = s.Body
		}
		if request.Credential == "" {
			request.Credential = s.Credential
		}
		if request.BrokerTie == (identifierBrokerTie{}) {
			request.BrokerTie = s.BrokerTie
		}
		if request.Token == (identifierSentToken{}) {
			request.Token = s.Token
		}
		request.Prefer = request.Prefer || s.Prefer
	}
	return request
}

// identifierWToBStamp gives each rule of rules the list's version where it carries none and id
// where it names none, and each take-out id as its entry where it names none.
func identifierWToBStamp(id string, rules *identifierWToBRules) {
	stamp := func(rule *identifierCompatibilityRule) {
		if rule.ID == "" {
			rule.ID = id
		}
		if rule.Version == "" {
			rule.Version = wToBCompatibilityListVersion
		}
	}
	for i := range rules.Answer {
		stamp(&rules.Answer[i])
	}
	for i := range rules.Paths {
		stamp(&rules.Paths[i].Rule)
	}
	for i := range rules.TakeOuts {
		if rules.TakeOuts[i].Entry == "" {
			rules.TakeOuts[i].Entry = id
		}
	}
}

// identifierWToBCloneRules is rules with slices of its own, so stamping it leaves the caller's be.
func identifierWToBCloneRules(rules identifierWToBRules) identifierWToBRules {
	return identifierWToBRules{Answer: slices.Clone(rules.Answer), Paths: slices.Clone(rules.Paths), TakeOuts: slices.Clone(rules.TakeOuts)}
}

// identifierWToBApply puts rules and errs on cfg, each rule stamped with the list's version where
// it carries none. cfg then runs no registry of its own (WToB), so a test can hold one builder's
// rules alone.
func identifierWToBApply(cfg *identifierComparisonConfig, rules identifierWToBRules, errs []string) {
	rules = identifierWToBCloneRules(rules)
	identifierWToBStamp("", &rules)
	cfg.CompatRules = slices.Concat(cfg.CompatRules, rules.Answer)
	cfg.CompatPaths = slices.Concat(cfg.CompatPaths, rules.Paths)
	cfg.CompatTakeOuts = slices.Concat(cfg.CompatTakeOuts, rules.TakeOuts)
	cfg.CompatErrors = slices.Concat(cfg.CompatErrors, errs)
	cfg.WToB = nil
}

// identifierWToBApplyR4 puts an R4 observation's rules on cfg: its own on cfg, each answer's on
// that answer's configuration, and errs on cfg. cfg then runs no registry of its own.
func identifierWToBApplyR4(cfg *r4ComparisonConfig, rules identifierWToBObservationRules, errs []string) {
	own := identifierWToBCloneRules(rules.Observation)
	identifierWToBStamp("", &own)
	cfg.CompatRules = slices.Concat(cfg.CompatRules, own.Answer)
	cfg.CompatPaths = slices.Concat(cfg.CompatPaths, own.Paths)
	cfg.CompatTakeOuts = slices.Concat(cfg.CompatTakeOuts, own.TakeOuts)
	cfg.CompatErrors = slices.Concat(cfg.CompatErrors, errs)
	cfg.WToB = nil
	if len(rules.Answers) == 0 {
		return
	}
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for _, name := range slices.Sorted(maps.Keys(rules.Answers)) {
		answer := cfg.AnswerConfigs[name]
		identifierWToBApply(&answer, rules.Answers[name], nil)
		cfg.AnswerConfigs[name] = answer
	}
}

// identifierKeyedAnswerKept is B's limit on a keyed answer it keeps (keyedAnswerKept,
// api/request_keys.go:140 at B); an answer past it is delivered early, a cell the list leaves
// unexercised.
const identifierKeyedAnswerKept = 1 << 20

// identifierWToBRouteKey is a route by its method and pattern.
type identifierWToBRouteKey struct{ Method, Pattern string }

// The routes of the writes W refuses at its scope gate, its router or its daemon check and B
// handles, by the entry that names them: the object writes of WB-11a, WB-14a and WB-31, the
// removals of WB-12b, and WB-30's step and commits writes.
var (
	identifierWB11aRoutes = []identifierWToBRouteKey{
		{http.MethodPatch, "/api/v1/artifacts/{id}"}, {http.MethodPatch, "/api/v2/artifacts/{id}"},
		{http.MethodPost, "/api/v1/comments/{id}/accept"}, {http.MethodPost, "/api/v1/comments/{id}/reject"},
		{http.MethodPost, "/api/v1/comments/{id}/reopen"}, {http.MethodPut, "/api/v2/comments/{id}/state"},
	}
	identifierWB14aRoutes = []identifierWToBRouteKey{
		{http.MethodPost, "/api/v1/artifacts/{id}/restores"}, {http.MethodPost, "/api/v2/artifacts/{id}/restores"},
	}
	identifierWB12bRoutes = []identifierWToBRouteKey{
		{http.MethodDelete, "/api/v1/artifacts/{id}/subscribers/{session_id}"}, {http.MethodDelete, "/api/v2/artifacts/{id}/subscribers/{session_id}"},
		{http.MethodDelete, "/api/v1/issues/{key}/subscribers/{session_id}"}, {http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}"},
	}
	identifierWB30Routes = []identifierWToBRouteKey{
		{http.MethodPut, "/api/v1/issues/{key}/steps/{id}"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}"},
		{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/commit-set"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set"},
	}
	identifierWB31Routes = []identifierWToBRouteKey{
		{http.MethodPut, "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"},
		{http.MethodPut, "/api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"},
	}
)

// identifierWToBClassify sets c's coordinates in the keyed-answer table: Origin from the request's
// key, Preference from its Prefer, and Shape from both answers. A recovered, lost-answer or resumed
// repeat takes its row from the request. The table's first three rows take precedence, in the
// caller states of WB-11a, WB-12b, WB-14a, WB-30 and WB-31, where W refuses a write B handles: W's
// scope gate refusing a credential without the person scope on the routes of WB-11a, or an agent's
// removal of its own subscription on WB-12b's; on WB-14a's restores, which W has no route for, a
// session actor without the person scope (a credential without it, the body's actor of kind
// session) or a person token that holds it; on WB-31's attestations, which W has no route for
// either, any caller; and on WB-30's step and commits writes, a credential that holds the person
// scope, which W refuses as it refuses every writer but the issue's daemon. A case whose request
// records no credential cannot be placed on the routes of WB-12b and WB-14a, so it answers an error
// naming the case. Row 3, a gap, comes first: a keyed 400 ACTOR_KIND in the states of WB-11a and
// WB-31; WB-14a's keyed only form, which B stores under its key, is row 1's refusal. Row 1 is the
// route entry's (wtobShapeRefusedWrite), with no key or a fresh
// one: every refusal B gives in those states and an object write of WB-11a, WB-14a, WB-30 or
// WB-31, under either preference, because a refusal returns before the preference is read and the
// preference does not change an object answer (api/write_recipients.go:159-161,194-196 at B); and
// a 204 write of WB-12b without the preference. The repeat of a key B created for that 204 write,
// without the preference, is the one repeat W refused before its keyed layer that an entry names
// (wtobShapeRefusedWriteRepeat); every other such repeat is a gap. A refusal B gives in WB-30's
// state is a refusal, since W refused it too. Row 2, a gap, is that 204 write with the preference,
// which B answers with an envelope. W's gate or router refusal outside these states is in none of
// the three rows: with a B refusal the case is a refusal, as a refusal both builds give is, and
// otherwise, an earlier key included, a gap. Below the first three rows both answers must come from
// one handler outcome: both 2xx take W's body's shape, and a B refusal is a refusal. It answers an
// error where the request's replay state contradicts itself.
func identifierWToBClassify(c *identifierWToBCase) error {
	c.Preference = c.Request.Prefer
	c.Shape = wtobShapeNone
	origin, err := identifierWToBKeyOrigin(c.Request)
	c.Origin = origin
	switch c.Request.Replay {
	case wtobReplayRecovered:
		c.Shape = wtobShapeRecovered
		return err
	case wtobReplayLostAnswer, wtobReplayResumed:
		c.Shape = wtobShapeLostOrResumed
		return err
	}
	method := strings.ToUpper(c.Request.Method)
	if method == "" || method == http.MethodGet || method == http.MethodHead {
		return err
	}
	success := func(a identifierObservedAnswer) bool { return a.Status >= 200 && a.Status < 300 }
	refusal := func(a identifierObservedAnswer) bool { return a.Status >= 400 }
	switch {
	case (identifierWToBScopeRefusal(c.W) || identifierWToBRouterNotFound(c.W)) && !identifierWToBSameRefusal(c.W, c.B):
		route := identifierWToBRouteKey{method, c.Request.Pattern}
		on := func(routes []identifierWToBRouteKey) bool { return slices.Contains(routes, route) }
		if (on(identifierWB12bRoutes) || on(identifierWB14aRoutes)) && c.Request.Credential == "" {
			c.Shape = wtobShapeGap
			return errors.Join(err, fmt.Errorf("case %s: the request records no credential, so its caller state in the keyed-answer table is unknown", identifierWToBCaseName(c)))
		}
		// An agent's own removal names, as the path's session, the session B acts as
		// (identifierWToBActingSession). The path's CR, LF and space forms of that session are in the
		// same state, which B answers 404 SUBSCRIBER_NOT_FOUND. Another session's removal is in no
		// such state.
		ownRemoval := false
		if on(identifierWB12bRoutes) && (c.Request.Credential == credSharedAgent || c.Request.Credential == credBrokerPerson) {
			acting := identifierWToBActingSession(c.Request)
			values, pathErr := identifierPathValues(c.Request.Pattern, c.Request.Path)
			// The only form, a session actor whose id is empty once trimmed, is the same caller with
			// no session B can act as, which B answers 400 ACTOR_KIND.
			onlyForm := c.Request.Credential == credSharedAgent && acting == "" && identifierWToBBodyActorKind(c.Request.Body) == "session"
			ownRemoval = pathErr == nil && len(values) > 0 && (onlyForm || acting != "" && strings.TrimSpace(values[len(values)-1]) == acting)
		}
		gated := identifierWToBScopeRefusal(c.W) && (on(identifierWB11aRoutes) || ownRemoval)
		sessionActor := (c.Request.Credential == credSharedAgent || c.Request.Credential == credPersonalRead) && identifierWToBBodyActorKind(c.Request.Body) == "session"
		restore := identifierWToBRouterNotFound(c.W) && (on(identifierWB14aRoutes) && (sessionActor || c.Request.Credential == credPersonalPerson) || on(identifierWB31Routes))
		objectWrite := on(identifierWB11aRoutes) || on(identifierWB14aRoutes) || on(identifierWB31Routes)
		removal := on(identifierWB12bRoutes)
		_, isObject := identifierDecodedBody(c.B).(map[string]any)
		c.Shape = wtobShapeGap
		switch {
		case !gated && !restore && refusal(c.B):
			c.Shape = wtobShapeRefusal
		case gated && removal && origin == wtobReplayBCreated && c.B.Status == http.StatusNoContent && !c.Preference:
			c.Shape = wtobShapeRefusedWriteRepeat
		case !gated && !restore || origin != wtobReplayNone && origin != wtobReplayFresh:
		case origin == wtobReplayFresh && c.B.Status == http.StatusBadRequest && identifierWToBAnswerCode(c.B) == "ACTOR_KIND" && objectWrite && !on(identifierWB14aRoutes):
		case refusal(c.B),
			objectWrite && success(c.B) && isObject,
			removal && c.B.Status == http.StatusNoContent && !c.Preference:
			c.Shape = wtobShapeRefusedWrite
		}
	case wtobWB30Refuses(c) && success(c.B):
		c.Shape = wtobShapeGap
		if _, isObject := identifierDecodedBody(c.B).(map[string]any); isObject && (origin == wtobReplayNone || origin == wtobReplayFresh) {
			c.Shape = wtobShapeRefusedWrite
		}
	case origin == wtobReplayFresh && len(c.B.Body) > identifierKeyedAnswerKept:
		c.Shape = wtobShapeGap
	case success(c.W) && success(c.B):
		switch body := bytes.TrimSpace(c.W.Body); {
		case c.W.Status == http.StatusNoContent && len(body) == 0, bytes.HasPrefix(body, []byte("[")):
			c.Shape = wtobShapeEmptyOrArray
		case bytes.HasPrefix(body, []byte("{")):
			if _, isObject := identifierDecodedBody(c.W).(map[string]any); isObject {
				c.Shape = wtobShapeObject
			}
		}
	case refusal(c.B) && (refusal(c.W) || success(c.W)):
		c.Shape = wtobShapeRefusal
	}
	return err
}

// identifierWToBCaseName names c in an error: its case and answer.
func identifierWToBCaseName(c *identifierWToBCase) string {
	if c.Answer == "" {
		return strconv.Quote(c.CaseID)
	}
	return strconv.Quote(c.CaseID + " answer " + c.Answer)
}

// identifierWToBBodyActorKind is the kind of the actor a request's JSON body names, "" where it
// names none.
func identifierWToBBodyActorKind(body []byte) string {
	var request struct {
		Actor struct {
			Kind string `json:"kind"`
		} `json:"actor"`
	}
	if json.Unmarshal(body, &request) != nil {
		return ""
	}
	return request.Actor.Kind
}

// identifierWToBBodyActorID is the id of the actor a request's JSON body names, "" where it names
// none.
func identifierWToBBodyActorID(body []byte) string {
	var request struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
	}
	if json.Unmarshal(body, &request) != nil {
		return ""
	}
	return request.Actor.ID
}

// identifierWToBActingSession is the session B acts as for request (bearerSessionActor,
// api/subscribers.go:412-416 at B): the session a broker-issued token proved, else the session the
// body's actor names, trimmed; "" where neither names one. An agent token proves no session of
// its own to B, whatever session the harness minted it for.
func identifierWToBActingSession(request identifierWToBRequest) string {
	if request.Credential == credBrokerPerson {
		return request.ProvedSession
	}
	if identifierWToBBodyActorKind(request.Body) != "session" {
		return ""
	}
	return strings.TrimSpace(identifierWToBBodyActorID(request.Body))
}

// identifierWToBKeyOrigin is the key origin of request: KeyOrigin where it names one, else Replay
// where it is a key origin, else fresh for a keyed request.
func identifierWToBKeyOrigin(request identifierWToBRequest) (identifierWToBReplay, error) {
	if request.KeyOrigin > wtobReplayWCreated || request.KeyOrigin < wtobReplayNone {
		return wtobReplayNone, fmt.Errorf("key origin %v is not none, fresh, B-created or W-created", request.KeyOrigin)
	}
	origin := request.KeyOrigin
	direct := request.Replay >= wtobReplayNone && request.Replay <= wtobReplayWCreated
	if direct && request.Replay != wtobReplayNone && origin != wtobReplayNone && origin != request.Replay {
		return origin, fmt.Errorf("replay %v contradicts key origin %v", request.Replay, origin)
	}
	if origin == wtobReplayNone && direct {
		origin = request.Replay
	}
	if origin == wtobReplayNone && request.IdempotencyKey != "" {
		origin = wtobReplayFresh
	}
	if !direct && origin != wtobReplayBCreated && origin != wtobReplayWCreated {
		return origin, fmt.Errorf("a %v repeat names key origin %v, not B-created or W-created", request.Replay, origin)
	}
	return origin, nil
}

// identifierWToBAnswerCode is the code member of a's JSON object body, "" where it has none.
func identifierWToBAnswerCode(a identifierObservedAnswer) string {
	obj, _ := identifierDecodedBody(a).(map[string]any)
	code, _ := obj["code"].(string)
	return code
}

// identifierWToBSameRefusal reports whether b refused as w did: the same status and code.
func identifierWToBSameRefusal(w, b identifierObservedAnswer) bool {
	return w.Status == b.Status && identifierWToBAnswerCode(w) == identifierWToBAnswerCode(b)
}

// identifierWToBRoute reports whether c's request is of one of patterns, with method where method
// is not "".
func identifierWToBRoute(c *identifierWToBCase, method string, patterns ...string) bool {
	return (method == "" || strings.EqualFold(c.Request.Method, method)) && slices.Contains(patterns, c.Request.Pattern)
}

// identifierWToBScopeRefusalText is the error of the route-wide scope gate's refusal
// (api/server.go:1960-1962,1981-1998 at W).
const identifierWToBScopeRefusalText = "this request's credential does not hold the person scope, which this route requires"

// identifierWToBScopeRefusalError is the error W's scope gate gives a's request. On PUT
// /api/v2/comments/{id}/state W's authority gate names the rule the body's state holds for
// (api/authorities_v2.go:126-131 at W), "state <state>"; every other route takes the route-wide
// gate's text.
func identifierWToBScopeRefusalError(a identifierObservedAnswer) string {
	if a.Sent == nil || !strings.EqualFold(a.Sent.Method, http.MethodPut) || a.Sent.Pattern != "/api/v2/comments/{id}/state" {
		return identifierWToBScopeRefusalText
	}
	var body struct {
		State string `json:"state"`
	}
	if json.Unmarshal(a.Sent.Body, &body) != nil || body.State == "" {
		return identifierWToBScopeRefusalText
	}
	return identifierWToBStateScopeText(body.State)
}

// identifierWToBStateScopeText is the error W's v2 authorities gate gives a request to PUT
// /api/v2/comments/{id}/state whose state is state (refuseMissingScope with the rule's text,
// api/authorities_v2.go:129-130,192-193 at W).
func identifierWToBStateScopeText(state string) string {
	return "this request's credential does not hold the person scope, which state " + state + " requires"
}

// identifierWToBScopeRefusal reports whether a is the scope gate's refusal: 403
// OAUTH_SCOPE_REQUIRED with the error the gate gives a's request and its person-scope challenge.
func identifierWToBScopeRefusal(a identifierObservedAnswer) bool {
	if a.Status != http.StatusForbidden {
		return false
	}
	obj, _ := identifierDecodedBody(a).(map[string]any)
	challenge, _ := headerValuesCanonical(a.Header, "Www-Authenticate")
	return obj["code"] == "OAUTH_SCOPE_REQUIRED" && obj["error"] == identifierWToBScopeRefusalError(a) &&
		slices.Equal(challenge, []string{`Bearer error="insufficient_scope", scope="person"`})
}

// identifierWToBRouterNotFound reports whether a is the router's 404 for its own request
// (writeNoRoute, routes/router.go:1321-1329 at W): exactly code, error and hint, the error naming
// the method and the decoded path, code and hint by the path's API version. An answer with no sent
// request is no witness.
func identifierWToBRouterNotFound(a identifierObservedAnswer) bool {
	if a.Status != http.StatusNotFound || a.Sent == nil {
		return false
	}
	path, err := url.PathUnescape(a.Sent.Path)
	if err != nil {
		path = a.Sent.Path
	}
	method := a.Method
	if method == "" {
		method = a.Sent.Method
	}
	var code, hint string
	switch {
	case path == "/api/v1" || strings.HasPrefix(path, "/api/v1/"):
		code, hint = "NOT_FOUND", "GET /api/v1 lists every route"
	case path == "/api/v2" || strings.HasPrefix(path, "/api/v2/"):
		code, hint = "NO_ROUTE", "GET /api/v2 lists every route"
	default:
		return false
	}
	obj, _ := identifierDecodedBody(a).(map[string]any)
	return len(obj) == 3 && obj["code"] == code && obj["error"] == "no route for "+strings.ToUpper(method)+" "+path && obj["hint"] == hint
}

// identifierPathMatches reports whether path is a location pattern names: equal byte for byte,
// where each "[*]" matches one bracket of any content, brackets inside it balanced, so it spans a
// row key but never two array indexes. Nothing else is a wildcard.
func identifierPathMatches(pattern, path string) bool {
	at := strings.Index(pattern, "[*]")
	if at < 0 {
		return pattern == path
	}
	if len(path) <= at || path[:at+1] != pattern[:at+1] {
		return false
	}
	rest, tail := pattern[at+3:], path[at+1:]
	depth := 0
	for i := range len(tail) {
		switch tail[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
				continue
			}
			return identifierPathMatches(rest, tail[i+1:])
		}
	}
	return false
}

// identifierCutMember is raw, a JSON text, without the member at path, a comparator path
// ("$.write_recipients", "$.issue.needs", "$.items[2].needs"), and the member's value: the member
// goes with the comma that separates it from its neighbour, and every other byte stays as it is.
func identifierCutMember(raw []byte, path string) ([]byte, json.RawMessage, error) {
	rest, ok := strings.CutPrefix(path, "$")
	if !ok || rest == "" {
		return nil, nil, fmt.Errorf("path %q names no member", path)
	}
	start := identifierJSONSkipSpace(raw, 0)
	for {
		if start >= len(raw) {
			return nil, nil, fmt.Errorf("no value at %q", path)
		}
		switch rest[0] {
		case '.':
			end := strings.IndexAny(rest[1:], ".[")
			if end < 0 {
				end = len(rest) - 1
			}
			name, next := rest[1:end+1], rest[end+1:]
			member, err := identifierJSONFindMember(raw, start, name)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			if next == "" {
				value := json.RawMessage(slices.Clone(raw[member.valueStart:member.valueEnd]))
				return append(slices.Clone(raw[:member.cutStart]), raw[member.cutEnd:]...), value, nil
			}
			start, rest = member.valueStart, next
		case '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, nil, fmt.Errorf("path %q has an open bracket", path)
			}
			index, err := strconv.Atoi(rest[1:end])
			if err != nil {
				return nil, nil, fmt.Errorf("path %q has a bracket of no index", path)
			}
			element, err := identifierJSONFindElement(raw, start, index)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			if rest[end+1:] == "" {
				return nil, nil, fmt.Errorf("path %q ends at an array element, not a member", path)
			}
			start, rest = element, rest[end+1:]
		default:
			return nil, nil, fmt.Errorf("path %q is no comparator path", path)
		}
	}
}

// identifierJSONMemberSpan is where a member of a JSON object lies: its value, and the bytes that
// cutting it removes, which hold its separating comma.
type identifierJSONMemberSpan struct {
	valueStart, valueEnd int
	cutStart, cutEnd     int
}

// identifierJSONFindMember is the span of member name of the object at raw[start:].
func identifierJSONFindMember(raw []byte, start int, name string) (identifierJSONMemberSpan, error) {
	if raw[start] != '{' {
		return identifierJSONMemberSpan{}, fmt.Errorf("member %q of a value that is no object", name)
	}
	var found *identifierJSONMemberSpan
	prevEnd := -1
	i := identifierJSONSkipSpace(raw, start+1)
	for i < len(raw) && raw[i] != '}' {
		keyStart := i
		keyEnd, err := identifierJSONValueEnd(raw, i)
		if err != nil {
			return identifierJSONMemberSpan{}, err
		}
		var key string
		if err := json.Unmarshal(raw[keyStart:keyEnd], &key); err != nil {
			return identifierJSONMemberSpan{}, fmt.Errorf("object key: %w", err)
		}
		i = identifierJSONSkipSpace(raw, keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return identifierJSONMemberSpan{}, fmt.Errorf("object member %q has no colon", key)
		}
		valueStart := identifierJSONSkipSpace(raw, i+1)
		valueEnd, err := identifierJSONValueEnd(raw, valueStart)
		if err != nil {
			return identifierJSONMemberSpan{}, err
		}
		i = identifierJSONSkipSpace(raw, valueEnd)
		if key == name {
			if found != nil {
				return identifierJSONMemberSpan{}, fmt.Errorf("member %q appears twice", name)
			}
			span := identifierJSONMemberSpan{valueStart: valueStart, valueEnd: valueEnd}
			switch {
			case prevEnd >= 0:
				comma := bytes.LastIndexByte(raw[prevEnd:keyStart], ',')
				span.cutStart, span.cutEnd = prevEnd+comma, valueEnd
			case i < len(raw) && raw[i] == ',':
				span.cutStart, span.cutEnd = keyStart, i+1
			default:
				span.cutStart, span.cutEnd = keyStart, valueEnd
			}
			found = &span
		}
		prevEnd = valueEnd
		if i < len(raw) && raw[i] == ',' {
			i = identifierJSONSkipSpace(raw, i+1)
		}
	}
	if i >= len(raw) {
		return identifierJSONMemberSpan{}, fmt.Errorf("object not closed")
	}
	if found == nil {
		return identifierJSONMemberSpan{}, fmt.Errorf("no member %q", name)
	}
	return *found, nil
}

// identifierJSONFindElement is where element index of the array at raw[start:] starts.
func identifierJSONFindElement(raw []byte, start, index int) (int, error) {
	if raw[start] != '[' {
		return 0, fmt.Errorf("element %d of a value that is no array", index)
	}
	i := identifierJSONSkipSpace(raw, start+1)
	for n := 0; i < len(raw) && raw[i] != ']'; n++ {
		if n == index {
			return i, nil
		}
		end, err := identifierJSONValueEnd(raw, i)
		if err != nil {
			return 0, err
		}
		i = identifierJSONSkipSpace(raw, end)
		if i < len(raw) && raw[i] == ',' {
			i = identifierJSONSkipSpace(raw, i+1)
		}
	}
	return 0, fmt.Errorf("no element %d", index)
}

func identifierJSONSkipSpace(raw []byte, i int) int {
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	return i
}

// identifierJSONValueEnd is where the JSON value starting at raw[i] ends.
func identifierJSONValueEnd(raw []byte, i int) (int, error) {
	if i >= len(raw) {
		return 0, fmt.Errorf("value missing at byte %d", i)
	}
	dec := json.NewDecoder(bytes.NewReader(raw[i:]))
	var skip json.RawMessage
	if err := dec.Decode(&skip); err != nil {
		return 0, fmt.Errorf("value at byte %d: %w", i, err)
	}
	return i + int(dec.InputOffset()), nil
}

// wtobWB23Answer has no rule to give: WB-23's framing rule holds for every HEAD of every
// comparison, so the comparator applies it itself. verifyPairedGETs holds each build's HEAD to the
// framing its own paired GET gives (the router 404's one more byte and the chunked GET's missing
// length included), and compareHeaders permits a W/B HEAD length difference only where the paired
// GETs compared equal under the case's rules, recording WB-23 (identifierHeadLengthSource).
func wtobWB23Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB23Observation has nothing to give either: an R4 observation's HEADs are answers, which
// wtobWB23Answer covers.
func wtobWB23Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
