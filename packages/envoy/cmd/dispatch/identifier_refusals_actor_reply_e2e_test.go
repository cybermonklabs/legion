//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The qualified reply controls cover each admission branch of the four
// unbound-body actor.id reply routes separately: owner, live role holder, successor, W
// failed/unpinned against B kept-pin, and, on the v1 message reply, the definition writer. Each
// branch is seeded through real API and listener admission, never SQL owners. The guard-removal
// mutant this family kills is H without the actor.id lone-CR refusal in bearerSessionActor's
// unbound branch (where main only warns, server.go:2423 at B and H): every branch's fresh H case
// on the same reply path then answers 403 REPLY_FORBIDDEN and stores a key instead of 400 ACTOR_KIND.

const (
	actorReplyRoleW         = "W-reply"
	actorReplyRoleB         = "B-reply"
	actorReplyRoleH         = "H-reply"
	actorReplyLegionProject = "ar1rpkeep"
	actorReplyKeptRoleBase  = "legion-ar1rpkeep-ar1rpk-"
	// actorReplyDefineEndpoint is the endpoint the reply stacks run Define's model group at: port 1
	// of the loopback, where no listener runs, so every try of a define call is refused.
	actorReplyDefineEndpoint = "http://127.0.0.1:1"
)

func init() {
	registerIdentifierStackEnv(func(t *testing.T, role string, env map[string]string) {
		if role != actorReplyRoleW && role != actorReplyRoleB && role != actorReplyRoleH {
			return
		}
		// The valid-definition-writer branch requires Define's model group to be configured so
		// POST /api/v2/definitions records its definition, writer and side question; a dead
		// loopback endpoint fails only the provider call, matching the reply-path capture driver.
		// The act family's contributor, registered before this one by file order, points every
		// role at its stand-in model, beside which every build refuses a group's endpoint and key
		// at boot, so these stacks drop the stand-in rather than call a model that answers.
		delete(env, "DISPATCH_TEST_MODEL_URL")
		keyFile := filepath.Join(t.TempDir(), "reply-define-model-key")
		if err := os.WriteFile(keyFile, []byte("idref-unused-define-key\n"), 0o600); err != nil {
			t.Fatalf("write define model key file: %v", err)
		}
		env["DISPATCH_REWRITE_DEFINE_MODEL_KIND"] = "anthropic"
		env["DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT"] = actorReplyDefineEndpoint
		env["DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT"] = "idref-define-model"
		env["DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE"] = keyFile
		env["DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE"] = "50000000"
	})

	registerIdentifierFamily(identifierFamilyHook{
		Name:        "reply-controls",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierReplyControlsFamily,
	})
}

type actorReplyRoute struct {
	entryID string
	name    string
	comment bool
	v2      bool
	path    func(id string) string
}

var actorReplyRoutes = []actorReplyRoute{
	{
		entryID: "r01-post-api-v1-messages-id-reply-actor-id",
		name:    "reply-message-v1",
		path:    func(id string) string { return "/api/v1/messages/" + id + "/reply" },
	},
	{
		entryID: "r01-post-api-v2-messages-id-replies-actor-id",
		name:    "reply-message-v2",
		v2:      true,
		path:    func(id string) string { return "/api/v2/messages/" + id + "/replies" },
	},
	{
		entryID: "r01-post-api-v1-comments-id-reply-actor-id",
		name:    "reply-comment-v1",
		comment: true,
		path:    func(id string) string { return "/api/v1/comments/" + id + "/reply" },
	},
	{
		entryID: "r01-post-api-v2-comments-id-replies-actor-id",
		name:    "reply-comment-v2",
		comment: true,
		v2:      true,
		path:    func(id string) string { return "/api/v2/comments/" + id + "/replies" },
	},
}

// actorReplySeed is a branch's seeded item and the session that may reply to it; envelope is the
// envelope the item's attempt 1 went in, as that attempt's row holds it once settled, "" where it
// holds none or the item has no delivery; writerAsk is, on the definition branch, the access line
// of the ask whose writer that session is; author is the login of the person the seed sent its
// item as, "" on the definition branch, whose item is no post; direct is that item where it went
// to a session on no issue, as the seed sent it, nil otherwise; issue is that item where the seed
// posted it on an issue, nil otherwise. kept is, on the kept branch, the role the seed sent its
// item to while no session held it, the session that claimed the role once the attempt settled
// and whether the item is a comment, as WB-51 reads them; defined is, on the definition branch,
// the definition the seed created, as WB-52 and WB-53 read it.
type actorReplySeed struct {
	itemID    string
	replier   string
	envelope  string
	writerAsk identifierSeedLine
	author    string
	direct    *identifierWToBDirectRoot
	issue     *identifierWToBIssueRoot
	kept      *identifierWToBKeptReply
	defined   *identifierWToBDefinitionSeed
}

// actorReplyIssueRoot is the item a seed posts on issue of project as the cookie's person, to
// which a reply on rt appends rt's answered event.
func actorReplyIssueRoot(rt actorReplyRoute, issue, project string) *identifierWToBIssueRoot {
	event := "message.answered"
	if rt.comment {
		event = "comment.answered"
	}
	return &identifierWToBIssueRoot{Author: idRefPersonEmail, Issue: issue, Project: project, Event: event}
}

// actorReplyDirectRoot is the direct message a seed sends session with body as the cookie's
// person. The family accepts no delivery of it as the session's turn.
func actorReplyDirectRoot(session, body string) *identifierWToBDirectRoot {
	return &identifierWToBDirectRoot{Author: idRefPersonEmail, Target: "session:" + session, Body: body}
}

// actorReplyPrediction is the write_recipients B answers step of a branch with, from what the
// branch's seed sent (seed) and the route's class, never from B's answer or rows; nil for a step
// that answers no write of its own: the LF and CRLF spellings, which name no session that may
// reply (403 REPLY_FORBIDDEN), and the replay, which answers the audience the first write stored
// (actorStoredAudience). At B ccd91893:
//
//   - A first reply appends one event: comment.answered (api/comment_delivery.go:2261-2263) or
//     message.answered (insertSessionReply, api/message_delivery.go:1740). No session is routed or
//     subscribed: a session's post takes no claimant, document-credit or author route (the
//     outbox's takesClaimantRoute and takesPrimaryAuthors ask for a person's event), the seeded
//     issue has no route, and the listener holds only the case's sessions, on no issue or project
//     topic. The person inbox (api/write_recipients.go:606-689) is read (1), the author of a root
//     in an issue's thread, whose user_threads row the reply moves, and read (2), the author of a
//     direct root to a session, whichever session replies, unless the root is a '/' or '!' command
//     the session took as its turn (:665-670, myAgentRootFilter at api/replies_agent.go:118-131,
//     wtobRootAuthor); a direct thread holds no user_threads row.
//   - A definition's answer writes no message and no event (answerDefinitionFrame,
//     api/definitions.go:1142-1232).
//   - A repeat under a key of its own finds the attempt answered and posts nothing: the stored
//     reply (api/comment_delivery.go:2107-2123, api/message_delivery.go:1460-1497 and
//     :1614-1616) or the definition's kept answer (api/definitions.go:1180-1182).
func actorReplyPrediction(rt actorReplyRoute, branch, step string, seed actorReplySeed) *identifierWToBPrediction {
	var p identifierWToBPrediction
	switch {
	case step == "repeat", step == "first" && branch == "definition":
		p = wtobPredictNoEvent()
	case step == "first":
		kind := "message.answered"
		if rt.comment {
			kind = "comment.answered"
		}
		p = wtobPredictEvents(wtobPredictedEventOf(kind))
		switch {
		case seed.direct != nil:
			if person := wtobRootAuthor(seed.direct); person != "" {
				p = p.Person(person)
			}
		case seed.author != "":
			p = p.Person(seed.author)
		}
	default:
		return nil
	}
	return &p
}

// actorReplyObs is one compared step's request on one stack, what the stack answered and when, and
// the observation a comparison of two builds takes of it (actorObserve). repeats is the same
// stack's observation of the earlier step whose idempotency key the step sends again
// (actorRepeatedStep), nil where the step's key is its own: the stack answers such a step from the
// row it stored for that earlier step. predicted is the write_recipients the stack's own seeds
// predict for the step's write (actorReplyPrediction, actorAcceptPrediction), nil for a step that
// answers no write of its own. root is the direct message the step replies to, as the stack's seed
// sent it, which WB-5 reads on a replay. rereads is, on a repeat compared W-to-B, the keyed routes
// the harness pins as re-reading their post at B (actorRereadRoutes), which WB-4b's replay rule
// reads. step is the step's name and seed the seed of the item it replies to, as the stack sent
// them, from which the W-to-B list's reply entries take their inputs (actorStepFixture).
type actorReplyObs struct {
	req       identifierBuiltRequest
	ans       httpAnswer
	win       identifierTimeWindow
	observed  identifierObservedAnswer
	repeats   *actorReplyObs
	predicted *identifierWToBPrediction
	root      *identifierWToBDirectRoot
	rereads   map[identifierWToBRouteKey]bool
	step      string
	seed      actorReplySeed
}

// actorSendObserved sends req, a step whose answers two builds are compared at, on stack in a
// request capture of its own over the tables actorStepTables gives it, as refusal-build captures a
// form of a route. It answers the step's observation and the log lines the request caused.
func actorSendObserved(t *testing.T, stack *identifierRoleStack, entry identifierInventoryEntry, req identifierBuiltRequest) (actorReplyObs, []string) {
	t.Helper()
	req = actorStepTables(entry, req)
	req.inventoryEffects = &identifierRequestEffectDelta{}
	ans, te, win, logLines, clocks := stack.sendBuiltWitnessed(t, req)
	return actorObserve(req, ans, te, win, clocks, stack.Health.Commit, stack.Input.DispatchCommit, stack.sentRequest(req, entry.Pattern)), logLines
}

// actorStepTables is req with the tables a compared step's capture compares, the tables entry's
// route writes (identifierRouteWrites) beside req's own, and with those the W-to-B list's builders
// read (identifierWToBCaptureTables) in its read list.
func actorStepTables(entry identifierInventoryEntry, req identifierBuiltRequest) identifierBuiltRequest {
	req.ExtraTables = identifierWithTables(req.ExtraTables, identifierRouteWrites(entry.Method, entry.Pattern))
	req.ReadTables = identifierWithTables(req.ReadTables, identifierWToBCaptureTables(entry))
	return req
}

// actorObserve is a step's observation: req's answer ans with its transfer encoding, window and
// clocks, the /healthz commit and built commit of the stack that answered it, the request as that
// stack sent it, and the request effects req's capture collected.
func actorObserve(req identifierBuiltRequest, ans httpAnswer, te []string, win identifierTimeWindow, clocks map[string]identifierClockValue, build, built string, sent *identifierSentRequest) actorReplyObs {
	return actorReplyObs{req: req, ans: ans, win: win, observed: identifierObservedAnswer{
		Method: req.Method, Status: ans.status, Header: ans.header, TransferEncoding: te, Body: ans.body, Window: win,
		BuildCommit: build, BuiltCommit: built, HeadVolatileTimestamps: req.HeadVolatileTimestamps, Clocks: clocks,
		Sent: sent, RequestEffects: req.inventoryEffects,
	}}
}

