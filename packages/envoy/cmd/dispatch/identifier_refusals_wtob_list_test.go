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

const wToBCompatibilityListVersion = "w-to-b-compatibility-list-md@v2"

type identifierCredentialKind string

const (
	credPersonCookie     identifierCredentialKind = "person-cookie"
	credPersonalPerson   identifierCredentialKind = "personal-person"
	credPersonalRead     identifierCredentialKind = "personal-read"
	credPersonalSettings identifierCredentialKind = "personal-settings"
	credBrokerPerson     identifierCredentialKind = "broker-person"
	credSharedAgent      identifierCredentialKind = "shared-agent"
	credUnauthenticated  identifierCredentialKind = "unauthenticated"
)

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

type identifierWToBEntry struct {
	ID          string
	Answer      func(c *identifierWToBCase, out *identifierWToBRules) error
	Observation func(c *identifierWToBObservationCase, out *identifierWToBRules) error
}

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

type identifierWToBFixture struct {
	Recipients          *expectedWriteRecipients
	AnswerRecipients    map[string]expectedWriteRecipients
	InboxPerson         map[int64][]string
	EventSubjects       map[int64][]string
	Roster              []map[string]any
	RetryAfter          string
	SessionListStatus   int
	AsksBySession       []map[string]any
	WaitingCount        *int64
	Project             string
	RoleRoutes          map[string]identifierWToBRoleRoute
	RoleClaims          map[string]identifierWToBRoleClaim
	ModelTexts          *[2][]string
	InterestReadsFailed map[string]bool
	AttemptPlans        map[string][]identifierWToBPlannedAttempt
	Predicted           map[string]identifierWToBPrediction
	Nested              map[string][]string
	DirectRoot          *identifierWToBDirectRoot
	RereadRoutes        map[identifierWToBRouteKey]bool
	StoredHeaders       http.Header
	IssueRoot           *identifierWToBIssueRoot
	KeptReply           *identifierWToBKeptReply
	DefinitionSeed      *identifierWToBDefinitionSeed
	RewriteRun          *identifierWToBRewriteRun
}

type identifierWToBIssueRoot struct {
	Author, Issue, Project, Event string
}

type identifierWToBKeptReply struct {
	Role, Replier, Step string
	Comment             bool
	Items               [2]string
}

type identifierWToBDefinitionSeed struct {
	Span          identifierTimeWindow
	ModelEndpoint string
}

type identifierWToBRewriteRun struct {
	Outcome string
}

type identifierWToBPlannedAttempt struct {
	Attempt         int64
	Delivery, State string
	Kept            bool
	Role, Holder    string
}

type identifierWToBRoleRoute struct {
	Issue, Role, Claim, Holder string
}

type identifierWToBDirectRoot struct {
	Author, Target, Body string
	TakenAsTurn          bool
}

type identifierWToBObservationCase struct {
	Mode                  identifierComparisonMode
	CaseID                string
	W, B                  r4Observation
	Fixture               identifierWToBFixture
	LoneCRValues          []string
	Requests              map[string]identifierWToBRequest
	LeftAfter, RightAfter map[string]identifierSnapshotTable
}

type identifierWToBRules struct {
	Answer   []identifierCompatibilityRule
	Paths    []identifierWToBPathRule
	TakeOuts []identifierWToBTakeOut
}

type identifierWToBObservationRules struct {
	Observation identifierWToBRules
	Answers     map[string]identifierWToBRules
}

type identifierWToBPathRule struct {
	At   string
	Rule identifierCompatibilityRule
}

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

func identifierWToBAnswerCaseOf(cfg identifierComparisonConfig, left, right identifierObservedAnswer) identifierWToBCase {
	c := *cfg.WToB
	c.Mode, c.W, c.B = cfg.Mode, left, right
	c.LeftAfter, c.RightAfter = identifierWToBAfterRows(left), identifierWToBAfterRows(right)
	c.Request = identifierWToBFillRequest(c.Request, right.Sent, left.Sent)
	return c
}