// actorCompareBuilds compares left's observation of a step with right's in mode, B-to-H or W-to-B
// (actorCompareStep), once both stacks have settled. The step's binder runs on both stacks, left
// first, under a soft handle for W-to-B as refusal-build runs it there (compareWarningAnswer), and
// then each side's own write_recipients rows and fixture tokens bind. A difference fails the case;
// in collect mode a W-to-B comparison is recorded alone (identifierWarningComparisonFailure).
func actorCompareBuilds(t *testing.T, h *identifierRefusalsHarness, mode identifierComparisonMode, caseID string, left, right *identifierRoleStack, lo, ro actorReplyObs) {
	t.Helper()
	roles := identifierModeRoles[mode]
	left.quiesce(t, roles[0]+" before comparison "+caseID)
	right.quiesce(t, roles[1]+" before comparison "+caseID)
	built := ro.req
	built.IDPaths, built.TimestampPaths = maps.Clone(ro.req.IDPaths), maps.Clone(ro.req.TimestampPaths)
	if built.IDPaths == nil {
		built.IDPaths = map[string]string{}
	}
	if built.TimestampPaths == nil {
		built.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	binder := newIdentifierIDBinder()
	if built.AfterComparison != nil {
		bind := func(tb testing.TB) { built.AfterComparison(tb, &built, left, right, lo.ans, ro.ans, binder) }
		if mode == compareBToH {
			bind(t)
		} else if failed := identifierRunSoftly(t, bind); failed > 0 {
			t.Logf("%s-to-%s binder of %s: %d checks failed, so the values they bind stay unbound", roles[0], roles[1], caseID, failed)
		}
	}
	bindWriteRecipientRows(&built, left, right, lo.ans, ro.ans, lo.win, ro.win, binder)
	bindFixtureTokenRows(t, left, right, binder)
	if mode == compareWToB && ro.repeats != nil {
		ro.rereads = actorRereadRoutes(t, h)
	}
	res := actorCompareStep(mode, caseID, lo, ro, built, binder, h.effectConfig(t, ro.req), h.ByID)
	if mode == compareBToH {
		if !res.Equal {
			t.Errorf("%s B-to-H comparison failed:\n  %s", caseID, strings.Join(res.Differences, "\n  "))
		}
		return
	}
	if failure := identifierWarningComparisonFailure(res, identifierInventoryEnabled()); failure != "" {
		t.Errorf("%s %s", caseID, failure)
	}
}

// actorCompareStep is the comparison actorCompareBuilds makes once the step's binder has run, built
// holding right's request with the paths the binder declared: B-to-H as refusal-build compares a
// form (identifierRefusalBuildBToH), under the request's R4 permissions and no compatibility rule,
// and W-to-B under the compatibility list's entries for caseID, each answer with the request
// effects its own request's capture collected. W-to-B compares a step under a key of its own as
// refusal-build compares a form (identifierWarningComparison), under the fixture the two sides'
// seeds give it (actorStepFixture), and a step that sends again an earlier step's key as a repeat
// of a key B created (actorCompareRepeat).
func actorCompareStep(mode identifierComparisonMode, caseID string, lo, ro actorReplyObs, built identifierBuiltRequest, binder *identifierIDBinder, effects identifierEffectConfig, entries map[string]identifierInventoryEntry) identifierComparisonResult {
	if mode == compareBToH {
		return identifierRefusalBuildBToH(lo.observed, ro.observed, lo.req, built, binder, effects)
	}
	loneCR := identifierRequestLoneCRValues(ro.req, entries)
	if ro.repeats != nil {
		return actorCompareRepeat(mode, caseID, lo, ro, built, loneCR, binder, effects)
	}
	return identifierWarningComparison(mode, caseID, lo.observed, ro.observed, ro.req, built, loneCR, actorStepFixture(lo, ro), binder, nil, effects)
}

// actorPredictedFixture is the fixture of a step whose seeds predict its write's recipients
// (actorReplyObs.predicted), under the name of a case of one answer; empty where they predict none.
func actorPredictedFixture(o actorReplyObs) identifierWToBFixture {
	if o.predicted == nil {
		return identifierWToBFixture{}
	}
	return identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"": *o.predicted}}
}

// actorStepFixture is the fixture of a step under a key of its own, from what each side's seed
// sent and never from either side's answer or rows: the recipients right's seeds predict for its
// write (actorPredictedFixture); on the kept branch, the role right's seed sent its item to, the
// session that claimed it, the step's name and the item each side's seed sent (WB-51); and on the
// definition branch, the definition right's seed created (WB-52, WB-53).
func actorStepFixture(lo, ro actorReplyObs) identifierWToBFixture {
	f := actorPredictedFixture(ro)
	f.DefinitionSeed = ro.seed.defined
	if k := ro.seed.kept; k != nil {
		kept := *k
		kept.Step, kept.Items = ro.step, [2]string{lo.seed.itemID, ro.seed.itemID}
		f.KeptReply = &kept
	}
	return f
}

// actorCompareRepeat is the W-to-B comparison of ro, a step that sends again the key of the earlier
// step ro.repeats, which each build answers from the row it stored for that step: the list reads
// it as a repeat of a key B created, whose refreshed write_recipients follows the audience B's
// write of the earlier step stored, as the case's fixture recipients, since the repeat's own window
// appends no event, beside the root the step replies to, direct or on an issue (WB-5), and whose
// Vary, on a route B's route table names as re-reading its post, is the one B's key row stored for
// that step (WB-4b).
// An audience the earlier step's prediction does not give fails the comparison, named.
func actorCompareRepeat(mode identifierComparisonMode, caseID string, lo, ro actorReplyObs, built identifierBuiltRequest, loneCR []string, binder *identifierIDBinder, effects identifierEffectConfig) identifierComparisonResult {
	request := identifierRefusalBuildWToBRequest(ro.req, ro.observed.Sent, loneCR)
	request.Replay, request.KeyOrigin = wtobReplayBCreated, wtobReplayBCreated
	c := &identifierWToBCase{CaseID: caseID, Request: request, Fixture: identifierWToBFixture{
		DirectRoot: ro.root, IssueRoot: ro.seed.issue, RereadRoutes: ro.rereads, StoredHeaders: actorStoredHeaders(*ro.repeats),
	}}
	audience, err := actorStoredAudience(*ro.repeats)
	if err == nil {
		c.Fixture.Recipients = &audience
	}
	cfg := identifierRefusalBuildWToBConfig(lo.observed, ro.observed, identifierRefusalBuildWToB{
		Mode: mode, Binder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths, DeriveETag: built.DeriveETag,
		WToB: c, Effects: effects,
	})
	if err != nil {
		cfg.CompatErrors = append(cfg.CompatErrors, "compat list fixture: the audience B's write of the step whose key this step repeats stored: "+err.Error())
	}
	return compareIdentifierAnswers(lo.observed, ro.observed, cfg)
}

// actorRereadDrift is, by B's source tree, how the keyed reread routes that tree declares differ
// from the pinned list (identifierKeyedRereadDrift), read once per tree.
var actorRereadDrift sync.Map

// actorRereadRoutes is the keyed routes whose replay re-reads its post at B, as the harness pins
// them (identifierKeyedRereadRoutesAtB). A B source tree that declares other routes fails the
// test, naming each route it adds or drops.
func actorRereadRoutes(t *testing.T, h *identifierRefusalsHarness) map[identifierWToBRouteKey]bool {
	t.Helper()
	dir := h.Inputs.Base.SourceTree.Dir
	drift, ok := actorRereadDrift.Load(dir)
	if !ok {
		drift, _ = actorRereadDrift.LoadOrStore(dir, identifierKeyedRereadDrift(identifierKeyedRereadRoutesAtB, dir))
	}
	if drift := drift.([]string); len(drift) > 0 {
		t.Fatalf("WB-4b: the keyed reread routes of B %s are not the ones the harness pins: %s", h.Inputs.Base.DispatchCommit, strings.Join(drift, "; "))
	}
	return identifierKeyedRereadRoutesAtB
}

// actorStoredHeaders is the headers B's request_keys row stored when first, the step whose key a
// repeat sends again, wrote its key: B's own row in first's capture. nil where the capture holds
// no such row.
func actorStoredHeaders(first actorReplyObs) http.Header {
	key := ""
	if first.observed.Sent != nil {
		key = first.observed.Sent.IdempotencyKey
	}
	_, row, ok := wtobKeyRow(first.observed.RequestEffects, key)
	if !ok {
		return nil
	}
	stored, _ := row["headers"].(map[string]any)
	headers := http.Header{}
	for name, values := range stored {
		lines, _ := values.([]any)
		for _, line := range lines {
			if text, isText := line.(string); isText {
				headers.Add(name, text)
			}
		}
	}
	return headers
}

// actorStoredAudience is the audience B's write of first stored: the write_recipients first's
// seeds predict (actorReplyObs.predicted), each predicted event bound to the id of the one row of
// its kind first's own window appended (wtobPredictedWant), never read from an answer or from the
// rows of kinds the prediction does not name.
func actorStoredAudience(first actorReplyObs) (expectedWriteRecipients, error) {
	c := identifierWToBCase{B: first.observed, Fixture: actorPredictedFixture(first)}
	return wtobPredictedWant(&c)
}

// actorRepeatedStep is the observation, among a stack's observations of the steps earlier, of the
// step whose Idempotency-Key obs went with too, nil where obs went with no key or a key no earlier
// step went with.
func actorRepeatedStep(observed map[string]actorReplyObs, earlier []string, obs actorReplyObs) *actorReplyObs {
	key := func(o actorReplyObs) string {
		if o.observed.Sent == nil {
			return ""
		}
		return o.observed.Sent.IdempotencyKey
	}
	if key(obs) == "" {
		return nil
	}
	for _, step := range earlier {
		if prior, ok := observed[step]; ok && key(prior) == key(obs) {
			return &prior
		}
	}
	return nil
}

// actorCompareSteps compares each of steps W-to-B and B-to-H from the observation each stack made
// of it (observed), each in a subtest of its own (compare-w-to-b/<step>, compare-b-to-h/<step>),
// under the list case <caseID>/<step>. A step that sends again the key of a step before it in steps
// is compared as a repeat of that step (actorRepeatedStep). A step a stack did not observe fails its
// subtest.
func actorCompareSteps(t *testing.T, h *identifierRefusalsHarness, caseID string, steps []string, w, b, hs *identifierRoleStack, observed map[*identifierRoleStack]map[string]actorReplyObs) {
	t.Helper()
	for i, step := range steps {
		for _, pair := range []struct {
			mode        identifierComparisonMode
			left, right *identifierRoleStack
		}{{compareWToB, w, b}, {compareBToH, b, hs}} {
			roles := identifierModeRoles[pair.mode]
			t.Run("compare-"+strings.ToLower(roles[0])+"-to-"+strings.ToLower(roles[1])+"/"+step, func(t *testing.T) {
				lo, lok := observed[pair.left][step]
				ro, rok := observed[pair.right][step]
				if !lok || !rok {
					t.Fatalf("%s: missing the %s or the %s observation", caseID+"/"+step, roles[0], roles[1])
				}
				ro.repeats = actorRepeatedStep(observed[pair.right], steps[:i], ro)
				actorCompareBuilds(t, h, pair.mode, caseID+"/"+step, pair.left, pair.right, lo, ro)
			})
		}
	}
}

func runIdentifierReplyControlsFamily(t *testing.T, h *identifierRefusalsHarness) {
	inv := actorRowLoadInventory()
	wStack := startIdentifierRoleStackWith(t, actorReplyRoleW, h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { wStack.stop(t) })
	bStack := startIdentifierRoleStackWith(t, actorReplyRoleB, h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { bStack.stop(t) })
	hStack := startIdentifierRoleStackWith(t, actorReplyRoleH, h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { hStack.stop(t) })

	for ri, rt := range actorReplyRoutes {
		entry, ok := inv[rt.entryID]
		if !ok {
			t.Fatalf("inventory missing reply route %s", rt.entryID)
		}
		for _, branch := range actorReplyBranches(rt) {
			t.Run(rt.name+"/"+branch, func(t *testing.T) {
				runActorReplyBranch(t, h, ri+1, rt, entry, branch, wStack, bStack, hStack)
			})
		}
	}
}

// actorReplyBranches is each admission branch the family seeds on rt, and on the v1 message reply
// the definition writer too.
func actorReplyBranches(rt actorReplyRoute) []string {
	branches := []string{"owner", "role", "successor", "kept"}
	if rt.name == "reply-message-v1" {
		branches = append(branches, "definition")
	}
	return branches
}

// actorReplySteps are the steps a branch compares, in the order each stack sends them.
var actorReplySteps = []string{"lf", "crlf", "first", "replay", "repeat"}

func runActorReplyBranch(
	t *testing.T,
	h *identifierRefusalsHarness,
	routeIdx int,
	rt actorReplyRoute,
	entry identifierInventoryEntry,
	branch string,
	wStack, bStack, hStack *identifierRoleStack,
) {
	baseSeq := h.caseCounter.Add(100) - 99
	sources := actorRowMessageSources
	if rt.comment {
		sources = actorRowCommentSources
	}
	if branch == "definition" {
		sources = append(append([]actorRowSource(nil), actorRowMessageSources...), actorRowID("definitions", "id"))
	}

	observed := map[*identifierRoleStack]map[string]actorReplyObs{}
	// envelopes is, by stack, the envelope of the branch's own seed, which a reply's window finds in
	// the attempt row it settles. The definition branch's items have no delivery, so it holds none.
	envelopes := map[*identifierRoleStack]string{}

	drive := func(t *testing.T, stack *identifierRoleStack, isW, isH bool) {
		t.Helper()
		baseEnv := &identifierCaseEnv{Stack: stack, Project: idRefProjectKey, Form: "ordinary", Seq: baseSeq}
		c := actorRowNewCase(t, baseEnv, entry, "ordinary")
		seeded := seedActorReplyBranch(c, routeIdx, rt, branch, 0)
		envelopes[stack] = seeded.envelope
		extraTables := actorReplyExtraTables(c, branch)
		if branch == "kept" {
			actorReplyAssertAttemptState(t, stack, rt.comment, seeded.itemID, isW, false, seeded.replier)
		}

		preKeys := actorReplyReadKeyRows(t, stack)
		stepObs := map[string]actorReplyObs{}
		observed[stack] = stepObs

		// The lone-CR probes run before the ordinary reply. Each takes an item and a replier of its
		// own, seeded as the branch seeds its own, so it meets the branch's unanswered state and no
		// accepted request names its replier. H's fresh-refusal assertions run against every build:
		// on H they must pass; on W and B, whose observed answer is the later 403 REPLY_FORBIDDEN
		// stored under its key, they must fail.
		for fi, form := range []string{"leading", "interior", "trailing"} {
			t.Run(stack.Role+"/lone-cr-"+form, func(t *testing.T) {
				ph := newIdentifierPhases()
				defer func() { t.Logf("reply-probe-phases: role=%s case=%s %s", stack.Role, t.Name(), ph) }()
				at := time.Now()
				// A project of its own, so the issue its seed may create meets no near copy.
				probeCase := *c
				probeCase.t = t
				probeCase.project = actorRowProjectKey(entry.ID+"|"+branch+"|"+form, baseSeq)
				probe := seedActorReplyBranch(&probeCase, routeIdx, rt, branch, fi+1)
				if branch == "kept" {
					actorReplyAssertAttemptState(t, stack, rt.comment, probe.itemID, isW, false, probe.replier)
				}
				at = ph.since("seed", at)
				val, tokens := actorReplyFormValue(probe.replier, form)
				key := fmt.Sprintf("ar1-rp-%s-%s-%d-%d", rt.name, branch, baseSeq, fi+1)
				req := actorReplyBuildReq(t, &probeCase, baseSeq+int64(fi+1), rt, probe.itemID, val, key, tokens, sources, extraTables)
				req.UserAgent = h.nextUserAgent(strings.ToLower(stack.Role) + "-" + rt.name + "-" + branch + "-" + form)

				stack.openWindow(t, stack.Role+" before "+rt.name+"/"+branch+"/"+form)
				at = ph.since("open-window", at)
				before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extraTables)
				eventsBefore := actorReplyEventCount(t, stack)
				at = ph.since("snapshot-before", at)
				if branch == "definition" {
					// Only its writer can write the ask a definition's writer is read from, so the
					// ask's access line names the probe's replier as its caller; the stop scan sets
					// that one line aside.
					seed := probe.writerAsk
					seed.Role, seed.Before, seed.Tokens = stack.Role, time.Now(), tokens
					h.Rig.setAsideSeedLine(seed)
				}
				ans, _, logLines := stack.sendBuilt(t, req)
				at = ph.since("send", at)
				stack.quiesce(t, stack.Role+" after "+rt.name+"/"+branch+"/"+form)
				at = ph.since("quiesce-after", at)
				after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extraTables)
				eventsAfter := actorReplyEventCount(t, stack)
				ph.since("snapshot-after", at)

				actorReplyAssertPreexistingKeysUnchanged(t, stack, preKeys)
				violations := actorReplyCheckFreshHRefusal(rt.name+"/"+branch+"/"+form, req, ans, logLines, before, after, eventsBefore, eventsAfter)
				if branch == "kept" {
					actorReplyAssertAttemptState(t, stack, rt.comment, probe.itemID, isW, false, probe.replier)
				}

				if isH {
					for _, v := range violations {
						t.Errorf("H fresh %s/%s (%s): %s", rt.name, branch, form, v)
					}
					return
				}

				if ans.status != http.StatusForbidden {
					t.Errorf("%s %s/%s (%s): status=%d, want 403", stack.Role, rt.name, branch, form, ans.status)
				}
				rb, err := parseRefusalBody(ans.body)
				if err != nil {
					t.Errorf("%s %s/%s (%s): refusal body invalid: %v", stack.Role, rt.name, branch, form, err)
				} else if rb.Code != "REPLY_FORBIDDEN" {
					t.Errorf("%s %s/%s (%s): code=%q, want REPLY_FORBIDDEN", stack.Role, rt.name, branch, form, rb.Code)
				}
				actorReplyAssertStoredKeyRow(t, stack, key, http.StatusForbidden, "REPLY_FORBIDDEN", ans.body)
				if len(violations) == 0 {
					t.Errorf("%s %s/%s (%s): H refusal/no-effect assertions unexpectedly passed against %s's observed later refusal",
						stack.Role, rt.name, branch, form, stack.Role)
				} else {
					t.Logf("observed %s %s/%s/%s: no accepted W/B form; refused 403 REPLY_FORBIDDEN with stored key row; H assertions rejected it (%d failures)",
						stack.Role, rt.name, branch, form, len(violations))
				}
			})
		}

		// A role's holder may answer for its role only while it reads live, which the probes before
		// these replies can outlast, so each ordinary reply meets its replier freshly registered, on
		// every build.
		for li, form := range []string{"lf", "crlf"} {
			stepSeq := baseSeq + 10 + int64(li)
			val, _ := actorReplyFormValue(seeded.replier, form)
			key := fmt.Sprintf("ar1-rp-%s-%s-%d-%s", rt.name, branch, baseSeq, form)
			req := actorReplyBuildReq(t, c, stepSeq, rt, seeded.itemID, val, key, nil, sources, extraTables)
			actorReplyBindEnvelope(&req, rt.comment, envelopes)
			req.UserAgent = h.nextUserAgent(strings.ToLower(stack.Role) + "-" + rt.name + "-" + branch + "-" + form)
			req.Renew = func(t *testing.T) { c.renewListenerSession(t, seeded.replier) }
			obs, logLines := actorSendObserved(t, stack, entry, req)
			actorReplyLogThreadRows(t, stack, form, obs)
			logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
			if err != nil {
				t.Errorf("%s %s/%s (%s) parse logs: %v", stack.Role, rt.name, branch, form, err)
			} else if len(logs.Warnings) != 0 {
				t.Errorf("%s %s/%s (%s) emitted %d warnings, want 0", stack.Role, rt.name, branch, form, len(logs.Warnings))
			}
			obs.step, obs.seed = form, seeded
			stepObs[form] = obs
		}

		wantFirst, wantRepeat := http.StatusCreated, http.StatusOK
		if branch == "definition" {
			wantFirst, wantRepeat = http.StatusAccepted, http.StatusAccepted
		}
		answered := seeded
		if branch == "definition" {
			// A definition takes its writer's answer only within the side question's wait of its
			// creation, which the probes and the LF and CRLF replies before this can outlast, so the
			// ordinary replies answer a definition seeded just before them, in a project of its own so
			// its issue meets no near copy.
			fresh := *c
			fresh.project = actorRowProjectKey(entry.ID+"|"+branch+"|answered", baseSeq)
			answered = seedActorReplyBranch(&fresh, routeIdx, rt, branch, 0)
			c.seeds = fresh.seeds
		}
		firstKey := fmt.Sprintf("ar1-rp-%s-%s-%d-first", rt.name, branch, baseSeq)
		repeatKey := fmt.Sprintf("ar1-rp-%s-%s-%d-repeat", rt.name, branch, baseSeq)
		steps := []struct {
			name       string
			seq        int64
			key        string
			wantStatus int
		}{
			{"first", baseSeq + 20, firstKey, wantFirst},
			{"replay", baseSeq + 21, firstKey, wantFirst},
			{"repeat", baseSeq + 22, repeatKey, wantRepeat},
		}
		for _, st := range steps {
			req := actorReplyBuildReq(t, c, st.seq, rt, answered.itemID, answered.replier, st.key, nil, sources, extraTables)
			actorReplyBindEnvelope(&req, rt.comment, envelopes)
			req.UserAgent = h.nextUserAgent(strings.ToLower(stack.Role) + "-" + rt.name + "-" + branch + "-" + st.name)
			req.Renew = func(t *testing.T) { c.renewListenerSession(t, answered.replier) }
			if branch == "definition" && st.name == "first" {
				actorReplyAssertSideQuestionOpen(t, stack, answered.itemID)
			}
			obs, logLines := actorSendObserved(t, stack, entry, req)
			actorReplyLogThreadRows(t, stack, st.name, obs)
			if obs.ans.status != st.wantStatus {
				t.Fatalf("%s %s/%s (%s): status=%d, want %d (body=%s)", stack.Role, rt.name, branch, st.name, obs.ans.status, st.wantStatus, string(obs.ans.body))
			}
			logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
			if err != nil {
				t.Errorf("%s %s/%s (%s) parse logs: %v", stack.Role, rt.name, branch, st.name, err)
			} else if len(logs.Warnings) != 0 {
				t.Errorf("%s %s/%s (%s) emitted %d warnings, want 0", stack.Role, rt.name, branch, st.name, len(logs.Warnings))
			}
			obs.predicted, obs.root = actorReplyPrediction(rt, branch, st.name, answered), answered.direct
			obs.step, obs.seed = st.name, answered
			stepObs[st.name] = obs
		}
		if branch == "kept" {
			actorReplyAssertAttemptState(t, stack, rt.comment, seeded.itemID, isW, true, seeded.replier)
		}
	}

	drive(t, wStack, true, false)
	drive(t, bStack, false, false)
	drive(t, hStack, false, true)

	actorCompareSteps(t, h, "reply-controls/"+rt.name+"/"+branch, actorReplySteps, wStack, bStack, hStack, observed)
}