func identifierWToBObservationCaseOf(cfg r4ComparisonConfig, left, right r4Observation) identifierWToBObservationCase {
	c := *cfg.WToB
	c.Mode, c.W, c.B = cfg.Mode, left, right
	c.LeftAfter, c.RightAfter = identifierWToBObservationAfter(left), identifierWToBObservationAfter(right)
	return c
}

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

func identifierWToBAfterRows(a identifierObservedAnswer) map[string]identifierSnapshotTable {
	if a.RequestEffects == nil {
		return nil
	}
	return a.RequestEffects.AfterRows
}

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

func identifierWToBRequestOf(sent *identifierSentRequest) identifierWToBRequest {
	return identifierWToBFillRequest(identifierWToBRequest{}, sent)
}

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

func identifierWToBCloneRules(rules identifierWToBRules) identifierWToBRules {
	return identifierWToBRules{Answer: slices.Clone(rules.Answer), Paths: slices.Clone(rules.Paths), TakeOuts: slices.Clone(rules.TakeOuts)}
}

func identifierWToBApply(cfg *identifierComparisonConfig, rules identifierWToBRules, errs []string) {
	rules = identifierWToBCloneRules(rules)
	identifierWToBStamp("", &rules)
	cfg.CompatRules = slices.Concat(cfg.CompatRules, rules.Answer)
	cfg.CompatPaths = slices.Concat(cfg.CompatPaths, rules.Paths)
	cfg.CompatTakeOuts = slices.Concat(cfg.CompatTakeOuts, rules.TakeOuts)
	cfg.CompatErrors = slices.Concat(cfg.CompatErrors, errs)
	cfg.WToB = nil
}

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

const identifierKeyedAnswerKept = 1 << 20

type identifierWToBRouteKey struct{ Method, Pattern string }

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
		ownRemoval := false
		if on(identifierWB12bRoutes) && (c.Request.Credential == credSharedAgent || c.Request.Credential == credBrokerPerson) {
			acting := identifierWToBActingSession(c.Request)
			values, pathErr := identifierPathValues(c.Request.Pattern, c.Request.Path)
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

func identifierWToBCaseName(c *identifierWToBCase) string {
	if c.Answer == "" {
		return strconv.Quote(c.CaseID)
	}
	return strconv.Quote(c.CaseID + " answer " + c.Answer)
}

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

func identifierWToBActingSession(request identifierWToBRequest) string {
	if request.Credential == credBrokerPerson {
		return request.ProvedSession
	}
	if identifierWToBBodyActorKind(request.Body) != "session" {
		return ""
	}
	return strings.TrimSpace(identifierWToBBodyActorID(request.Body))
}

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

func identifierWToBAnswerCode(a identifierObservedAnswer) string {
	obj, _ := identifierDecodedBody(a).(map[string]any)
	code, _ := obj["code"].(string)
	return code
}

func identifierWToBSameRefusal(w, b identifierObservedAnswer) bool {
	return w.Status == b.Status && identifierWToBAnswerCode(w) == identifierWToBAnswerCode(b)
}

func identifierWToBRoute(c *identifierWToBCase, method string, patterns ...string) bool {
	return (method == "" || strings.EqualFold(c.Request.Method, method)) && slices.Contains(patterns, c.Request.Pattern)
}

const identifierWToBScopeRefusalText = "this request's credential does not hold the person scope, which this route requires"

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

func identifierWToBStateScopeText(state string) string {
	return "this request's credential does not hold the person scope, which state " + state + " requires"
}

func identifierWToBScopeRefusal(a identifierObservedAnswer) bool {
	if a.Status != http.StatusForbidden {
		return false
	}
	obj, _ := identifierDecodedBody(a).(map[string]any)
	challenge, _ := headerValuesCanonical(a.Header, "Www-Authenticate")
	return obj["code"] == "OAUTH_SCOPE_REQUIRED" && obj["error"] == identifierWToBScopeRefusalError(a) &&
		slices.Equal(challenge, []string{`Bearer error="insufficient_scope", scope="person"`})
}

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

type identifierJSONMemberSpan struct {
	valueStart, valueEnd int
	cutStart, cutEnd     int
}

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

func wtobWB23Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB23Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