// seedActorReplyBranch seeds branch's item and the session that may reply to it. probe 0 is the
// branch's own seed, which the LF, CRLF and ordinary replies take, and on the definition branch
// the ordinary replies' own seed too; probe n is the seed of the n-th lone-CR probe alone.
func seedActorReplyBranch(c *actorRowCase, routeIdx int, rt actorReplyRoute, branch string, probe int) actorReplySeed {
	c.t.Helper()
	ph := newIdentifierPhases()
	defer func() {
		c.t.Logf("reply-seed-phases: role=%s case=%s branch=%s probe=%d %s", c.stack.Role, c.t.Name(), branch, probe, ph)
	}()
	register := func(session string) {
		c.t.Helper()
		at := time.Now()
		c.registerListenerSession(session, []string{"notifications.team.ar1rp"})
		ph.since("register", at)
	}
	awaitSettled := func(itemID string) string {
		c.t.Helper()
		at := time.Now()
		envelope := actorReplyAwaitAttemptSettled(c.t, c.stack, rt.comment, itemID)
		ph.since("await-attempt", at)
		return envelope
	}
	setRole := func(session, role, previous string) {
		c.t.Helper()
		at := time.Now()
		actorReplySetRole(c.t, c.stack, session, role, previous)
		ph.since("set-role", at)
	}
	sid := func(who string) string {
		return fmt.Sprintf("ar1-rp%d-%s-%s", routeIdx, branch, who)
	}
	roleN := routeIdx
	if probe > 0 {
		// A probe's sessions share no prefix with another seed's, since the interior form's side
		// tokens are its replier's two halves.
		sid = func(who string) string {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%d|%s", routeIdx, branch, probe, who)))
			return "rq" + hex.EncodeToString(sum[:8])
		}
		roleN = 10*routeIdx + probe
	}
	sendDirect := func(session string) (string, *identifierWToBDirectRoot) {
		const body = "Reply branch direct message."
		ans := c.seedCall(http.MethodPost, "/api/v1/agents/"+url.PathEscape(session)+"/messages", map[string]any{
			"body":     body,
			"delivery": "btw",
		}, credPersonCookie, http.StatusCreated)
		id := actorRowExtractID(c.t, ans.body)
		c.recordSeed("messages.id", id)
		return id, actorReplyDirectRoot(session, body)
	}
	sendIssueTarget := func(issueKey, target string) string {
		if rt.comment {
			ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
				"body":     "Reply branch comment.",
				"mentions": []map[string]string{{"target": target}},
				"delivery": "btw",
			}, credPersonCookie, http.StatusCreated)
			id := actorRowExtractID(c.t, ans.body)
			c.recordSeed("comments.id", id)
			return id
		}
		ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
			"body":     "Reply branch issue message.",
			"target":   target,
			"delivery": "btw",
		}, credPersonCookie, http.StatusCreated)
		id := actorRowExtractID(c.t, ans.body)
		c.recordSeed("messages.id", id)
		return id
	}

	switch branch {
	case "owner":
		owner := sid("owner")
		register(owner)
		var itemID string
		var direct *identifierWToBDirectRoot
		var root *identifierWToBIssueRoot
		// A direct message's path names its session, which every build logs, so a probe's owner
		// is sent its message on an issue, where only the body names it.
		if rt.comment || probe > 0 {
			issue := c.seedIssue()
			itemID = sendIssueTarget(issue.Key, "session:"+owner)
			root = actorReplyIssueRoot(rt, issue.Key, c.project)
		} else {
			itemID, direct = sendDirect(owner)
		}
		return actorReplySeed{itemID: itemID, replier: owner, envelope: awaitSettled(itemID), author: idRefPersonEmail, direct: direct, issue: root}

	case "role":
		oldHolder, newHolder := sid("old"), sid("new")
		role := fmt.Sprintf("ar1rprole-%d", roleN)
		register(oldHolder)
		register(newHolder)
		setRole(oldHolder, role, "")
		issue := c.seedIssue()
		itemID := sendIssueTarget(issue.Key, "role:"+role)
		envelope := awaitSettled(itemID)
		setRole(newHolder, role, "")
		return actorReplySeed{itemID: itemID, replier: newHolder, envelope: envelope, author: idRefPersonEmail, issue: actorReplyIssueRoot(rt, issue.Key, c.project)}

	case "successor":
		oldSess, newSess := sid("old"), sid("new")
		role := fmt.Sprintf("ar1rpsucc-%d", roleN)
		register(oldSess)
		register(newSess)
		var itemID string
		var direct *identifierWToBDirectRoot
		var root *identifierWToBIssueRoot
		if rt.comment {
			issue := c.seedIssue()
			itemID = sendIssueTarget(issue.Key, "session:"+oldSess)
			root = actorReplyIssueRoot(rt, issue.Key, c.project)
		} else {
			itemID, direct = sendDirect(oldSess)
		}
		envelope := awaitSettled(itemID)
		setRole(newSess, role, oldSess)
		return actorReplySeed{itemID: itemID, replier: newSess, envelope: envelope, author: idRefPersonEmail, direct: direct, issue: root}

	case "kept":
		newHolder := sid("new")
		role := fmt.Sprintf("%s%d-planner", actorReplyKeptRoleBase, roleN)
		register(newHolder)
		actorReplySetLegionProjectAnswering(c.t, c.stack, actorReplyLegionProject)
		issue := c.seedIssue()
		itemID := sendIssueTarget(issue.Key, "role:"+role)
		// Wait until the unheld mention or message attempt has settled (failed on W, queued on
		// B/H) before the holder claims the role, or the claim takes the send as a live holder.
		envelope := awaitSettled(itemID)
		setRole(newHolder, role, "")
		return actorReplySeed{itemID: itemID, replier: newHolder, envelope: envelope, author: idRefPersonEmail, issue: actorReplyIssueRoot(rt, issue.Key, c.project),
			kept: &identifierWToBKeptReply{Role: role, Replier: newHolder, Comment: rt.comment}}

	case "definition":
		writer := sid("writer")
		register(writer)
		issue := c.seedIssue()
		path := "/api/v1/issues/" + issue.Key + "/asks"
		userAgent := fmt.Sprintf("ar1-seed-%d", actorRowSeedSeq.Add(1))
		askAns := actorReplySeedAsk(c, path, userAgent, map[string]any{
			"question": "Should the reply branch frobnicate the widget store today?",
			"options":  []map[string]any{{"label": "Yes"}, {"label": "No"}},
			"actor":    actorRowSession(writer),
		})
		askID := actorRowExtractID(c.t, askAns.body)
		c.recordSeed("asks.id", askID)
		sent := time.Now()
		defAns := c.seedCall(http.MethodPost, "/api/v2/definitions", map[string]any{
			"ask_id": askID,
			"words":  []string{"frobnicate"},
		}, credPersonCookie, http.StatusCreated)
		defined := &identifierWToBDefinitionSeed{Span: identifierTimeWindow{Start: sent, End: time.Now()}, ModelEndpoint: actorReplyDefineEndpoint}
		defID := actorRowExtractID(c.t, defAns.body)
		c.recordSeed("definitions.id", defID)
		var storedWriter, storedQuestion string
		if err := c.stack.Pool.QueryRow(context.Background(),
			`SELECT coalesce(writer, ''), coalesce(agent_question, '') FROM definitions WHERE id = $1::uuid`, defID).Scan(&storedWriter, &storedQuestion); err != nil {
			c.t.Fatalf("%s read seeded definition %s: %v", c.stack.Role, defID, err)
		}
		if storedWriter != writer || storedQuestion == "" {
			c.t.Fatalf("%s seeded definition %s has writer=%q question_len=%d, want writer=%q and non-empty question",
				c.stack.Role, defID, storedWriter, len(storedQuestion), writer)
		}
		return actorReplySeed{itemID: defID, replier: writer, writerAsk: identifierSeedLine{Method: http.MethodPost, Path: path, UserAgent: userAgent}, defined: defined}

	default:
		c.t.Fatalf("unknown reply branch %q", branch)
		return actorReplySeed{}
	}
}

// actorReplySeedAsk is seedCall's ask as the shared agent token under userAgent, so the stop scan
// can name its access line (identifierSeedLine).
func actorReplySeedAsk(c *actorRowCase, path, userAgent string, body any) httpAnswer {
	c.t.Helper()
	h := c.stack.credentialHeaders(c.t, credSharedAgent, http.MethodPost, path)
	h.Set("User-Agent", userAgent)
	ans := doHTTPRequest(c.t, c.stack.DirectHTTP, http.MethodPost, c.stack.Process.url(path), idRefCanonicalHost, h, actorRowMarshal(c.t, body))
	if ans.status != http.StatusCreated {
		c.t.Fatalf("seed POST %s (%s/%s on %s): status=%d want 201 body=%s", path, c.entry.ID, c.form, c.stack.Role, ans.status, string(ans.body))
	}
	return ans
}

func actorReplyBuildReq(
	t *testing.T,
	c *actorRowCase,
	seq int64,
	rt actorReplyRoute,
	itemID, actorID, idempotencyKey string,
	tokens []identifierSideTokenPair,
	sources []actorRowSource,
	extraTables []string,
) identifierBuiltRequest {
	t.Helper()
	stepCase := *c
	stepCase.t = t
	stepCase.env = &identifierCaseEnv{Stack: c.stack, Project: c.env.Project, Form: "ordinary", Seq: seq}
	stepCase.form = "ordinary"
	stepCase.actorID = actorID
	stepCase.sideTokens = tokens
	req := stepCase.built(actorRowReq{
		path: rt.path(itemID),
		body: map[string]any{
			"attempt": 1,
			"body":    "Authorized reply branch answer.",
			"actor":   actorRowSession(actorID),
		},
		sources: sources,
	})
	req.IdempotencyKey = idempotencyKey
	req.ExtraTables = extraTables
	return req
}

// actorReplyBindEnvelope binds, after req's own binder, the envelope of the replied-to item's
// attempt 1 on each stack as that stack's seed read it (envelopes): each build's listener mints it
// for the seed's send (contracts.MessageEnvelope), and a reply keeps it in the attempt row it
// settles. A stack whose attempt settled with none, as W's to an unheld role does, binds nothing,
// so its row still differs from one that holds an envelope.
func actorReplyBindEnvelope(req *identifierBuiltRequest, comment bool, envelopes map[*identifierRoleStack]string) {
	source := "message_deliveries.envelope_id"
	if comment {
		source = "comment_deliveries.envelope_id"
	}
	bind := req.AfterComparison
	req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, left, right *identifierRoleStack, lAns, rAns httpAnswer, binder *identifierIDBinder) {
		t.Helper()
		bind(t, built, left, right, lAns, rAns, binder)
		if l, r := envelopes[left], envelopes[right]; l != "" && r != "" && l != r {
			if err := binder.BindPair(l, r, source); err != nil {
				t.Fatalf("bind the envelope of the replied-to item's attempt 1 (%s): %v", source, err)
			}
		}
	}
}

func actorReplyFormValue(replier, form string) (string, []identifierSideTokenPair) {
	mid := len(replier) / 2
	switch form {
	case "leading":
		return "\r" + replier, []identifierSideTokenPair{{FieldID: "actor.id", Right: replier}}
	case "interior":
		return replier[:mid] + "\r" + replier[mid:], []identifierSideTokenPair{{FieldID: "actor.id", Left: replier[:mid], Right: replier[mid:]}}
	case "trailing":
		return replier + "\r", []identifierSideTokenPair{{FieldID: "actor.id", Left: replier}}
	case "lf":
		return replier[:mid] + "\n" + replier[mid:], nil
	case "crlf":
		return replier[:mid] + "\r\n" + replier[mid:], nil
	default:
		return replier, nil
	}
}

// actorReplyExtraTables is the tables a reply case compares beside its route's writes. They hold
// the Inbox rows of the replied-to thread: a reply in an issue's thread, as the role and kept
// branches' messages and every comment branch's are, moves the row of each person who wrote there,
// through the trigger its insert fires (user_threads_message and user_threads_comment calling
// user_threads_record, whose update is
// store/migrations/20261105093501_user_threads_record_dismissed.up.sql:66-71 at W 6cece6d2, :74-79
// at B ccd91893 and H).
func actorReplyExtraTables(c *actorRowCase, branch string) []string {
	tables := append(append([]string(nil), c.extraTables()...),
		"message_deliveries", "comment_deliveries", "delivery_intents", "request_keys", "request_key_steps", "message_send_request_keys", "user_threads")
	if branch == "definition" {
		tables = append(tables, "definitions")
	}
	return tables
}

// actorReplyLogThreadRows logs, as `reply-thread-rows:`, each user_threads row the capture of step
// on stack compared, with its version, replied_at and last_reply_id before and after the step.
func actorReplyLogThreadRows(t *testing.T, stack *identifierRoleStack, step string, obs actorReplyObs) {
	t.Helper()
	var rows []string
	if effects := obs.observed.RequestEffects; effects != nil {
		for _, row := range effects.Tables["user_threads"] {
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			rows = append(rows, fmt.Sprintf("%s %v version=%v->%v replied_at=%v->%v last_reply_id=%v->%v",
				row.Key, row.Columns["operation"], before["version"], after["version"],
				before["replied_at"], after["replied_at"], before["last_reply_id"], after["last_reply_id"]))
		}
	}
	t.Logf("reply-thread-rows: role=%s case=%s step=%s rows=%d %s", stack.Role, t.Name(), step, len(rows), strings.Join(rows, "; "))
}

func actorReplyCheckFreshHRefusal(
	caseID string,
	req identifierBuiltRequest,
	ans httpAnswer,
	logLines []string,
	before, after identifierEffectSnapshot,
	eventsBefore, eventsAfter int,
) []string {
	var out []string
	if ans.status != http.StatusBadRequest {
		out = append(out, fmt.Sprintf("status=%d, want 400", ans.status))
	}
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		out = append(out, fmt.Sprintf("response is not a valid refusal body: %v", err))
	} else {
		if rb.Code != "ACTOR_KIND" {
			out = append(out, fmt.Sprintf("code=%q, want ACTOR_KIND", rb.Code))
		}
		low := strings.ToLower(rb.Error)
		if !strings.Contains(low, "actor.id") || !strings.Contains(low, "lone carriage return") || !strings.Contains(low, "remove") {
			out = append(out, "error must name actor.id, say 'lone carriage return' and say 'remove'")
		}
	}
	if req.IdempotencyKey != "" && ans.header.Get("Idempotency-Key") != "" {
		out = append(out, "refusal echoed Idempotency-Key")
	}
	if eventsBefore != eventsAfter {
		out = append(out, fmt.Sprintf("events count changed: before=%d after=%d", eventsBefore, eventsAfter))
	}
	out = append(out, identifierSnapshotTableDiffs(before, after, nil)...)
	out = append(out, identifierSnapshotProbeDiffs(before, after, nil)...)
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
		CaseID: caseID,
		Tokens: req.SideTokens,
	}); len(findings) != 0 {
		out = append(out, "layered R4 scanner detected leak: "+formatLeakFindingsSummary(findings))
	}
	return out
}

func actorReplyAssertStoredKeyRow(t *testing.T, stack *identifierRoleStack, key string, wantStatus int, wantCode string, respBody []byte) {
	t.Helper()
	wantSum := sha256.Sum256(respBody)
	rows, err := stack.Pool.Query(context.Background(), `
		SELECT status, response, recovery IS NULL, committed_at IS NULL, leased_at IS NULL
		FROM request_keys WHERE idempotency_key = $1
	`, key)
	if err != nil {
		t.Fatalf("%s read request_keys for %s: %v", stack.Role, key, err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		var status *int
		var raw []byte
		var recoveryNil, committedNil, leasedNil bool
		if err := rows.Scan(&status, &raw, &recoveryNil, &committedNil, &leasedNil); err != nil {
			t.Fatalf("%s scan request_keys: %v", stack.Role, err)
		}
		if status == nil || *status != wantStatus {
			t.Errorf("%s stored key status=%v, want %d", stack.Role, status, wantStatus)
		}
		rb, err := parseRefusalBody(raw)
		if err != nil || rb.Code != wantCode {
			t.Errorf("%s stored key code=%q (err=%v), want %s", stack.Role, rb.Code, err, wantCode)
		}
		gotSum := sha256.Sum256(raw)
		if gotSum != wantSum {
			t.Errorf("%s stored key body sha256=%x != response sha256=%x", stack.Role, gotSum[:6], wantSum[:6])
		}
		if !recoveryNil || !committedNil || !leasedNil {
			t.Errorf("%s stored 4xx key state recoveryNil=%v committedNil=%v leasedNil=%v, want all true",
				stack.Role, recoveryNil, committedNil, leasedNil)
		}
	}
	if n != 1 {
		t.Errorf("%s stored %d request_keys rows for %s, want 1", stack.Role, n, key)
	}
}

func actorReplyReadKeyRows(t *testing.T, stack *identifierRoleStack) map[string]string {
	t.Helper()
	rows, err := stack.Pool.Query(context.Background(),
		`SELECT login || '|' || idempotency_key, row_to_json(r)::text FROM request_keys r`)
	if err != nil {
		t.Fatalf("%s snapshot request_keys: %v", stack.Role, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatalf("%s scan request_keys snapshot: %v", stack.Role, err)
		}
		sum := sha256.Sum256([]byte(v))
		out[k] = hex.EncodeToString(sum[:])
	}
	return out
}

func actorReplyAssertPreexistingKeysUnchanged(t *testing.T, stack *identifierRoleStack, before map[string]string) {
	t.Helper()
	after := actorReplyReadKeyRows(t, stack)
	for k, prev := range before {
		if cur, ok := after[k]; !ok || cur != prev {
			t.Errorf("%s pre-existing request_keys row changed or disappeared", stack.Role)
		}
	}
}

func actorReplyEventCount(t *testing.T, stack *identifierRoleStack) int {
	t.Helper()
	var n int
	if err := stack.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatalf("%s count events: %v", stack.Role, err)
	}
	return n
}

// actorReplySideQuestionWait is how long after its creation a definition takes its writer's
// answer, the same at W, B and H (sideQuestionWait).
const actorReplySideQuestionWait = time.Minute

// actorReplyAssertSideQuestionOpen fails t, naming the time since definition id was created by
// the stack's clock, once that time has reached the side question's wait: the writer's answer
// would then be refused 409 DEFINITION_ANSWER_LATE.
func actorReplyAssertSideQuestionOpen(t *testing.T, stack *identifierRoleStack, id string) {
	t.Helper()
	var created, now time.Time
	if err := stack.Pool.QueryRow(context.Background(),
		`SELECT created_at, clock_timestamp() FROM definitions WHERE id = $1::uuid`, id).Scan(&created, &now); err != nil {
		t.Fatalf("%s read the creation of definition %s: %v", stack.Role, id, err)
	}
	if elapsed := now.Sub(created); elapsed >= actorReplySideQuestionWait {
		t.Fatalf("%s definition %s was created %s before its first answer, past its side question's wait of %s",
			stack.Role, id, elapsed, actorReplySideQuestionWait)
	}
}

func actorReplyAttemptRow(t *testing.T, stack *identifierRoleStack, comment bool, itemID string) (state, session, envelope string) {
	t.Helper()
	q := `SELECT state, coalesce(session_id, ''), coalesce(envelope_id, '') FROM message_deliveries WHERE message_id = $1::uuid AND attempt = 1`
	if comment {
		q = `SELECT state, coalesce(session_id, ''), coalesce(envelope_id, '') FROM comment_deliveries WHERE comment_id = $1::uuid AND attempt = 1`
	}
	if err := stack.Pool.QueryRow(context.Background(), q, itemID).Scan(&state, &session, &envelope); err != nil {
		t.Fatalf("%s read attempt 1 of %s: %v", stack.Role, itemID, err)
	}
	return state, session, envelope
}

// actorReplyAwaitAttemptSettled waits until attempt 1 of itemID has left pending, and answers the
// envelope the settled attempt went in.
func actorReplyAwaitAttemptSettled(t *testing.T, stack *identifierRoleStack, comment bool, itemID string) (envelope string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s attempt 1 of %s to leave pending", stack.Role, itemID), func() (string, bool) {
		var state string
		state, _, envelope = actorReplyAttemptRow(t, stack, comment, itemID)
		return state, state != "pending"
	})
	return envelope
}

func actorReplyAssertAttemptState(t *testing.T, stack *identifierRoleStack, comment bool, itemID string, isW, afterReply bool, replier string) {
	t.Helper()
	state, session, _ := actorReplyAttemptRow(t, stack, comment, itemID)
	switch {
	case !afterReply && isW:
		if state != "failed" || session != "" {
			t.Errorf("W kept attempt before reply: state=%q session=%q, want failed and empty", state, session)
		}
	case !afterReply && !isW:
		if state != "queued" || session != "" {
			t.Errorf("%s kept attempt before reply: state=%q session=%q, want queued and empty", stack.Role, state, session)
		}
	case afterReply && isW:
		if state != "sent" || session != "" {
			t.Errorf("W kept attempt after reply: state=%q session=%q, want sent and empty", state, session)
		}
	case afterReply && !isW:
		if state != "sent" || session != replier {
			t.Errorf("%s kept attempt after reply: state=%q session=%q, want sent and pinned to replier", stack.Role, state, session)
		}
	}
}

func actorReplySetRole(t *testing.T, stack *identifierRoleStack, sessionID, role, previous string) {
	t.Helper()
	body := map[string]any{"session_id": sessionID, "role": role}
	if previous != "" {
		body["previous_session_id"] = previous
	}
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/roles/set"), "", h, actorRowMarshal(t, body))
	if ans.status != http.StatusOK {
		t.Fatalf("%s POST /v1/roles/set (%s): status=%d body=%s", stack.Role, role, ans.status, string(ans.body))
	}
}

func actorReplySetLegionProjectAnswering(t *testing.T, stack *identifierRoleStack, project string) {
	t.Helper()
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	body := actorRowMarshal(t, map[string]any{
		"answering":  true,
		"updated_at": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	})
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPut, stack.Listener.url("/v1/legion/projects/"+project), "", h, body)
	if ans.status != http.StatusOK && ans.status != http.StatusNoContent {
		t.Fatalf("%s PUT /v1/legion/projects/%s: status=%d body=%s", stack.Role, project, ans.status, string(ans.body))
	}
}

// TestActorReplyRenewalRepostsOnlyTheRegisteredReplier holds the renewal a reply case makes of its
// replier before each ordinary reply (actorRowRenew) to the registration its seed stored: it posts
// again exactly the body the named session was registered with, on the stack it was registered on,
// and no other session's; a session the case never registered there, though another stack holds
// it, is posted nothing. Each control renewal breaks one of those and must fail the same check.
func TestActorReplyRenewalRepostsOnlyTheRegisteredReplier(t *testing.T) {
	t.Parallel()
	type posted struct{ session, body string }
	type renewal func(registered *sync.Map, stack *identifierRoleStack, sessionID string, post func(sessionID, body string)) bool
	w, b := &identifierRoleStack{Role: actorReplyRoleW}, &identifierRoleStack{Role: actorReplyRoleB}
	const replier, oldHolder, unregistered = "ar1-rp1-role-new", "ar1-rp1-role-old", "ar1-rp1-role-none"
	topics := []string{"notifications.team.ar1rp"}
	bodies := map[string]string{}
	for _, session := range []string{replier, oldHolder, unregistered} {
		bodies[session] = actorRowListenerBody(t, session, topics)
	}
	afresh := actorRowListenerBody(t, replier, nil)
	check := func(renew renewal) []string {
		var registered sync.Map
		registered.Store(actorRowListenerKey{stack: w, session: replier}, bodies[replier])
		registered.Store(actorRowListenerKey{stack: w, session: oldHolder}, bodies[oldHolder])
		var problems []string
		for _, c := range []struct {
			name    string
			stack   *identifierRoleStack
			session string
			want    []posted
		}{
			{"the replier on the stack that registered it", w, replier, []posted{{replier, bodies[replier]}}},
			{"a session never registered", w, unregistered, nil},
			{"the replier on a stack that never registered it", b, replier, nil},
		} {
			var got []posted
			renewed := renew(&registered, c.stack, c.session, func(session, body string) { got = append(got, posted{session, body}) })
			if !slices.Equal(got, c.want) {
				problems = append(problems, fmt.Sprintf("%s: posted %q, want %q", c.name, got, c.want))
			}
			if renewed != (c.want != nil) {
				problems = append(problems, fmt.Sprintf("%s: answered renewed=%t", c.name, renewed))
			}
		}
		return problems
	}
	if problems := check(actorRowRenew); len(problems) != 0 {
		t.Fatalf("the renewal: %s", strings.Join(problems, "; "))
	}
	for _, c := range []struct {
		name  string
		renew renewal
	}{
		{"a-body-made-afresh", func(registered *sync.Map, stack *identifierRoleStack, sessionID string, post func(string, string)) bool {
			_, ok := registered.Load(actorRowListenerKey{stack: stack, session: sessionID})
			if ok {
				post(sessionID, afresh)
			}
			return ok
		}},
		{"every-session-the-stack-registered", func(registered *sync.Map, stack *identifierRoleStack, sessionID string, post func(string, string)) bool {
			_, ok := registered.Load(actorRowListenerKey{stack: stack, session: sessionID})
			if ok {
				registered.Range(func(k, v any) bool {
					if key := k.(actorRowListenerKey); key.stack == stack {
						post(key.session, v.(string))
					}
					return true
				})
			}
			return ok
		}},
		{"a-session-never-registered-registered", func(registered *sync.Map, stack *identifierRoleStack, sessionID string, post func(string, string)) bool {
			body, ok := registered.Load(actorRowListenerKey{stack: stack, session: sessionID})
			if !ok {
				body = bodies[sessionID]
			}
			post(sessionID, body.(string))
			return true
		}},
		{"another-stack's-registration", func(registered *sync.Map, _ *identifierRoleStack, sessionID string, post func(string, string)) bool {
			renewed := false
			registered.Range(func(k, v any) bool {
				if k.(actorRowListenerKey).session == sessionID {
					post(sessionID, v.(string))
					renewed = true
				}
				return !renewed
			})
			return renewed
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if problems := check(c.renew); len(problems) == 0 {
				t.Fatal("the control renewal passed the check")
			}
		})
	}
}

// TestActorFamiliesCompareEachStepsEffects holds a control family's comparison of one step on two
// builds to the request effects each side's own capture collected: W's and B's step, and B's and
// H's, with the same answers and captures that agree compare equal, W-to-B under the compatibility
// list, and a row, a probe or a call only the right side's capture holds fails each. The control is
// the observation the families compared before, which carries no capture and misses the row.
func TestActorFamiliesCompareEachStepsEffects(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	const path = "/api/v1/issues/K-1/subscribers/ar1os-1-no-person-scope-ordinary"
	// Each side answers with the Vary its build writes: W one line per value, B and H the merged
	// line with Prefer, which WB-2 permits W-to-B.
	step := func(win identifierTimeWindow, vary []string, change func(*identifierRequestEffectDelta)) actorReplyObs {
		effects := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"issues": {}}, Probes: map[string]int64{"listener_requests": 0},
			Calls: map[string][]map[string]any{"listener": {}}, Window: win,
		}
		if change != nil {
			change(effects)
		}
		req := identifierBuiltRequest{Method: http.MethodDelete, Path: path, Credential: credSharedAgent, inventoryEffects: effects}
		sent := &identifierSentRequest{Method: http.MethodDelete, Pattern: "/api/v1/issues/{key}/subscribers/{session_id}", Path: path, Credential: credSharedAgent}
		return actorObserve(req, httpAnswer{status: http.StatusNoContent, header: http.Header{"Vary": slices.Clone(vary)}}, nil, win, nil, "", "", sent)
	}
	row := func(d *identifierRequestEffectDelta) {
		d.Tables["issues"] = []r4TableRow{{Key: "key=K-1", Columns: map[string]any{"operation": "changed",
			"before": map[string]any{"key": "K-1", "title": "Before"}, "after": map[string]any{"key": "K-1", "title": "After"}}}}
	}
	compare := func(mode identifierComparisonMode, left, right actorReplyObs) identifierComparisonResult {
		return actorCompareStep(mode, "own-session-subscriber-controls/v1-issues/no-person-scope/ordinary", left, right, right.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
	}
	for _, mode := range []identifierComparisonMode{compareWToB, compareBToH} {
		leftVary := wtobVaryMergedPrefer
		if mode == compareWToB {
			leftVary = wtobVaryLines
		}
		t.Run(string(mode), func(t *testing.T) {
			res := compare(mode, step(lWin, leftVary, nil), step(rWin, wtobVaryMergedPrefer, nil))
			if !res.Equal {
				t.Fatalf("the same step whose captures agree must compare equal: %v", res.Differences)
			}
			if mode == compareWToB && res.CompatList != wToBCompatibilityListVersion {
				t.Fatalf("W-to-B must ask the compatibility list, got %q", res.CompatList)
			}
			for _, c := range []struct {
				name, at string
				change   func(*identifierRequestEffectDelta)
			}{
				{"a-row-only-the-right-side-wrote", "table:issues[", row},
				{"a-probe-only-the-right-side-moved", "effect:listener_requests", func(d *identifierRequestEffectDelta) { d.Probes["listener_requests"] = 1 }},
				{"a-call-only-the-right-side-sent", "effect:listener-calls", func(d *identifierRequestEffectDelta) {
					d.Calls["listener"] = []map[string]any{identifierProbeCall(http.MethodGet, "/v1/interests/K-1", http.StatusOK,
						&identifierCapturedRequest{EscapedPath: "/v1/interests/K-1", RequestURI: "/v1/interests/K-1", Header: map[string]any{}})}
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					res := compare(mode, step(lWin, leftVary, nil), step(rWin, wtobVaryMergedPrefer, c.change))
					if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, c.at) }) {
						t.Fatalf("an effect only the right side's capture holds must fail at %s: %v", c.at, res.Differences)
					}
				})
			}
		})
	}
	before := func(o actorReplyObs) identifierObservedAnswer {
		obs := o.observed
		obs.RequestEffects, obs.Sent = nil, nil
		return obs
	}
	if res := compareIdentifierAnswers(before(step(lWin, wtobVaryMergedPrefer, nil)), before(step(rWin, wtobVaryMergedPrefer, row)), identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
		t.Fatalf("control: the observation without its capture cannot see the row, so it must compare equal: %v", res.Differences)
	}
}

// TestActorFamiliesCompareARepeatedKeyAsBsOwnRow holds a control family's comparison of a step that
// sends again the key of an earlier step, which each build answers from the row it stored for that
// step, as the delivery-acceptance family's replay of the owner's accept: the step is found as a
// repeat of the earlier step, and W-to-B B's refreshed write_recipients passes against the audience
// the earlier step's seeds predict, its event bound to the row its own window appended. A step under
// a key of its own is no repeat, and an earlier write whose capture binds no event, or whose seeds
// predict nothing, fails the comparison, named. The control is the repeat compared as a step under
// a key of its own, whose window appended no event the prediction names.
func TestActorFamiliesCompareARepeatedKeyAsBsOwnRow(t *testing.T) {
	t.Parallel()
	const event = 57
	r, w, b := wtobTestAcceptReplay(event)
	step := func(key string, answer identifierObservedAnswer) actorReplyObs {
		req := identifierBuiltRequest{Method: r.method, Path: r.path, Body: r.body, IdempotencyKey: key, Credential: r.cred, inventoryEffects: answer.RequestEffects}
		answer.Method = r.method
		answer.Sent = &identifierSentRequest{Method: r.method, Pattern: r.pattern, Path: r.path, ContentType: "application/json", Body: []byte(r.body), IdempotencyKey: key, Credential: r.cred}
		return actorReplyObs{req: req, win: answer.Window, observed: answer}
	}
	first := b
	first.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {wtobTestEvent(event, "message.accepted", map[string]any{"message_id": "m-1"})}}, nil)
	observed := map[string]actorReplyObs{"first": step(r.key, first), "replay": step(r.key, b), "repeat": step(r.key+"-repeat", b)}
	predicted := observed["first"]
	predicted.predicted = actorAcceptPrediction(actorAcceptRoutes[0], "first")
	observed["first"] = predicted
	repeated := actorRepeatedStep(observed, []string{"first"}, observed["replay"])
	if repeated == nil || repeated.observed.RequestEffects != first.RequestEffects {
		t.Fatalf("the replay sends the first step's key, so it must be found as a repeat of that step (found a step: %t)", repeated != nil)
	}
	if got := actorRepeatedStep(observed, []string{"first", "replay"}, observed["repeat"]); got != nil {
		t.Fatalf("a step under a key of its own must be no repeat, got a repeat of the step sent with %q", got.observed.Sent.IdempotencyKey)
	}
	compare := func(ro actorReplyObs) identifierComparisonResult {
		return actorCompareStep(compareWToB, "delivery-acceptance-controls/accept-v1/replay", step(r.key, w), ro, ro.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
	}
	replay := observed["replay"]
	replay.repeats = repeated
	if res := compare(replay); !res.Equal {
		t.Fatalf("a repeat of a key B created, under the audience its earlier write's seeds predict, must pass: %v", res.Differences)
	}
	const stored = "compat list fixture: the audience B's write of the step whose key this step repeats stored: "
	for _, c := range []struct {
		name, want string
		edit       func(*actorReplyObs)
	}{
		{"an-earlier-write-with-no-capture", stored + "B's request effects were not observed", func(o *actorReplyObs) { o.observed.RequestEffects = nil }},
		{"an-earlier-write-its-seeds-predict-nothing-for", stored + errWtobUnpredicted.Error(), func(o *actorReplyObs) { o.predicted = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			earlier := *repeated
			c.edit(&earlier)
			replay := observed["replay"]
			replay.repeats = &earlier
			if res := compare(replay); res.Equal || !slices.Contains(res.Differences, c.want) {
				t.Fatalf("the comparison must fail with %q: %v", c.want, res.Differences)
			}
		})
	}
	fresh := observed["replay"]
	fresh.predicted = predicted.predicted
	const want = "compat rule WB-1: WB-1 positive contract: B's window appended 0 events of message.accepted, where the case predicts 1"
	if res := compare(fresh); res.Equal || !slices.Contains(res.Differences, want) {
		t.Fatalf("control: the repeat compared as a step under a key of its own must fail WB-1 with %q: %v", want, res.Differences)
	}
}

// actorTestStep is one side's observation (0 W, 1 B) of a control family's step, sent under the
// shared agent token as the families send theirs: method on path, which pattern names, with body
// and key, answered status with answer and headers, in a window that appended events.
func actorTestStep(side int, method, pattern, path, body, key string, status int, answer string, headers map[string][]string, events ...r4TableRow) actorReplyObs {
	a := wtobTestAnswer(side, status, answer, headers)
	a.Method = method
	a.Sent = &identifierSentRequest{Method: method, Pattern: pattern, Path: path, ContentType: "application/json", Body: []byte(body), IdempotencyKey: key, Credential: credSharedAgent}
	a.RequestEffects = wtobTestDelta(side, map[string][]r4TableRow{"events": events}, nil)
	req := identifierBuiltRequest{Method: method, Path: path, Body: body, IdempotencyKey: key, Credential: credSharedAgent, inventoryEffects: a.RequestEffects}
	return actorReplyObs{req: req, win: a.Window, observed: a}
}

// actorTestRecipients is a write_recipients value: known, its items as JSON, and its event ids.
func actorTestRecipients(known bool, items []string, ids []int64) string {
	events := make([]string, len(ids))
	for i, id := range ids {
		events[i] = strconv.FormatInt(id, 10)
	}
	return fmt.Sprintf(`{"known":%t,"items":[%s],"event_ids":[%s]}`, known, strings.Join(items, ","), strings.Join(events, ","))
}

// actorTestInbox is the person-inbox item of login in state.
func actorTestInbox(login, state string) string {
	return `{"kind":"person","id":"` + login + `","state":"` + state + `"}`
}

// actorTestExtraEvent is an event of a kind no prediction of the control families names, which a
// control appends in a write's window beside the write's own events, on both sides.
func actorTestExtraEvent(id int64) r4TableRow { return wtobTestEvent(id, "issue.updated", nil) }

// actorTestHoldsPrediction holds compare, a step's W-to-B comparison under rule, to B's recorded
// value: known, naming the cookie's person in its Inbox where person holds, and the write's own
// events, of which there are events. Each control fails by name in rule's positive contract: an
// unknown audience; an event of a kind no prediction names, appended in the write's window and
// named in B's answer; and B naming the person in another state, or not at all, where the recorded
// value names the person, and naming the person where it does not.
func actorTestHoldsPrediction(t *testing.T, rule string, person bool, events int, compare func(t *testing.T, known bool, persons []string, extra bool) identifierComparisonResult) {
	t.Helper()
	inbox := actorTestInbox(idRefPersonEmail, "inbox")
	var recorded []string
	if person {
		recorded = []string{inbox}
	}
	if res := compare(t, true, recorded, false); !res.Equal {
		t.Fatalf("the recorded step must pass: %v", res.Differences)
	}
	type control struct {
		name, want string
		known      bool
		persons    []string
		extra      bool
	}
	controls := []control{
		{"an-unknown-audience", "known=false want=true", false, recorded, false},
		{"an-event-of-a-kind-no-prediction-names", fmt.Sprintf("event_ids len=%d want=%d", events+1, events), true, recorded, true},
	}
	if person {
		controls = append(controls,
			control{"the-person-in-another-state", fmt.Sprintf("items[0]={person,%s,subscribed} want={person,%s,inbox}", idRefPersonEmail, idRefPersonEmail),
				true, []string{actorTestInbox(idRefPersonEmail, "subscribed")}, false},
			control{"the-person-missing", "items len=0 want=1", true, nil, false})
	} else {
		controls = append(controls, control{"a-person-no-seed-predicts", "items len=1 want=0", true, []string{inbox}, false})
	}
	at := "compat rule " + rule + " body unwrap failed: " + rule + " positive contract at $.write_recipients: "
	for _, c := range controls {
		t.Run(c.name, func(t *testing.T) {
			res := compare(t, c.known, c.persons, c.extra)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, at+c.want) }) {
				t.Fatalf("the control must fail with %q: %v", at+c.want, res.Differences)
			}
		})
	}
}

// TestActorReplyStepsTakeTheRecipientsTheirSeedsPredict holds each kind of reply step W-to-B to the
// write_recipients its stack's seeds predict (actorReplyPrediction), through the comparison the
// family makes of the step (actorCompareStep), with the answers and window events B ccd91893 gives
// it: a first reply in an issue's thread, to a comment or a message, which names the root's author;
// a first reply to a direct message, by the session it targets or by that session's successor,
// which names its author, also where the message is a '/' command no session took as its turn,
// and names nobody where the session took a '/' or '!' command as its turn; a definition's answer
// and a repeat under a key of its own, which append no event; and the replay of the successor's
// reply, under the audience its first reply's seeds predict and its direct root, and, on a route
// B's route table names as re-reading its post, under the Vary B's key row stored. Each seed is
// the one seedActorReplyBranch gives its branch, or that seed with its direct root's body and turn
// changed. Each recorded step passes and each control fails by name (actorTestHoldsPrediction), and
// so do a replay whose first reply's seeds predict nothing or whose step carries no direct root,
// and a re-read replay with the merged Vary or whose first reply's capture holds no key row. Every
// step of every branch that answers a write of its own carries a prediction, and no other step does.
func TestActorReplyStepsTakeTheRecipientsTheirSeedsPredict(t *testing.T) {
	t.Parallel()
	const item, reply, answered, extra = "0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000d1", int64(7), int64(8)
	route := func(name string) actorReplyRoute {
		return actorReplyRoutes[slices.IndexFunc(actorReplyRoutes, func(rt actorReplyRoute) bool { return rt.name == name })]
	}
	// step is one side's observation of replier's reply on rt under key: W's answer, and B's with
	// recipients, each in a window that appended events.
	step := func(side int, rt actorReplyRoute, replier, key string, status int, recipients string, headers map[string][]string, events ...r4TableRow) actorReplyObs {
		body := `{"attempt":1,"body":"Authorized reply branch answer.","actor":{"kind":"session","id":"` + replier + `"}}`
		answer := `{"id":"` + reply + `"}` + "\n"
		if recipients != "" {
			answer = `{"id":"` + reply + `","write_recipients":` + recipients + `}` + "\n"
		}
		return actorTestStep(side, http.MethodPost, rt.path("{id}"), rt.path(item), body, key, status, answer, headers, events...)
	}
	successor := actorReplySeed{replier: "ar1-rp2-successor-new", author: idRefPersonEmail, direct: actorReplyDirectRoot("ar1-rp2-successor-old", "Reply branch direct message.")}
	// command is the successor's seed with its direct root's body and whether the old session took
	// it as its turn.
	command := func(body string, turn bool) actorReplySeed {
		seed, root := successor, *successor.direct
		root.Body, root.TakenAsTurn = body, turn
		seed.direct = &root
		return seed
	}
	for _, p := range []struct {
		route, branch, variant string
		seed                   actorReplySeed
		first, repeat          int
		person                 bool
	}{
		{"reply-comment-v1", "owner", "", actorReplySeed{replier: "ar1-rp3-owner-owner", author: idRefPersonEmail}, http.StatusCreated, http.StatusOK, true},
		{"reply-comment-v2", "successor", "", actorReplySeed{replier: "ar1-rp4-successor-new", author: idRefPersonEmail}, http.StatusCreated, http.StatusOK, true},
		{"reply-message-v1", "role", "", actorReplySeed{replier: "ar1-rp1-role-new", author: idRefPersonEmail}, http.StatusCreated, http.StatusOK, true},
		{"reply-message-v2", "kept", "", actorReplySeed{replier: "ar1-rp2-kept-new", author: idRefPersonEmail}, http.StatusCreated, http.StatusOK, true},
		{"reply-message-v1", "owner", "", actorReplySeed{replier: "ar1-rp1-owner-owner", author: idRefPersonEmail, direct: actorReplyDirectRoot("ar1-rp1-owner-owner", "Reply branch direct message.")}, http.StatusCreated, http.StatusOK, true},
		{"reply-message-v2", "successor", "", successor, http.StatusCreated, http.StatusOK, true},
		{"reply-message-v2", "successor", "-slash-command-no-turn", command("/compact", false), http.StatusCreated, http.StatusOK, true},
		{"reply-message-v2", "successor", "-slash-command-turn", command("/compact", true), http.StatusCreated, http.StatusOK, false},
		{"reply-message-v2", "successor", "-bang-command-turn", command("!stop", true), http.StatusCreated, http.StatusOK, false},
		{"reply-message-v1", "definition", "", actorReplySeed{replier: "ar1-rp1-definition-writer"}, http.StatusAccepted, http.StatusAccepted, false},
	} {
		rt := route(p.route)
		kind := "message.answered"
		if rt.comment {
			kind = "comment.answered"
		}
		var own []r4TableRow
		if p.branch != "definition" {
			own = []r4TableRow{wtobTestEvent(answered, kind, map[string]any{"id": reply})}
		}
		for _, s := range []struct {
			name   string
			status int
			own    []r4TableRow
			person bool
		}{{"first", p.first, own, p.person}, {"repeat", p.repeat, nil, false}} {
			caseID := "reply-controls/" + p.route + "/" + p.branch + "/" + s.name
			t.Run(p.route+"/"+p.branch+p.variant+"/"+s.name, func(t *testing.T) {
				key := "ar1-rp-" + p.route + "-" + p.branch + "-1-" + s.name
				predicted := actorReplyPrediction(rt, p.branch, s.name, p.seed)
				actorTestHoldsPrediction(t, "WB-1", s.person, len(s.own), func(t *testing.T, known bool, persons []string, more bool) identifierComparisonResult {
					events := slices.Clone(s.own)
					var ids []int64
					if len(events) > 0 {
						ids = []int64{answered}
					}
					if more {
						events, ids = append(events, actorTestExtraEvent(extra)), append(ids, extra)
					}
					w := step(0, rt, p.seed.replier, key, s.status, "", wtobTestHeaders("Vary", wtobVaryLines), events...)
					b := step(1, rt, p.seed.replier, key, s.status, actorTestRecipients(known, persons, ids), wtobTestHeaders("Vary", wtobVaryMerged), events...)
					b.predicted, b.root = predicted, p.seed.direct
					return actorCompareStep(compareWToB, caseID, w, b, b.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
				})
			})
		}
	}

	t.Run("reply-message-v2/successor/replay", func(t *testing.T) {
		rt := route("reply-message-v2")
		const key = "ar1-rp-reply-message-v2-successor-1-first"
		own := wtobTestEvent(answered, "message.answered", map[string]any{"id": reply})
		stored := wtobTestKeyRow(key, map[string]any{"headers": map[string]any{"Vary": []any{"Accept-Encoding", "Dispatch-Trees"}}})
		first := func(events ...r4TableRow) actorReplyObs {
			o := step(1, rt, successor.replier, key, http.StatusCreated, actorTestRecipients(true, []string{actorTestInbox(idRefPersonEmail, "inbox")}, []int64{answered}),
				wtobTestHeaders("Vary", wtobVaryMerged), events...)
			o.predicted, o.root = actorReplyPrediction(rt, "successor", "first", successor), successor.direct
			o.observed.RequestEffects.Tables["request_keys"] = []r4TableRow{stored}
			return o
		}
		// replay is the comparison of the replay of earlier, B answering recipients under bVary, with
		// root as the step's direct root, on a stack whose route table names rereads as re-reading
		// their post.
		replay := func(earlier actorReplyObs, recipients string, bVary []string, root *identifierWToBDirectRoot, rereads map[identifierWToBRouteKey]bool) identifierComparisonResult {
			w := step(0, rt, successor.replier, key, http.StatusCreated, "", wtobTestHeaders("Vary", wtobVaryLines, "Idempotency-Replayed", wtobReplayedLine))
			b := step(1, rt, successor.replier, key, http.StatusCreated, recipients, wtobTestHeaders("Vary", bVary, "Idempotency-Replayed", wtobReplayedLine))
			b.predicted, b.root, b.repeats, b.rereads = actorReplyPrediction(rt, "successor", "replay", successor), root, &earlier, rereads
			return actorCompareStep(compareWToB, "reply-controls/reply-message-v2/successor/replay", w, b, b.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
		}
		actorTestHoldsPrediction(t, "WB-5", true, 1, func(t *testing.T, known bool, persons []string, more bool) identifierComparisonResult {
			if more {
				return replay(first(own, actorTestExtraEvent(extra)), actorTestRecipients(known, persons, []int64{answered, extra}), wtobVaryMerged, successor.direct, nil)
			}
			return replay(first(own), actorTestRecipients(known, persons, []int64{answered}), wtobVaryMerged, successor.direct, nil)
		})
		recorded := actorTestRecipients(true, []string{actorTestInbox(idRefPersonEmail, "inbox")}, []int64{answered})
		rereads := map[identifierWToBRouteKey]bool{{Method: http.MethodPost, Pattern: rt.path("{id}")}: true}
		if res := replay(first(own), recorded, wtobVaryLines, successor.direct, rereads); !res.Equal {
			t.Fatalf("a replay of a route that re-reads its post, under the Vary B's key row stored, must pass: %v", res.Differences)
		}
		unpredicted, unstored := first(own), first(own)
		unpredicted.predicted = nil
		delete(unstored.observed.RequestEffects.Tables, "request_keys")
		for _, c := range []struct {
			name, want string
			earlier    actorReplyObs
			bVary      []string
			root       *identifierWToBDirectRoot
			rereads    map[identifierWToBRouteKey]bool
		}{
			{"a-first-reply-its-seeds-predict-nothing-for", "compat list fixture: the audience B's write of the step whose key this step repeats stored: " + errWtobUnpredicted.Error(),
				unpredicted, wtobVaryMerged, successor.direct, nil},
			{"a-replay-with-no-direct-root", "compat rule WB-5: WB-5: recipients match no captured pattern of the positive value contract", first(own), wtobVaryMerged, nil, nil},
			{"a-re-read-replay-with-the-merged-vary", "compat rule WB-4b header:Vary must be", first(own), wtobVaryMerged, successor.direct, rereads},
			{"a-re-read-replay-whose-first-reply-stored-no-key-row", "compat rule WB-4b: WB-4b: a replay of POST " + rt.path("{id}") + " re-reads its post and sends the Vary its key's row stored, which the case does not give",
				unstored, wtobVaryLines, successor.direct, rereads},
		} {
			t.Run(c.name, func(t *testing.T) {
				res := replay(c.earlier, recorded, c.bVary, c.root, c.rereads)
				if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, c.want) }) {
					t.Fatalf("the replay must fail with %q: %v", c.want, res.Differences)
				}
			})
		}
	})

	t.Run("every-write-step-carries-a-prediction", func(t *testing.T) {
		for _, rt := range actorReplyRoutes {
			for _, branch := range actorReplyBranches(rt) {
				for _, s := range actorReplySteps {
					if got, want := actorReplyPrediction(rt, branch, s, actorReplySeed{}) != nil, s == "first" || s == "repeat"; got != want {
						t.Errorf("%s/%s/%s: predicts recipients %t, want %t", rt.name, branch, s, got, want)
					}
				}
			}
		}
	})
}

// TestActorReplyBindsEachStacksSeededEnvelope holds a reply case's B-to-H comparison of its first
// reply to the envelope each stack's own seed read from the attempt that reply settles
// (actorReplyBindEnvelope): attempt 1's row keeps that envelope before and after the reply, a
// message's and a mention's alike, and it binds. The control is the comparison with no envelope
// bound, as the family compared before, which fails at the envelope in both images; another seed's
// envelope bound fails there too, and a stack whose attempt settled with none binds nothing, so its
// row still differs.
func TestActorReplyBindsEachStacksSeededEnvelope(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	b, h := &identifierRoleStack{Role: actorReplyRoleB}, &identifierRoleStack{Role: actorReplyRoleH}
	type side struct {
		win                   identifierTimeWindow
		item, reply, envelope string
	}
	left := side{identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)},
		"0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000d1", "6bc26504c0669facb8e3257faea2c2a5"}
	right := side{identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)},
		"0195d1a0-3242-7000-8000-0000000000a2", "0195d1a0-3242-7000-8000-0000000000d2", "3c32ead11bc8d75b968132e9224b0d0d"}
	const anotherSeeds = "9593571ad4ca770f154940b85f33908f"
	for _, comment := range []bool{false, true} {
		table, key, items := "message_deliveries", "message_id=%s,attempt=1", "messages.id"
		if comment {
			table, key, items = "comment_deliveries", "comment_id=%s,target=role:ar1rprole-1,attempt=1", "comments.id"
		}
		// first is s's first reply: the attempt row it settles, holding envelope before and after.
		first := func(s side, envelope any) actorReplyObs {
			image := func(replied any) map[string]any {
				row := map[string]any{"attempt": json.Number("1"), "state": "sent", "envelope_id": envelope, "reply_id": replied}
				if comment {
					row["comment_id"], row["target"] = s.item, "role:ar1rprole-1"
				} else {
					row["message_id"] = s.item
				}
				return row
			}
			effects := &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{table: {{Key: fmt.Sprintf(key, s.item), Columns: map[string]any{
					"operation": "changed", "before": image(nil), "after": image(s.reply),
				}}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: s.win,
			}
			req := identifierBuiltRequest{Method: http.MethodPost, Credential: credSharedAgent, inventoryEffects: effects}
			return actorObserve(req, httpAnswer{status: http.StatusCreated, header: http.Header{}, body: []byte("{}")}, nil, s.win, nil, "", "", nil)
		}
		// compare binds and compares as actorCompareBuilds does, B's seed and H's having read
		// envelopes, H's row holding rightRow.
		compare := func(t *testing.T, envelopes map[*identifierRoleStack]string, rightRow any) (identifierComparisonResult, int) {
			lo, ro := first(left, left.envelope), first(right, rightRow)
			built := ro.req
			built.IDPaths, built.TimestampPaths = map[string]string{}, map[string]identifierTimestampBinding{}
			// The case's seeds bind the item, and the reply's answer binds the reply.
			built.AfterComparison = func(tb testing.TB, _ *identifierBuiltRequest, _, _ *identifierRoleStack, _, _ httpAnswer, binder *identifierIDBinder) {
				for _, pair := range [][2]string{{left.item, right.item}, {left.reply, right.reply}} {
					if err := binder.BindPair(pair[0], pair[1], items); err != nil {
						tb.Fatal(err)
					}
				}
			}
			actorReplyBindEnvelope(&built, comment, envelopes)
			binder := newIdentifierIDBinder()
			failed := identifierRunSoftly(t, func(tb testing.TB) { built.AfterComparison(tb, &built, b, h, lo.ans, ro.ans, binder) })
			return actorCompareStep(compareBToH, "reply-controls/reply-message-v1/owner/first", lo, ro, built, binder, identifierEffectConfig{}, nil), failed
		}
		t.Run(table, func(t *testing.T) {
			seeded := map[*identifierRoleStack]string{b: left.envelope, h: right.envelope}
			if res, failed := compare(t, seeded, right.envelope); !res.Equal || failed > 0 {
				t.Fatalf("the envelope each stack's own seed read must bind in both images (failed binder checks=%d): %v", failed, res.Differences)
			}
			at := fmt.Sprintf("table:%s[%s].", table, fmt.Sprintf(key, left.item))
			res, failed := compare(t, map[*identifierRoleStack]string{}, right.envelope)
			want := []string{
				fmt.Sprintf("%safter.envelope_id value mismatch: left=%q right=%q", at, left.envelope, right.envelope),
				fmt.Sprintf("%sbefore.envelope_id value mismatch: left=%q right=%q", at, left.envelope, right.envelope),
			}
			if got := slices.Sorted(slices.Values(res.Differences)); res.Equal || failed > 0 || !slices.Equal(got, want) {
				t.Fatalf("control: with no envelope bound the comparison must fail at the envelope in both images alone (failed binder checks=%d)\n got: %q\nwant: %q", failed, got, want)
			}
			for _, c := range []struct {
				name      string
				envelopes map[*identifierRoleStack]string
				rightRow  any
			}{
				{"another-seed's-envelope-bound", map[*identifierRoleStack]string{b: left.envelope, h: anotherSeeds}, right.envelope},
				{"a-stack-whose-attempt-holds-none", map[*identifierRoleStack]string{b: left.envelope, h: ""}, nil},
			} {
				t.Run(c.name, func(t *testing.T) {
					res, failed := compare(t, c.envelopes, c.rightRow)
					for _, image := range []string{"before", "after"} {
						if res.Equal || failed > 0 || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, at+image+".envelope_id ") }) {
							t.Fatalf("the comparison must fail at %s%s.envelope_id with every binder check passing (failed binder checks=%d): %v", at, image, failed, res.Differences)
						}
					}
				})
			}
		})
	}
}

// TestActorReplyComparesTheThreadRowsItsReplyMoves holds a reply step's capture, on a database of
// this tree's migrations, to the Inbox row its reply moves. Each reply route's step captures the
// tables actorStepTables gives it over actorReplyExtraTables. A person's post in an issue's thread
// and a session's reply to it, inserted with the columns the reply's own insert names
// (insertSessionReply, answerCommentDelivery), move the person's user_threads row through the
// thread's trigger: the step's capture compares that row, from version 0 with no reply to version
// 1 with the reply as its last, and the table guard names no user_threads. Two controls must fail
// the guard: the set the family captured before, without user_threads, names that table as the
// census found it; and with the step's own set, a session's reply in a direct thread its person
// dismissed clears the dismissal through its own trigger, and the guard names
// user_agent_thread_dismissed, which the set does not hold.
func TestActorReplyComparesTheThreadRowsItsReplyMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const (
		person  = `{"kind":"user","id":"` + idRefPersonEmail + `"}`
		replier = `{"kind":"session","id":"ar1-rp-thread-new"}`
		target  = "session:ar1-rp-thread-new"
	)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ARTH', 'ARTH', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('ARTH-1', 'ARTH', 1, 'Reply threads', '` + person + `', 'U')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	insert := func(t *testing.T, statement string, args ...any) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, statement, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return id
	}
	rowsOf := func(t *testing.T, table string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from `+table).Scan(&n); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return n
	}
	changed := func(table string, before, after int) string {
		return fmt.Sprintf("table %s outside the compared set changed: a row of a table outside the case's compared set was inserted, updated or deleted between its two snapshots (rows before=%d after=%d)", table, before, after)
	}
	// window snapshots the database with compared as its compared set and read as its read list,
	// runs write, and snapshots it again, as a step's capture does around its request. It answers
	// what write answered, the guard's findings that name table, and the delta of the two
	// snapshots. The inserts stand in for the reply's row alone, so the guard's findings for the
	// queues its handler settles in its own transaction are not read.
	window := func(t *testing.T, compared, read []string, table string, write func(t *testing.T) string) (string, []string, *identifierRequestEffectDelta) {
		t.Helper()
		before, err := captureEffectTables(ctx, pool, compared, read)
		if err != nil {
			t.Fatalf("the snapshot before: %v", err)
		}
		written := write(t)
		after, err := captureEffectTables(ctx, pool, compared, read)
		if err != nil {
			t.Fatalf("the snapshot after: %v", err)
		}
		delta, err := identifierRequestEffectsDelta(before, after)
		if err != nil {
			t.Fatalf("the delta: %v", err)
		}
		var named []string
		for _, finding := range identifierTableGuard(before, after) {
			if strings.HasPrefix(finding, "table "+table+" ") {
				named = append(named, finding)
			}
		}
		return written, named, delta
	}
	inv := actorRowLoadInventory()
	for _, rt := range actorReplyRoutes {
		t.Run(rt.name, func(t *testing.T) {
			entry, ok := inv[rt.entryID]
			if !ok {
				t.Fatalf("inventory missing reply route %s", rt.entryID)
			}
			step := actorStepTables(entry, identifierBuiltRequest{ExtraTables: actorReplyExtraTables(&actorRowCase{entry: entry}, "role")})
			// thread inserts the person's post on the issue, and answers it and the insert of the
			// session's reply to it.
			thread := func(t *testing.T) (string, func(t *testing.T) string) {
				t.Helper()
				if rt.comment {
					root := insert(t, `insert into comments (issue_key, author, body) values ('ARTH-1', $1::jsonb, 'Root.') returning id::text`, person)
					return root, func(t *testing.T) string {
						return insert(t, `insert into comments (issue_key, author, body, reply_to) values ('ARTH-1', $1::jsonb, 'Reply.', $2::uuid) returning id::text`, replier, root)
					}
				}
				root := insert(t, `insert into messages (issue_key, author, body, target) values ('ARTH-1', $1::jsonb, 'Root.', $2) returning id::text`, person, target)
				return root, func(t *testing.T) string {
					return insert(t, `insert into messages (issue_key, author, body, target, in_reply_to) values ('ARTH-1', $1::jsonb, 'Reply.', $2, $3::uuid) returning id::text`, replier, target, root)
				}
			}

			root, reply := thread(t)
			replyID, named, delta := window(t, step.ExtraTables, step.ReadTables, "user_threads", reply)
			if len(named) != 0 {
				t.Fatalf("the step compares user_threads, so the guard must not name it: %q", named)
			}
			rows := delta.Tables["user_threads"]
			key := "login=" + idRefPersonEmail + ",thread_id=" + root
			if len(rows) != 1 || rows[0].Key != key || rows[0].Columns["operation"] != "changed" {
				t.Fatalf("the step's capture must compare the person's row %s, changed, and no other: %+v", key, rows)
			}
			before, _ := rows[0].Columns["before"].(map[string]any)
			after, _ := rows[0].Columns["after"].(map[string]any)
			if fmt.Sprint(before["version"]) != "0" || before["last_reply_id"] != nil || before["replied_at"] != nil ||
				fmt.Sprint(after["version"]) != "1" || after["last_reply_id"] != replyID || after["replied_at"] == nil {
				t.Fatalf("the person's row must move from version 0 with no reply to version 1 with reply %s as its last: before %v, after %v", replyID, before, after)
			}

			t.Run("control-the-set-without-user_threads", func(t *testing.T) {
				_, reply := thread(t)
				without := slices.DeleteFunc(slices.Clone(step.ExtraTables), func(table string) bool { return table == "user_threads" })
				_, named, _ := window(t, without, step.ReadTables, "user_threads", reply)
				n := rowsOf(t, "user_threads")
				if want := changed("user_threads", n, n); !slices.Equal(named, []string{want}) {
					t.Fatalf("the guard must name user_threads, outside the set, as %q: %q", want, named)
				}
			})
			if rt.comment {
				return
			}
			t.Run("control-a-dismissal-the-reply-clears", func(t *testing.T) {
				root := insert(t, `insert into messages (author, body, target) values ($1::jsonb, 'Direct.', $2) returning id::text`, person, target)
				if _, err := pool.Exec(ctx, `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ($1, $2::uuid, now())`, idRefPersonEmail, root); err != nil {
					t.Fatalf("dismiss the direct thread: %v", err)
				}
				n := rowsOf(t, "user_agent_thread_dismissed")
				_, named, _ := window(t, step.ExtraTables, step.ReadTables, "user_agent_thread_dismissed", func(t *testing.T) string {
					return insert(t, `insert into messages (author, body, target, in_reply_to) values ($1::jsonb, 'Reply.', $2, $3::uuid) returning id::text`, replier, target, root)
				})
				if want := changed("user_agent_thread_dismissed", n, n-1); !slices.Equal(named, []string{want}) {
					t.Fatalf("the guard must name the dismissal the reply cleared, outside the set, as %q: %q", want, named)
				}
			})
		})
	}
}
