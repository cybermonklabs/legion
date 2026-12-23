package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ---- WB-1 (amended): an unknown audience where B's listener read failed ----

// wtobInterestReadsFailed is whether the case's answer was sent on a stack whose interest reads
// through Envoy fail by the stack's own setup (identifierWToBFixture.InterestReadsFailed). B's writeRecipients
// reads each subject's interests through Envoy, and a failed read makes the audience unknown
// (api/write_recipients.go:274-278 at B, ba3eaa4467), so the contract's value is unknown there.
func wtobInterestReadsFailed(c *identifierWToBCase) bool {
	return c.Fixture.InterestReadsFailed[c.Answer]
}

// wtobInterestReadsFailedAudience is whether want is a value list v3 admits on such a stack: an unknown
// audience with the ids of the events B's window appended, which B keeps when the interest read
// fails, and either no item or the one attempted session item the window's rows give, which B
// still lists from its delivery rows (the outage forms' send_retry).
func wtobInterestReadsFailedAudience(c *identifierWToBCase, want expectedWriteRecipients) bool {
	if !wtobInterestReadsFailed(c) || want.Known || len(want.EventIDs) == 0 {
		return false
	}
	switch items := want.Items; len(items) {
	case 0:
		return true
	case 1:
		return items[0].Kind == "session" && items[0].State == "attempted" && items[0].SessionID == nil && len(items[0].Attempts) > 0
	}
	return false
}

// ---- WB-1 (amended): the attempts the case's inputs plan ----

// wtobPlannedAttempts holds want to the attempts the case's inputs plan for the answer
// (identifierWToBFixture.AttemptPlans): after the routed sessions B names first, exactly one
// attempted item, whose attempts are the plan's, one for one and in order, each with its number,
// mode, state and kept flag. A session plan's item is that session, each attempt to it; a role
// plan's is held to it by wtobPlannedRoleAttempts. Any other value is an error naming the first
// place it departs from the plan.
func wtobPlannedAttempts(c *identifierWToBCase, want expectedWriteRecipients) error {
	plan := c.Fixture.AttemptPlans[c.Answer]
	items := want.Items
	for len(items) > 0 && wtobRoutedItem(items[0]) {
		items = items[1:]
	}
	if len(items) != 1 {
		return fmt.Errorf("%d items after the routed sessions, where the plan names one attempted item", len(items))
	}
	item := items[0]
	if len(plan) > 0 && plan[0].Role != "" {
		return wtobPlannedRoleAttempts(c, want, item, plan)
	}
	if item.Kind != "session" || item.State != "attempted" {
		return fmt.Errorf("a %s item %s, where the plan names an attempted session", item.Kind, item.State)
	}
	if len(item.Attempts) != len(plan) {
		return fmt.Errorf("%d attempts, where the plan names %d", len(item.Attempts), len(plan))
	}
	for i, a := range item.Attempts {
		if a.Target != "session:"+item.ID {
			return fmt.Errorf("attempt %d targets %s, not its session", i+1, a.Target)
		}
		if err := wtobPlannedAttempt(i, a, plan[i]); err != nil {
			return err
		}
	}
	return nil
}

// wtobPlannedAttempt is the error naming how attempt i, a, departs from the plan's p: its number,
// mode, state or kept flag.
func wtobPlannedAttempt(i int, a expectedRecipientAttempt, p identifierWToBPlannedAttempt) error {
	switch {
	case a.Attempt != p.Attempt:
		return fmt.Errorf("attempt %d is number %d, where the plan names %d", i+1, a.Attempt, p.Attempt)
	case a.Delivery != p.Delivery:
		return fmt.Errorf("attempt %d delivers %s, where the plan names %s", i+1, a.Delivery, p.Delivery)
	case a.State != p.State:
		return fmt.Errorf("attempt %d is %s, where the plan names %s", i+1, a.State, p.State)
	case a.Kept != p.Kept:
		return fmt.Errorf("attempt %d kept=%t, where the plan names kept=%t", i+1, a.Kept, p.Kept)
	}
	return nil
}

// wtobSessionOf is the session id p points to, "" for none.
func wtobSessionOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// wtobPlannedRoleAttempts holds item, the attempted item of want, to a plan of attempts to a role:
// the role item, naming the holder the case makes the role resolve to, or none where it resolves to
// none, as B builds it from the delivery rows (addRecordedWriteRecipients,
// api/write_recipients.go:384-403 at B ccd91893; the role resolved,
// api/envoy_resolve.go:176-205, or kept for an unheld holder, :184,263-272). Each attempt targets
// role:<role> for that holder, and its item is the one message or comment the request minted
// (wtobMintedItem). B keeps the audience known unless an attempt names no session and was not kept
// (api/write_recipients.go:253-255). A message's send the listener settles appends its receipt
// among the write's events, and one it leaves pending for the role's holder appends none
// (awaitRoleHolder, api/message_delivery.go:1127-1145). A comment mention's receipt is appended by
// the mention's sender, detached from the request (completeCommentDelivery,
// api/comment_delivery.go:824-851 at B ccd91893), so the request's capture does not take it
// (nameWriteRecipients, api/write_recipients.go:110-121). So a message plan's write events are its
// message.created and one receipt for each planned attempt that is not pending, and a comment
// plan's are its comment.created alone.
func wtobPlannedRoleAttempts(c *identifierWToBCase, want expectedWriteRecipients, item expectedRecipientItem, plan []identifierWToBPlannedAttempt) error {
	role, holder := plan[0].Role, plan[0].Holder
	if slices.ContainsFunc(plan, func(p identifierWToBPlannedAttempt) bool { return p.Role != role || p.Holder != holder }) {
		return errors.New("the plan names attempts to more than one role target")
	}
	if item.Kind != "role" || item.ID != role || item.State != "attempted" {
		return fmt.Errorf("a %s item %s %s, where the plan names role %s attempted", item.Kind, item.ID, item.State, role)
	}
	if got := wtobSessionOf(item.SessionID); got != holder {
		return fmt.Errorf("the role item names session %q, where the plan resolves role %s to %q", got, role, holder)
	}
	if len(item.Attempts) != len(plan) {
		return fmt.Errorf("%d attempts, where the plan names %d", len(item.Attempts), len(plan))
	}
	table, settled, allKept := "", 0, true
	for i, a := range item.Attempts {
		p := plan[i]
		switch {
		case a.Target != "role:"+role:
			return fmt.Errorf("attempt %d targets %s, not role:%s", i+1, a.Target, role)
		case wtobSessionOf(a.SessionID) != holder:
			return fmt.Errorf("attempt %d is pinned to session %q, where the plan resolves role %s to %q", i+1, wtobSessionOf(a.SessionID), role, holder)
		}
		if err := wtobPlannedAttempt(i, a, p); err != nil {
			return err
		}
		minted, err := wtobMintedItem(c, a.ItemID)
		if err != nil {
			return fmt.Errorf("attempt %d: %w", i+1, err)
		}
		table = minted
		if p.State != "pending" && table == "messages" {
			settled++
		}
		allKept = allKept && p.Kept
	}
	if known := holder != "" || allKept; want.Known != known {
		return fmt.Errorf("the audience is known=%t, where B keeps it known=%t for attempts to role %s resolving to %q", want.Known, known, role, holder)
	}
	return wtobPlannedReceipts(c, want, strings.TrimSuffix(table, "s"), settled)
}

// wtobMintedItem is the table of the row that id, an attempt's item, names: the one message or
// comment B's window added, which the request minted. A generated id is a value the case cannot
// know before the write, so it binds only to that row; another id, or a window of the request's
// own that added several rows of the table, is an error naming it.
func wtobMintedItem(c *identifierWToBCase, id string) (string, error) {
	for _, table := range []string{"messages", "comments"} {
		rows := wtobAddedRows(c.B.RequestEffects, table)
		if !slices.ContainsFunc(rows, func(row map[string]any) bool { return row["id"] == id }) {
			continue
		}
		if len(rows) != 1 && c.Request.WindowAnswers <= 1 {
			return "", fmt.Errorf("B's window added %d %s rows, where the request mints the one its attempt's item names", len(rows), table)
		}
		return table, nil
	}
	return "", fmt.Errorf("the attempt's item %s is no message or comment B's window added", id)
}

// wtobPlannedReceipts holds want's events to a role plan's: the post's <kind>.created and one
// <kind>.delivery receipt for each of the settled attempts, kind message or comment.
func wtobPlannedReceipts(c *identifierWToBCase, want expectedWriteRecipients, kind string, settled int) error {
	appended, err := wtobAppendedEvents(c.B.RequestEffects)
	if err != nil {
		return err
	}
	kinds := map[int64]string{}
	for _, ev := range appended {
		kinds[ev.id] = ev.kind
	}
	got := map[string]int{}
	for _, id := range want.EventIDs {
		got[kinds[id]]++
	}
	if wantKinds := map[string]int{kind + ".created": 1, kind + ".delivery": settled}; got[kind+".created"] != 1 || got[kind+".delivery"] != settled || len(want.EventIDs) != 1+settled {
		return fmt.Errorf("the write's events are %v, where the plan gives %v", got, wantKinds)
	}
	return nil
}

// ---- WB-1 (amended): the role whose resolution the case withheld ----

// wtobUnresolvedRole holds want, an unknown audience, to the role the case's setup routed its issue
// to and seeded a claim of for its holder, while keeping the listener from resolving the role
// (identifierWToBFixture.RoleRoutes, wtobRoleUnresolved): B's outbox fails to resolve the role
// (resolveRole, outbox/role.go:113 at B ccd91893), so the role's item takes
// state unknown and names the holder of the seeded claim (outbox/write_recipients.go:111-120,132),
// and writeRecipients answers the audience unknown on that error (api/write_recipients.go:248-249).
// It is exactly that one role item, with no attempt, beside the window's events.
func wtobUnresolvedRole(c *identifierWToBCase, want expectedWriteRecipients) error {
	r := c.Fixture.RoleRoutes[c.Answer]
	if r.Role == "" || r.Holder == "" {
		return errors.New("the case names no role and holder it seeded")
	}
	if len(want.Items) != 1 || len(want.EventIDs) == 0 {
		return fmt.Errorf("%d items and %d events, where the entry holds the one role item beside the window's events", len(want.Items), len(want.EventIDs))
	}
	item := want.Items[0]
	if item.Kind != "role" || item.ID != r.Role || item.State != "unknown" || len(item.Attempts) != 0 {
		return fmt.Errorf("a %s item %s %s with %d attempts, where the entry holds role %s unknown with none", item.Kind, item.ID, item.State, len(item.Attempts), r.Role)
	}
	if got := wtobSessionOf(item.SessionID); got != r.Holder {
		return fmt.Errorf("the role item names session %q, where the case seeded the claim for %q", got, r.Holder)
	}
	return nil
}

// ---- WB-1 (amended): a routed session then the held role's attempt ----

// wtobHeldRoleAttempt is whether item is the attempt B records of the role the case's setup routed
// the issue to and seeded a holder of (identifierWToBFixture.RoleRoutes): the role item, attempted,
// naming the seeded holder, with one attempt to role:<role> for that holder, pending, not kept,
// attempt 1 (api/write_recipients.go:236-413 at B, ba3eaa4467). The values come from the case's
// setup inputs and never from B's answer.
func wtobHeldRoleAttempt(c *identifierWToBCase, item expectedRecipientItem) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleClaimed || r.Holder == "" || item.Kind != "role" || item.ID != r.Role || item.State != "attempted" ||
		item.SessionID == nil || *item.SessionID != r.Holder || len(item.Attempts) != 1 {
		return false
	}
	a := item.Attempts[0]
	return a.Target == "role:"+r.Role && a.SessionID != nil && *a.SessionID == r.Holder && a.State == "pending" && !a.Kept && a.Attempt == 1
}

// ---- WB-14a (amended): B refuses every restore ----

// wtobWB14aRefusal is the body B's restoreArtifact builds for the restore c requests since
// a1356b078d: 409 RESTORE_NOT_AVAILABLE naming the slug and name of the document's artifacts row
// in B's rows after the window (restoreNotAvailable, api/artifact_removal.go:541-543 at
// ccd91893). The refusal changes no row, appends no event and makes no call; of B's rows only the
// keyed layer's copy of the answer under the request's own key may change, which WB-11b's own rule
// holds to the answer B sent and to being the only row (wtobFxRefusedWrite.requestKey), and the
// personal token's last_used_at, which B's authentication stamps before the handler
// (agentTokenUse, api/agent_tokens.go:59-63 at ccd91893) and the comparison takes out where W's
// router 404, which reads no credential, left the token alone (dropOneSidedTokenUses). Any other
// effect is an error naming it.
func wtobWB14aRefusal(c *identifierWToBCase) (any, error) {
	d := c.B.RequestEffects
	if !identifierRequestEffectsObserved(d) {
		return nil, errors.New("WB-14a: B's refused restore's effects were not observed")
	}
	for _, table := range slices.Sorted(maps.Keys(d.Tables)) {
		for _, row := range d.Tables[table] {
			if table == "request_keys" && c.Request.IdempotencyKey != "" && wtobFxOperation(row) == "added" &&
				strings.HasSuffix(row.Key, "idempotency_key="+c.Request.IdempotencyKey) ||
				slices.Contains(identifierTokenTables, table) && identifierTokenUseOnly(row) {
				continue
			}
			return nil, fmt.Errorf("WB-14a: B's refused restore changed %s row %s", table, row.Key)
		}
	}
	for _, log := range slices.Sorted(maps.Keys(d.Calls)) {
		if n := len(d.Calls[log]); n > 0 {
			return nil, fmt.Errorf("WB-14a: B's refused restore made %d %s calls", n, log)
		}
	}
	artifact, err := wtobAfterRow(c, "artifacts", "id", wtobPathSegment(c, 1))
	if err != nil {
		return nil, fmt.Errorf("WB-14a binds the refused restore's document: %w", err)
	}
	return wtobNormalJSON(map[string]any{"code": "RESTORE_NOT_AVAILABLE", "error": fmt.Sprintf(
		"artifact %s (%s) is not restored: this Dispatch does not restore documents yet", wtobFxText(artifact["slug"]), wtobFxText(artifact["name"]))})
}

// ---- WB-5 (amended): a B-created replay of a session's reply in a direct thread ----

// wtobDirectReplyReplay is whether want, the audience a B-created replay's fixture gives as the
// first write stored it, is the one list v3 admits on a replay of a session's reply in a direct
// thread: exactly the person-inbox item WB-1's read (2) predicts from the case's direct root
// (wtobRootAuthor), beside the first write's event ids. B names the stored write's recipients again
// on the replay, so its read (2) names that person too.
func wtobDirectReplyReplay(c *identifierWToBCase, want expectedWriteRecipients) bool {
	person := wtobRootAuthor(c.Fixture.DirectRoot)
	return person != "" && want.Known && len(want.EventIDs) > 0 && len(want.Items) == 1 && wtobPersonItem(want.Items[0]) && want.Items[0].ID == person
}

// ---- WB-5 (amended): a B-created replay of a session's reply in an issue thread ----

// wtobIssueReplyReplay is whether want, the audience a B-created replay's fixture gives as the first
// write stored it, is the one list v3 admits on a replay of a session's reply in an issue's thread:
// exactly the person who posted the root on the issue (identifierWToBFixture.IssueRoot) in her
// Inbox, beside the first write's one event. B's replay re-runs writeRecipients over the stored
// event (replayStoredAnswer, api/request_keys.go:1528-1535; refreshWriteRecipients and
// replayedWriteRecipients, api/write_recipients.go:526,549 at B), whose read (1) of
// addHumanWriteRecipients names the person whose user_threads row the reply moved
// (api/write_recipients.go:618-664), the root's author.
func wtobIssueReplyReplay(c *identifierWToBCase, want expectedWriteRecipients) bool {
	root := c.Fixture.IssueRoot
	return root != nil && root.Author != "" && want.Known && len(want.EventIDs) == 1 && len(want.Items) == 1 &&
		wtobPersonItem(want.Items[0]) && want.Items[0].ID == root.Author
}

// wtobIssueReplySubjects is the owner subjects of the event a reply to root appends, which B's replay
// reads the interests of (api/write_recipients.go:265-295 at B): the issue's key-only subject and
// its project-keyed one, WB-10a's two forms.
func wtobIssueReplySubjects(root identifierWToBIssueRoot) []string {
	return []string{
		wtobFxIssueSubjectPrefix + root.Issue + "." + root.Event,
		wtobFxIssueSubjectPrefix + root.Project + "." + root.Issue + "." + root.Event,
	}
}

// wtobIssueReplyReads takes out of B's side the replay's two interest reads of the stored event's
// owner subjects (wtobIssueReplySubjects), each with one listener_requests; B reading another
// number of them is an error naming WB-5.
func wtobIssueReplyReads(c *identifierWToBCase, out *identifierWToBRules) error {
	_, b, ok := wtobFxObserved(c)
	if !ok {
		return errors.New("WB-5: the replay of a reply in an issue thread needs both sides' request effects for its interest reads")
	}
	subjects := wtobIssueReplySubjects(*c.Fixture.IssueRoot)
	takeOut, _ := wtobInterestReads("WB-5", "interests-read", b, subjects)
	if len(takeOut.Calls) != len(subjects) {
		return fmt.Errorf("WB-5: B's replay read the interests of %d of the stored event's owner subjects %q", len(takeOut.Calls), subjects)
	}
	out.TakeOuts = append(out.TakeOuts, takeOut)
	return nil
}

// ---- WB-9d: the agreements read answers where W had no route ----

var wtobWB9dPatterns = []string{"/api/v1/me/agreements"}

// wtobWB9dEmptyPage is the one page census 21 recorded B answer the agreements read with: no agree
// mark of the caller, and a request that names neither limit nor offset (listMyAgreements,
// api/answer_agreements.go:312 at B ccd91893). A page with rows is a gap.
const wtobWB9dEmptyPage = `{"rows":[],"total":0,"limit":50,"offset":0}`

// wtobWB9dAnswer permits B's answers of GET and HEAD /api/v1/me/agreements where W's router
// answered 404: the empty page, or the session parameter's 403 (internal/dispatch/api/server.go:3011-3012 at B),
// with B's Vary lines, and for a broker token the request's own DPoP proof and introspection, as
// WB-9c takes them out of WB-9a's reads.
func wtobWB9dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobReadAnswersOf(c, wtobWB9dPatterns...)
	if !ok {
		return nil
	}
	var want any
	var err error
	switch b.Status {
	case http.StatusOK:
		query, parseErr := url.ParseQuery(c.Request.RawQuery)
		if parseErr != nil {
			return fmt.Errorf("WB-9d: %w", parseErr)
		}
		if query.Has("limit") || query.Has("offset") {
			return nil
		}
		want, err = decodeStrictJSON([]byte(wtobWB9dEmptyPage))
	case http.StatusForbidden:
		want, err = wtobNormalJSON(map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobSessionParamText})
	default:
		return nil
	}
	if err != nil {
		return fmt.Errorf("WB-9d: %w", err)
	}
	rule := wtobRule("WB-9d")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: w.Status, RightStatus: b.Status}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		if !jsonEqualExact(right, want) {
			return nil, nil, false, fmt.Errorf("WB-9d requires B's answer to be %s", wtobFxShownJSON(want))
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-9d"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-9d", "Vary", nil, wtobVaryLines)
	out.Answer = append(out.Answer, rule)
	if _, delta, observed := wtobFxObserved(c); observed && c.Request.Credential == credBrokerPerson {
		return wtobFxBrokerProof("WB-9d", c, delta, out)
	}
	return nil
}

func wtobWB9dObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobFxShownJSON is v as JSON text, for a rule's failure.
func wtobFxShownJSON(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(text)
}

// ---- WB-12e: B records a person token's removal of its own session's subscription as that session ----

// wtobWB12eTypes are the events a subscriber removal appends, each once: its request
// (unsubscribeSession, api/subscribers.go:666 at B, :426 at W) and its completion
// (completeSubscriptionRemoval, :575 at B, :335 at W).
var wtobWB12eTypes = []string{"subscription.remove_requested", "subscription.removed"}

// wtobWB12eAnswer permits a subscriber removal both builds perform for a personal token that holds
// the person scope and proves no session, whose body's actor is the path's session: W records the
// person (actingPerson, api/subscribers.go:188-189,197-198 and api/server.go:2373-2417 at W), B the
// session itself, which its own-session arm answers first (subscriptionRemover,
// api/subscribers.go:404-417, and bearerSessionActor, api/server.go:2420-2436 at B; 9bc7b53328,
// #6519). Each pair of subscription events holds WB-12e's actors (wtobWB12eActors), in its events
// row and in its envelope's payload copy. B's session actor does not notify (Broker.Notify,
// events/broker.go:661-671 at B, :566-577 at W), so B's outbox builds no author route, and only W's
// subscription.removed names and reaches the removed session's agent subject (addAuthorRoutes,
// outbox/publisher.go:1355,1884-1889 at B, :1303,1826-1831 at W): the rule takes that one subject out
// of W's published_destinations, before WB-10a's rule judges B's, and W's one copy on it out of W's
// publishes. B's envelope carries source_session for a session actor (envelope,
// outbox/publisher.go:2021-2022 at B, :1915-1916 at W), which must be the path's session. On an
// issue the events_issue_sessions trigger adds the row of the (issue, session) pair a session
// actor's event names, at the pair's first event's created_at
// (store/migrations/20261204124951_events_issue_sessions.up.sql:75-84,126-131 at B), which the rule
// takes out of B's side.
func wtobWB12eAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	session, ok := wtobWB12eSession(c)
	w, b, observed := wtobFxObserved(c)
	if !ok || !observed {
		return nil
	}
	pairs, err := wtobWB12ePairs(w, b)
	if err != nil || len(pairs) == 0 {
		return err
	}
	removed, ok := pairs["subscription.removed"]
	if !ok {
		return errors.New("WB-12e: neither window holds the removal's subscription.removed")
	}
	agent := "notifications.agent." + session
	copied, err := wtobWB12eAgentCopy(w, b, agent, wtobFxEventID(removed[0]))
	if err != nil {
		return err
	}
	takeOuts := []identifierWToBTakeOut{wtobFxTakeCalls("WB-12e", "W's copy on the removed session's agent subject", 0, "nats", []int{copied}, w, "nats_stream_head")}
	issued, err := wtobWB12eIssueSession(c, w, b, session, pairs)
	if err != nil {
		return err
	}
	if issued != "" {
		takeOuts = append(takeOuts, identifierWToBTakeOut{Entry: "WB-12e", Source: "B's issue_sessions row of the removing session", Side: 1, Table: "issue_sessions", Rows: []string{issued}})
	}
	out.TakeOuts = append(out.TakeOuts, takeOuts...)
	out.Paths = append(out.Paths,
		wtobFxPath("WB-12e", "table:events[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if !wtobWB12eSubscription(l) || !wtobWB12eSubscription(r) {
				return left, right, false, nil
			}
			if err := wtobWB12eActors(l, r, session); err != nil {
				return nil, nil, false, err
			}
			lOut, rOut := maps.Clone(l), maps.Clone(r)
			rPayload, _ := r["payload"].(map[string]any)
			lPayload, _ := l["payload"].(map[string]any)
			rPayload = maps.Clone(rPayload)
			rPayload["by"] = lPayload["by"]
			rOut["actor"], rOut["notify"], rOut["payload"] = l["actor"], l["notify"], rPayload
			if l["type"] != "subscription.removed" {
				return lOut, rOut, false, nil
			}
			lDests, _ := wtobFxStrings(l["published_destinations"])
			rDests, _ := wtobFxStrings(r["published_destinations"])
			if slices.Contains(rDests, agent) || len(slices.DeleteFunc(slices.Clone(lDests), func(s string) bool { return s != agent })) != 1 {
				return nil, nil, false, errors.New("WB-12e requires W's subscription.removed to name the removed session's agent subject once and B's not to name it")
			}
			kept := make([]any, 0, len(lDests)-1)
			for _, dest := range lDests {
				if dest != agent {
					kept = append(kept, dest)
				}
			}
			lOut["published_destinations"] = kept
			return lOut, rOut, false, nil
		}),
		wtobFxPath("WB-12e", "effect:nats-calls[*].data", func(left, right any) (any, any, bool, error) {
			lData, lok := wtobFxOpenData(left)
			rData, rok := wtobFxOpenData(right)
			if !lok || !rok {
				return left, right, false, nil
			}
			lEvent, lText, lok := lData.event()
			rEvent, rText, rok := rData.event()
			if !lok || !rok || !wtobWB12eSubscription(lEvent) || !wtobWB12eSubscription(rEvent) {
				return left, right, false, nil
			}
			if _, has := lData.env["source_session"]; has || rData.env["source_session"] != session {
				return nil, nil, false, errors.New("WB-12e requires B's envelope's source_session to be the path's session and W's to carry none")
			}
			if err := wtobWB12eActors(lEvent, rEvent, session); err != nil {
				return nil, nil, false, err
			}
			text, err := wtobWB12eAsW(lText, rText)
			if err != nil {
				return nil, nil, false, err
			}
			if err := rData.set("payload", string(text)); err != nil {
				return nil, nil, false, err
			}
			if err := rData.cut("source_session"); err != nil {
				return nil, nil, false, err
			}
			return left, rData.value(), false, nil
		}))
	return nil
}

func wtobWB12eObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB12eSession is the path's session of a removal WB-12e holds: a subscriber DELETE both builds
// answered 2xx, sent with a personal token whose body's actor is a session whose id, as sent, is the
// path's decoded session, as subscriptionRemover compares them (api/subscribers.go:416 at B). A
// browser's cookie takes actingPerson on B too, and a token without the person scope is WB-12b's.
func wtobWB12eSession(c *identifierWToBCase) (string, bool) {
	if !wtobOnRoutes(c, identifierWB12bRoutes) || c.Request.Credential != credPersonalPerson || !wtobFxSucceeded(c.W) || !wtobFxSucceeded(c.B) {
		return "", false
	}
	session, ok := wtobFxParam(c.Request, "session_id")
	kind, id, named := wtobBodyActor(c)
	return session, ok && named && kind == "session" && session != "" && id == session
}

func wtobWB12eSubscription(event map[string]any) bool {
	return slices.Contains(wtobWB12eTypes, wtobFxText(event["type"]))
}

// wtobWB12ePairs is, by type, the one subscription event's after image W's window added and the
// one B's added, W's first. A type both windows lack pairs nothing; a type one window holds
// twice, or only one window holds, is an error naming WB-12e.
func wtobWB12ePairs(w, b *identifierRequestEffectDelta) (map[string][2]map[string]any, error) {
	of := func(d *identifierRequestEffectDelta, kind string) []map[string]any {
		var found []map[string]any
		for _, row := range wtobFxAdded(d, "events") {
			if after := wtobFxImage(row, "after"); wtobFxText(after["type"]) == kind {
				found = append(found, after)
			}
		}
		return found
	}
	out := map[string][2]map[string]any{}
	for _, kind := range wtobWB12eTypes {
		wRows, bRows := of(w, kind), of(b, kind)
		switch {
		case len(wRows) == 0 && len(bRows) == 0:
		case len(wRows) != 1 || len(bRows) != 1:
			return nil, fmt.Errorf("WB-12e: W's window added %d %s rows and B's %d, where the removal appends one", len(wRows), kind, len(bRows))
		default:
			out[kind] = [2]map[string]any{wRows[0], bRows[0]}
		}
	}
	return out, nil
}

// wtobWB12eActors holds the two images of one subscription event, W's l and B's r, an events row's
// or an envelope's payload, to WB-12e's actors: W's exactly the person as actingPerson records a
// personal token's that names no session (api/server.go:2392-2417 at W), {kind: user, id: <login>,
// act: {token_id, token_name, scopes: [person]}, proven: true}, with notify true; B's exactly the
// path's session owned by W's login, with no act and no proven mark, with notify false; and on each
// side the payload's by that side's actor, as a removal that requested itself records it
// (subscriptionRemovedPayload, api/subscribers.go:668 at B, :428 at W).
func wtobWB12eActors(l, r map[string]any, session string) error {
	lActor, _ := l["actor"].(map[string]any)
	rActor, _ := r["actor"].(map[string]any)
	login, _ := lActor["id"].(string)
	act, _ := lActor["act"].(map[string]any)
	token, _ := act["token_id"].(string)
	name, _ := act["token_name"].(string)
	scopes, _ := wtobFxStrings(act["scopes"])
	if len(lActor) != 4 || lActor["kind"] != "user" || lActor["proven"] != true || login == "" ||
		len(act) != 3 || token == "" || name == "" || !slices.Equal(scopes, []string{"person"}) || l["notify"] != true {
		return errors.New("WB-12e requires W's subscription event to record exactly the person as actingPerson records a personal token's that names no session, with notify true")
	}
	if len(rActor) != 3 || rActor["kind"] != "session" || rActor["id"] != session || rActor["owner"] != login || r["notify"] != false {
		return errors.New("WB-12e requires B's subscription event's actor to be exactly the path's session owned by W's person, with notify false")
	}
	for side, image := range []map[string]any{l, r} {
		payload, _ := image["payload"].(map[string]any)
		if !jsonEqualExact(payload["by"], image["actor"]) {
			return fmt.Errorf("WB-12e requires %s's payload.by to be its own actor", []string{"W", "B"}[side])
		}
	}
	return nil
}

// wtobWB12eAsW is rText, B's envelope payload text of a subscription event, with W's bytes of its
// actor, its notify and its payload's by from lText, every other byte as B wrote it.
func wtobWB12eAsW(lText, rText []byte) ([]byte, error) {
	text := rText
	for _, member := range []string{"actor", "notify"} {
		value, err := wtobFxMemberBytes(lText, member)
		if err == nil {
			text, err = wtobFxSetMemberBytes(text, member, value)
		}
		if err != nil {
			return nil, err
		}
	}
	lPayload, err := wtobFxMemberBytes(lText, "payload")
	if err != nil {
		return nil, err
	}
	by, err := wtobFxMemberBytes(lPayload, "by")
	if err != nil {
		return nil, err
	}
	rPayload, err := wtobFxMemberBytes(text, "payload")
	if err != nil {
		return nil, err
	}
	if rPayload, err = wtobFxSetMemberBytes(rPayload, "by", by); err != nil {
		return nil, err
	}
	return wtobFxSetMemberBytes(text, "payload", rPayload)
}

// wtobWB12eAgentCopy is the index of W's one publish on agent, the removed session's agent
// subject, which must be W's copy of its subscription.removed, event, beside that event's owner
// publish, as WB-10a holds B's project-keyed copy (wtobFxCopyOf). B's publishes hold none on agent.
func wtobWB12eAgentCopy(w, b *identifierRequestEffectDelta, agent, event string) (int, error) {
	on := func(d *identifierRequestEffectDelta) []int {
		var found []int
		for i, call := range d.Calls["nats"] {
			if call["subject"] == agent {
				found = append(found, i)
			}
		}
		return found
	}
	copies := on(w)
	if n := len(on(b)); n > 0 {
		return 0, fmt.Errorf("WB-12e: B published %d copies on the removed session's agent subject, where it publishes none", n)
	}
	if len(copies) != 1 {
		return 0, fmt.Errorf("WB-12e: W published %d copies on the removed session's agent subject, where the entry takes one", len(copies))
	}
	copied := w.Calls["nats"][copies[0]]
	owner := slices.IndexFunc(w.Calls["nats"], func(call map[string]any) bool { return call["subject"] != agent && wtobFxCallEvent(call) == event })
	if wtobFxCallEvent(copied) != event || owner < 0 {
		return 0, fmt.Errorf("WB-12e: W's copy on the removed session's agent subject is not its subscription.removed %s beside that event's owner publish", event)
	}
	if err := wtobFxCopyOf("W's copy on the agent subject", "its owner publish", w.Calls["nats"][owner], copied, "dispatch-"+event, agent); err != nil {
		return 0, fmt.Errorf("WB-12e: %w", err)
	}
	return copies[0], nil
}

// wtobWB12eIssueSession is the key of the issue_sessions row B's window added for the removal on
// an issue route, the route's issue and the path's session at B's subscription.remove_requested's
// created_at, and "" where B's window changed no issue_sessions row, as where the pair's row held
// an earlier first_at; W's window changes none. Any other row is an error naming WB-12e.
func wtobWB12eIssueSession(c *identifierWToBCase, w, b *identifierRequestEffectDelta, session string, pairs map[string][2]map[string]any) (string, error) {
	if n := len(w.Tables["issue_sessions"]); n > 0 {
		return "", fmt.Errorf("WB-12e: W's window changed %d issue_sessions rows, where W's person actor names no session", n)
	}
	rows := b.Tables["issue_sessions"]
	if len(rows) == 0 {
		return "", nil
	}
	issue, onIssue := wtobFxParam(c.Request, "key")
	requested, ok := pairs["subscription.remove_requested"]
	if !onIssue || !ok || len(rows) != 1 || wtobFxOperation(rows[0]) != "added" {
		return "", fmt.Errorf("WB-12e: B's window changed %d issue_sessions rows, where the removal on an issue adds its one", len(rows))
	}
	after := wtobFxImage(rows[0], "after")
	firstAt, firstOK := wtobFxTime(after["first_at"])
	createdAt, createdOK := wtobFxTime(requested[1]["created_at"])
	if len(after) != 3 || after["issue_key"] != issue || after["session_id"] != session || !firstOK || !createdOK || !firstAt.Equal(createdAt) {
		return "", errors.New("WB-12e requires B's issue_sessions row to be exactly the route's issue and the path's session at its subscription.remove_requested's created_at")
	}
	return rows[0].Key, nil
}

// ---- WB-24: B's GitHub App requests carry go-github's headers and name-ordered page queries ----

// WB-24's header values on each side: the approved entry's values, never read from B's module
// graph, so another go-github release needs its own entry.
const (
	wtobWB24AgentW     = "Go-http-client/1.1"
	wtobWB24AgentB     = "go-github/v93.0.0"
	wtobWB24APIVersion = "2022-11-28"
)

// wtobWB24Answer permits, on each GitHub call of a window whose B calls carry go-github's
// User-Agent where W's carry net/http's (githubapp/rest.go:178-180 at B, githubapp/client.go:1686
// at W), the two headers B's client adds, and B's page queries written as W's members in name
// order (url.Values.Encode, githubapp/pages.go:59-80 at B; client.go:828,964 and
// delivery/github_runs.go:265,400 at W); and the same queries in the request URIs B's errors print,
// at each place of the answer WB-36 names (wtobFxURIsInNameOrder).
func wtobWB24Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	wtobWB36TextPaths("WB-24", c, out, wtobWB24URINames, wtobFxURIsInNameOrder)
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	agent := func(want string) func(map[string]any) bool {
		return func(call map[string]any) bool {
			values, _ := wtobFxHeader(call, "User-Agent")
			return slices.Equal(values, []string{want})
		}
	}
	if !slices.ContainsFunc(b.Calls["github"], agent(wtobWB24AgentB)) || !slices.ContainsFunc(w.Calls["github"], agent(wtobWB24AgentW)) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-24", "effect:github-calls[*].headers", wtobFxGitHubHeaders))
	if slices.ContainsFunc(b.Calls["github"], func(call map[string]any) bool {
		query, _ := identifierEffectBytes(call["raw_query"])
		return len(query) > 0
	}) {
		out.Paths = append(out.Paths,
			wtobFxPath("WB-24", "effect:github-calls[*].raw_query", wtobFxQueryInNameOrder(false)),
			wtobFxPath("WB-24", "effect:github-calls[*].request_uri", wtobFxQueryInNameOrder(true)))
	}
	return nil
}

// wtobWB24Observation permits the same two headers and name-ordered query on each row of an R4
// observation's github_wire table, the GitHub stand-in's record of the requests it received, where
// B's rows carry go-github's User-Agent and W's net/http's: at a row's headers, and at its target,
// the request URI the stand-in received. The rows pair by keys that write each query's members in
// name order (r4NativeWireKeyTarget), so the target holds the order compared.
func wtobWB24Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	wtobWB36ObservationTextPaths("WB-24", c, out, wtobWB24URINames, wtobFxURIsInNameOrder)
	agent := func(want string) func(r4TableRow) bool {
		return func(row r4TableRow) bool {
			headers, _ := row.Columns["headers"].(map[string]any)
			values, _ := wtobFxStrings(headers["User-Agent"])
			return slices.Equal(values, []string{want})
		}
	}
	for _, name := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		if name != "github_wire" && !strings.HasSuffix(name, "|github_wire") {
			continue
		}
		if !slices.ContainsFunc(c.B.Tables[name], agent(wtobWB24AgentB)) || !slices.ContainsFunc(c.W.Tables[name], agent(wtobWB24AgentW)) {
			continue
		}
		out.Paths = append(out.Paths,
			wtobFxPath("WB-24", "table:"+name+"[*].headers", wtobFxGitHubHeaders),
			wtobFxPath("WB-24", "table:"+name+"[*].target", wtobFxTargetInNameOrder))
	}
	return nil
}

// wtobFxTargetInNameOrder is wtobFxQueryInNameOrder's request URI rule for a URI held as text.
func wtobFxTargetInNameOrder(left, right any) (any, any, bool, error) {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return left, right, false, nil
	}
	lOut, rOut, unwrapped, err := wtobFxQueryInNameOrder(true)([]byte(l), []byte(r))
	if err != nil {
		return nil, nil, false, err
	}
	lb, _ := identifierEffectBytes(lOut)
	rb, _ := identifierEffectBytes(rOut)
	return string(lb), string(rb), unwrapped, nil
}

// wtobWB24URI is a request URI as an error text prints it, from its scheme to the first space or
// quote after it; a colon that ends it is the text's own (wtobWB24URIs).
var wtobWB24URI = regexp.MustCompile(`https?://[^\s"]+`)

// wtobWB24URIs is where each request URI text prints stands, start and end.
func wtobWB24URIs(text string) [][2]int {
	var out [][2]int
	for _, at := range wtobWB24URI.FindAllStringIndex(text, -1) {
		end := at[1]
		if text[end-1] == ':' {
			end--
		}
		out = append(out, [2]int{at[0], end})
	}
	return out
}

// wtobWB24URINames reports whether text prints a request URI that holds a query, on either side.
func wtobWB24URINames(text string, _ int) bool {
	return slices.ContainsFunc(wtobWB24URIs(text), func(at [2]int) bool { return strings.Contains(text[at[0]:at[1]], "?") })
}

// wtobFxURIsInNameOrder permits the request URIs an error text prints in B's words with B's query
// members in name order. Each build words a failed request as its method and request URI before
// the failure: a 408, a 5xx, a 401 or a limit GitHub answered as a failedAnswer, which the request's
// read attempt notes as its cause (failedAnswer.Error, githubapp/client.go:1759-1764 at B and
// :1770-1775 at W; noted by B's REST transport, githubapp/rest.go:140-144,163-167, and by W's
// sendPartial, client.go:1819-1821, and requestVia's keepAnsweredLimit, :1500-1506,1514-1519), and
// a transport, read or size failure as the request's own error (githubapp/rest.go:431-447 at B,
// client.go:1700-1714 at W). B's transport notes an answer that is no limit where httpoutage.Is
// names its status, a 408, a 429 or a 5xx, or it is a 401 (rest.go:163, httpoutage/httpoutage.go:25
// at B); B's result then hands back every answer that is not a limit with no error (rest.go:415),
// and a limit as its RateLimitError where the call is not raw (:412-413), as the runs walk's calls
// are not (listActionsPages, githubapp/pages.go:350). B builds a page's URI with
// url.Values.Encode (pageTarget and walkPages, githubapp/pages.go:59-80 at B) where W writes
// created, per_page and page in that order (delivery/github_runs.go:265-266 at W). Where
// B's text prints as many URIs as W's, each URI of B's whose path is W's at the same place takes W's
// order with B's values (wtobFxTargetInNameOrder), and the window bindings and WB-36's words judge
// the rest of the text; a query twice, a member W does not send or another order fails, named.
func wtobFxURIsInNameOrder(left, right any) (any, any, bool, error) {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return left, right, false, nil
	}
	lURIs, rURIs := wtobWB24URIs(l), wtobWB24URIs(r)
	if len(lURIs) != len(rURIs) {
		return left, right, false, nil
	}
	var text strings.Builder
	last := 0
	for i, at := range rURIs {
		_, uri, _, err := wtobFxTargetInNameOrder(l[lURIs[i][0]:lURIs[i][1]], r[at[0]:at[1]])
		if err != nil {
			return nil, nil, false, err
		}
		text.WriteString(r[last:at[0]])
		text.WriteString(uri.(string))
		last = at[1]
	}
	text.WriteString(r[last:])
	return l, text.String(), false, nil
}

// wtobFxGitHubHeaders permits a call's headers that differ only as WB-24 states: User-Agent W
// Go-http-client/1.1 and B go-github/v93.0.0, and X-Github-Api-Version absent on W and
// 2022-11-28 on B. B's two headers take W's values, so every other header stays compared. Headers
// that already agree pass on.
func wtobFxGitHubHeaders(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	lAgent, _ := wtobFxStrings(l["User-Agent"])
	rAgent, _ := wtobFxStrings(r["User-Agent"])
	_, lVersion := l["X-Github-Api-Version"]
	rVersion, rHas := wtobFxStrings(r["X-Github-Api-Version"])
	if _, present := r["X-Github-Api-Version"]; !present && !lVersion && slices.Equal(lAgent, rAgent) {
		return left, right, false, nil
	}
	if !slices.Equal(lAgent, []string{wtobWB24AgentW}) || !slices.Equal(rAgent, []string{wtobWB24AgentB}) || lVersion || !rHas || !slices.Equal(rVersion, []string{wtobWB24APIVersion}) {
		return nil, nil, false, fmt.Errorf("the call's User-Agent is %q on W and %q on B and its X-Github-Api-Version %q on B, where the entry permits %q, %q and %q",
			lAgent, rAgent, rVersion, wtobWB24AgentW, wtobWB24AgentB, wtobWB24APIVersion)
	}
	o := maps.Clone(r)
	o["User-Agent"] = l["User-Agent"]
	delete(o, "X-Github-Api-Version")
	return left, o, false, nil
}

// wtobFxQueryInNameOrder permits a call's query bytes (a request URI's part after its "?" where
// uri holds) whose members are W's members, each once, written in ascending order of name, where
// W's order is another: B's members are put in W's order with B's own values, so the bindings that
// follow (a runs listing's created range, a reconcile pass's window) and the raw comparison judge
// every value as before. Bytes that already agree pass on.
func wtobFxQueryInNameOrder(uri bool) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		lb, lok := identifierEffectBytes(left)
		rb, rok := identifierEffectBytes(right)
		if !lok || !rok || bytes.Equal(lb, rb) {
			return left, right, false, nil
		}
		lPath, lQuery := "", string(lb)
		rPath, rQuery := "", string(rb)
		if uri {
			var lHas, rHas bool
			lPath, lQuery, lHas = strings.Cut(string(lb), "?")
			rPath, rQuery, rHas = strings.Cut(string(rb), "?")
			if !lHas || !rHas {
				return left, right, false, nil
			}
		}
		name := func(member string) string {
			n, _, _ := strings.Cut(member, "=")
			return n
		}
		lMembers, rMembers := strings.Split(lQuery, "&"), strings.Split(rQuery, "&")
		lNames, rNames := make([]string, len(lMembers)), make([]string, len(rMembers))
		for i, m := range lMembers {
			lNames[i] = name(m)
		}
		byName := map[string]string{}
		for i, m := range rMembers {
			rNames[i] = name(m)
			byName[rNames[i]] = m
		}
		sortedNames := slices.Sorted(slices.Values(lNames))
		switch {
		case slices.Equal(lNames, rNames):
			return left, right, false, nil
		case len(byName) != len(rMembers) || len(slices.Compact(slices.Clone(sortedNames))) != len(lNames):
			return nil, nil, false, fmt.Errorf("a query names one member twice, which the entry does not permit")
		case !slices.Equal(rNames, sortedNames):
			return nil, nil, false, fmt.Errorf("B's query members %q are not W's members %q in ascending order of name", rNames, lNames)
		}
		ordered := make([]string, len(lNames))
		for i, n := range lNames {
			ordered[i] = byName[n]
		}
		text := strings.Join(ordered, "&")
		if uri {
			if lPath != rPath {
				return left, right, false, nil
			}
			text = rPath + "?" + text
		}
		if _, raw := right.(identifierRawJSONBytes); raw {
			return left, identifierRawJSONBytes(text), false, nil
		}
		return left, []byte(text), false, nil
	}
}

// ---- WB-25: B's access line counts the request's GitHub calls ----

// wtobWB25Observation takes out the github_calls attribute B's access line appends after
// roster_wait_ms (accesslog/accesslog.go:1084,1239 at B; the line ends at roster_wait_ms at W,
// :828) from each access line of every log stream whose W line, at the same place, lacks it. B's
// value must be 0, the only value census 21 recorded on a compared line.
func wtobWB25Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if len(w) != len(b) {
			continue
		}
		var lines []int
		for i := range b {
			value, bHas := b[i].Attrs["github_calls"]
			_, wHas := w[i].Attrs["github_calls"]
			if !bHas || wHas || !wtobFxLine(b[i], "INFO", identifierAccessLogMessage) || !wtobFxLine(w[i], "INFO", identifierAccessLogMessage) {
				continue
			}
			if value != "0" {
				return fmt.Errorf("log:%s line %d: B's access line counts github_calls=%v, where the entry permits only 0", stream, i, value)
			}
			lines = append(lines, i)
		}
		if len(lines) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-25", Source: "the access line's count of the request's GitHub calls", Side: 1,
				Stream: stream, Lines: lines, Attrs: []string{"github_calls"}})
		}
	}
	return nil
}

func wtobWB25Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// ---- WB-26: architecture sources record their last successful sync ----

// wtobFxSucceededAt permits B's architecture_sources.succeeded_at beside an image of W's that
// lacks it: null, or exactly the same image's last_sync_at, which a successful sync writes in the
// statement that writes succeeded_at (architecture/importer.go:454,788 at B).
func wtobFxSucceededAt(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	v, has := r["succeeded_at"]
	if _, wHas := l["succeeded_at"]; !has || wHas {
		return left, right, false, nil
	}
	if v != nil && !jsonEqualExact(v, r["last_sync_at"]) {
		return nil, nil, false, fmt.Errorf("B's succeeded_at %v is neither null nor the image's last_sync_at %v", v, r["last_sync_at"])
	}
	o := maps.Clone(r)
	delete(o, "succeeded_at")
	return left, o, false, nil
}

// wtobFxStampsSucceededAt reports whether some image of rows (before where image is "before")
// carries succeeded_at.
func wtobFxStampsSucceededAt(rows []r4TableRow, image string) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		values := row.Columns
		if image != "" {
			values = wtobFxImage(row, image)
		}
		_, has := values["succeeded_at"]
		return has
	})
}

func wtobWB26Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(w.Tables["architecture_sources"]) == 0 {
		return nil
	}
	for _, image := range []string{"before", "after"} {
		if wtobFxStampsSucceededAt(b.Tables["architecture_sources"], image) && !wtobFxStampsSucceededAt(w.Tables["architecture_sources"], image) {
			out.Paths = append(out.Paths, wtobFxPath("WB-26", "table:architecture_sources[*]."+image, wtobFxSucceededAt))
		}
	}
	return nil
}

func wtobWB26Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if len(c.W.Tables["architecture_sources"]) > 0 && wtobFxStampsSucceededAt(c.B.Tables["architecture_sources"], "") && !wtobFxStampsSucceededAt(c.W.Tables["architecture_sources"], "") {
		out.Paths = append(out.Paths, wtobFxPath("WB-26", "table:architecture_sources[*]", wtobFxSucceededAt))
	}
	return nil
}

// ---- WB-27: projects B creates after its delivery-rank cutover store one board order ----

// wtobWB27RankOrder is the rank order B's project_rank_orders column defaults to once its startup
// agreement has made the delivery-rank cutover (api/delivery_rank_cutover.go:144 at B), where W's
// column has no default and its create stores null (api/projects.go:220-222 at W, :224 at B).
const wtobWB27RankOrder = "one_board_order"

// wtobFxRankSide is what one side's rows say of each project's delivery rank: its windows' deltas,
// in the order of their windows, and its rows after them (identifierWToBCase.LeftAfter,
// identifierWToBObservationAfter), which hold delivery_rank_project_revisions, project_rank_orders
// and projects (identifierWToBAfterTables) where the capture read them.
type wtobFxRankSide struct {
	// added is the revision of each delivery_rank_project_revisions row a window added, written
	// each project whose row a window added, changed or deleted, and standing each project's
	// revision after the windows.
	added    map[string]int64
	written  map[string]bool
	standing map[string]int64
	// settings is each project's delivery-rank setting as W's reads serve it, its
	// project_rank_orders rank_order or priority_first where that is null
	// (coalesce(rank_setting.rank_order, 'priority_first'), deliveryrank.SettingColumn,
	// deliveryrank/rank.go:29 at W): the row a window wrote, else the row after the windows.
	// settingsRead is whether the rows after them hold the table, where a project with no row
	// reads priority_first.
	settings     map[string]string
	settingsRead bool
	// created is each project whose projects row a window added, and lastSeq each project's
	// last_seq before the first window that changed its row, else after the windows.
	created map[string]bool
	lastSeq map[string]int64
}

func wtobFxRankSideOf(after map[string]identifierSnapshotTable, deltas ...*identifierRequestEffectDelta) wtobFxRankSide {
	s := wtobFxRankSide{added: map[string]int64{}, written: map[string]bool{}, standing: map[string]int64{},
		settings: map[string]string{}, created: map[string]bool{}, lastSeq: map[string]int64{}}
	setting := func(v any) string {
		if order := wtobFxText(v); order != "" {
			return order
		}
		return "priority_first"
	}
	deltas = slices.DeleteFunc(slices.Clone(deltas), func(d *identifierRequestEffectDelta) bool { return d == nil })
	slices.SortStableFunc(deltas, func(a, b *identifierRequestEffectDelta) int { return a.Window.Start.Compare(b.Window.Start) })
	for _, d := range deltas {
		for _, row := range d.Tables["delivery_rank_project_revisions"] {
			image := wtobFxRowImage(row)
			key := wtobFxText(image["project_key"])
			s.written[key] = true
			if wtobFxOperation(row) == "added" {
				s.added[key], _ = wtobFxInt(image["revision"])
			}
		}
		for _, row := range d.Tables["project_rank_orders"] {
			if image := wtobFxImage(row, "after"); image != nil {
				s.settings[wtobFxText(image["project_key"])] = setting(image["rank_order"])
			}
		}
		for _, row := range d.Tables["projects"] {
			key := wtobFxText(wtobFxRowImage(row)["key"])
			if wtobFxOperation(row) == "added" {
				s.created[key] = true
			}
			if before := wtobFxImage(row, "before"); before != nil {
				if _, seen := s.lastSeq[key]; !seen {
					s.lastSeq[key], _ = wtobFxInt(before["last_seq"])
				}
			}
		}
	}
	rows := func(table string) []map[string]any {
		var out []map[string]any
		for _, row := range after[table].Rows {
			image := map[string]any{}
			for column, raw := range row {
				decoder := json.NewDecoder(bytes.NewReader(raw))
				decoder.UseNumber()
				var v any
				if decoder.Decode(&v) == nil {
					image[column] = v
				}
			}
			out = append(out, image)
		}
		return out
	}
	for _, image := range rows("delivery_rank_project_revisions") {
		s.standing[wtobFxText(image["project_key"])], _ = wtobFxInt(image["revision"])
	}
	_, s.settingsRead = after["project_rank_orders"]
	for _, image := range rows("project_rank_orders") {
		if key := wtobFxText(image["project_key"]); s.settings[key] == "" {
			s.settings[key] = setting(image["rank_order"])
		}
	}
	for _, image := range rows("projects") {
		if key := wtobFxText(image["key"]); key != "" {
			if _, seen := s.lastSeq[key]; !seen {
				s.lastSeq[key], _ = wtobFxInt(image["last_seq"])
			}
		}
	}
	return s
}

// setting is the delivery-rank setting the side's rows store for project, and whether they hold
// it: a project with no row reads priority_first where the side read the table.
func (s wtobFxRankSide) setting(project string) (string, bool) {
	if order, ok := s.settings[project]; ok {
		return order, true
	}
	return "priority_first", s.settingsRead
}

// wtobFxProjectOf is the project key an event's payload or an answer's project object carries.
func wtobFxProjectOf(event, object map[string]any) string {
	if event != nil {
		payload, _ := event["payload"].(map[string]any)
		return wtobFxText(payload["key"])
	}
	return wtobFxText(object["key"])
}

// wtobWB27Answer permits, for each project whose project_rank_orders row the window added on both
// sides, W's null against B's one_board_order, and takes out B's delivery_rank_project_revisions
// rows, a table W's schema lacks, each the revision 1 the trigger of migration 20261212070554
// writes for such a project, with no other column. WB-17 binds the project.created's
// rank_revision 1 to that row.
func wtobWB27Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	created := map[string]bool{}
	for _, row := range wtobFxAdded(b, "project_rank_orders") {
		after := wtobFxImage(row, "after")
		if after["rank_order"] != wtobWB27RankOrder {
			continue
		}
		key := wtobFxText(after["project_key"])
		if !slices.ContainsFunc(wtobFxAdded(w, "project_rank_orders"), func(wRow r4TableRow) bool {
			wAfter := wtobFxImage(wRow, "after")
			v, has := wAfter["rank_order"]
			return wRow.Key == row.Key && wtobFxText(wAfter["project_key"]) == key && has && v == nil
		}) {
			continue
		}
		created[key] = true
		out.Paths = append(out.Paths, wtobFxPath("WB-27", "table:project_rank_orders["+row.Key+"].after.rank_order", func(left, right any) (any, any, bool, error) {
			if left != nil || right != wtobWB27RankOrder {
				return nil, nil, false, fmt.Errorf("rank_order is %v on W and %v on B, where the entry permits null and %s", left, right, wtobWB27RankOrder)
			}
			return nil, nil, true, nil
		}))
	}
	rows, present := b.Tables["delivery_rank_project_revisions"]
	if _, wHas := w.Tables["delivery_rank_project_revisions"]; !present || wHas {
		return nil
	}
	for _, row := range rows {
		after := wtobFxImage(row, "after")
		revision, _ := wtobFxInt(after["revision"])
		if wtobFxOperation(row) != "added" || len(after) != 2 || revision != 1 || !created[wtobFxText(after["project_key"])] {
			return fmt.Errorf("B's delivery_rank_project_revisions row %s is not the revision 1 of a project the window created with %s", row.Key, wtobWB27RankOrder)
		}
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-27", Source: "the revision row of a project B created with one board order", Side: 1,
		Table: "delivery_rank_project_revisions", WholeTable: true})
	return nil
}

func wtobWB27Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-29: B's listener wakes a session whose consumer did not take a held copy ----

// identifierHeldWakeLog is the call log a capture keeps the publishes its gap stored in: the
// stretch after its closing snapshot in which it waits for the wakes its window's held copies owe
// (finishInventoryEffectCapture), so no such wake lands in the compared window.
const identifierHeldWakeLog = "held-wake"

// wtobWB29Answer takes out each wake B's listener stored in a capture's gap where W's gap stored
// none: B holds a copy on a session's agent subject that the session's own consumer is left to
// take for consumerCopyHold, 9 s, and where the consumer did not take it stores the session's
// agent_message wake under legion.wake.agent.<session>.<the copy's dedupe key>
// (cmd/listener/consumer_hold.go:58,168-206 and wake.go:520-522 at B, commit 0c6ef61954, #9775);
// W acknowledges such a copy at once, with no wake. Each wake must name a copy B's window sent on
// that session's agent subject, once, with WB-15's keyed ids.
func wtobWB29Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(b.Calls[identifierHeldWakeLog]) == 0 || len(w.Calls[identifierHeldWakeLog]) != 0 {
		return nil
	}
	copies := map[string]bool{}
	for _, call := range b.Calls["nats"] {
		subject, _ := call["subject"].(string)
		rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
		env := identifierPublishEnvelope(call)
		key := wtobFxText(env["dedupe_key"])
		// B acknowledges an envoy receipt at once, as W does every such copy, so it owes no wake
		// (envoyReceipt, cmd/listener/consumer_hold.go:170-172,244-246 at B ccd91893).
		receipt := wtobFxText(env["source"]) == "envoy" && strings.HasPrefix(key, "envoy.receipt.")
		if agent && key != "" && !receipt {
			copies["legion.wake.agent."+rest[strings.LastIndex(rest, ".")+1:]+"."+key] = true
		}
	}
	seen := map[string]bool{}
	calls := make([]int, 0, len(b.Calls[identifierHeldWakeLog]))
	for i, call := range b.Calls[identifierHeldWakeLog] {
		env := identifierPublishEnvelope(call)
		key := wtobFxText(env["dedupe_key"])
		report := wtobFxWakeReport(env)
		msgID, _ := wtobFxHeader(call, "Nats-Msg-Id")
		switch {
		case !wtobFxWake(call) || report["kind"] != identifierAgentWakeKind:
			return fmt.Errorf("B's gap stored a call that is no agent wake report")
		case !copies[key] || !strings.HasPrefix(key, "legion.wake.agent."+wtobFxText(report["session"])+"."):
			return fmt.Errorf("B's gap wake %s names no copy B's window sent on its session's agent subject", identifierRedactedKey(key))
		case seen[key]:
			return fmt.Errorf("B's gap stored the wake %s twice", identifierRedactedKey(key))
		case !slices.Equal(msgID, []string{key}) || env["event_id"] != identifierKeyedEventID(key) || env["source_event_id"] != env["event_id"]:
			return fmt.Errorf("B's gap wake %s does not carry its key's Nats-Msg-Id and keyed ids", identifierRedactedKey(key))
		}
		seen[key] = true
		calls = append(calls, i)
	}
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-29", "the wake of a copy B held for its session's consumer", 1, identifierHeldWakeLog, calls, b))
	return nil
}

func wtobWB29Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-33: a broadcast refuses a session id outside a session route's grammar ----

var identifierWB33Routes = []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}

// wtobWB33Tables are the tables W's broadcast wrote and B's refusal left alone, each in every
// pair census 21 recorded: the broadcast, its message with its blocks and delivery, their events,
// graph rows, search queue row and text tree.
var wtobWB33Tables = []string{"broadcasts", "events", "graph_nodes", "graph_tuples", "message_block_state", "message_blocks",
	"message_deliveries", "messages", "search_term_queue", "text_trees"}

// wtobWB33Refusal is B's answer to a broadcast that names id, a session id that keeps a CR or a
// line feed inside it once trimmed (1d29d6fc8e, #10868): BROADCAST_INPUT naming id, 158 bytes for
// the interior and lf forms' ids and 161 for the crlf form's, as census 21 recorded on both routes.
func wtobWB33Refusal(id string) []byte {
	text, err := json.Marshal(map[string]string{"code": "BROADCAST_INPUT",
		"error": fmt.Sprintf("session_ids holds %q, which is no session id Dispatch sends to: letters, digits, '-' and '_' only", id)})
	if err != nil {
		panic(err)
	}
	return append(text, '\n')
}

// wtobWB33RefusedID is the one session id of c's broadcast that keeps a CR or a line feed once
// trimmed, where each other id it names is, trimmed, empty or of letters, digits, '-' and '_'.
func wtobWB33RefusedID(c *identifierWToBCase) (string, bool) {
	var in struct {
		SessionIDs []string `json:"session_ids"`
	}
	if json.Unmarshal(c.Request.Body, &in) != nil {
		return "", false
	}
	const grammar = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	refused := ""
	for _, id := range in.SessionIDs {
		trimmed := strings.TrimSpace(id)
		switch {
		case strings.ContainsAny(trimmed, "\r\n") && refused == "":
			refused = trimmed
		case strings.Trim(trimmed, grammar) != "":
			return "", false
		}
	}
	return refused, refused != ""
}

// wtobWB33Answer permits B's refusal of a broadcast whose session_ids name one id that keeps a CR
// or a line feed inside it once trimmed, which W sends to its other sessions with that one
// excluded: W's 201, the broadcast its window added (wtobWB33Created), against B's exact 400
// BROADCAST_INPUT naming the id, each answer's own Content-Length, the request_keys row's status,
// response, commit and recovery point, and, taken out of W's window, every row W's broadcast added
// to wtobWB33Tables, the copy of its message its listener stored on each target session's agent
// subject, and its listener calls with its one send, where B's window holds none of them.
func wtobWB33Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPost, identifierWB33Routes...) || c.W.Status != http.StatusCreated || c.B.Status != http.StatusBadRequest {
		return nil
	}
	id, ok := wtobWB33RefusedID(c)
	if !ok {
		return nil
	}
	refusal := wtobWB33Refusal(id)
	rule := wtobRule("WB-33")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusCreated, RightStatus: http.StatusBadRequest}
	rule.WireCheck = func(_, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if !bytes.Equal(right.Body, refusal) {
			return fmt.Errorf("WB-33 requires B's exact %d-byte BROADCAST_INPUT refusal naming the %d-byte session id", len(refusal), len(id))
		}
		return nil
	}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		created, _ := left.(map[string]any)
		if err := wtobWB33Created(created, c.W.RequestEffects); err != nil {
			return nil, nil, false, err
		}
		if !jsonEqualExact(right, identifierDecodedBody(identifierObservedAnswer{Body: refusal})) {
			return nil, nil, false, fmt.Errorf("WB-33 requires B's exact BROADCAST_INPUT refusal")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-33"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Content-Length"] = wtobHeader("WB-33", "Content-Length", []string{strconv.Itoa(len(c.W.Body))}, []string{strconv.Itoa(len(refusal))})
	out.Answer = append(out.Answer, rule)
	takeOuts, err := wtobWB33TakeOuts(c)
	if err != nil {
		return fmt.Errorf("WB-33 take-out: %w", err)
	}
	out.TakeOuts = append(out.TakeOuts, takeOuts...)
	if key, _, _, ok := wtobKeyRows(c); ok {
		out.Paths = append(out.Paths, wtobWB33KeyRow(r4TableLocation("request_keys", key, "after").canonicalPath(), refusal))
	}
	return nil
}

// wtobWB33Created is why created, W's 201 body, is not the broadcast W's window added; nil where it
// is. At W 6cece6d2 the 201 (api/broadcasts.go:272) is the row the send inserted, one per send: of
// its members (broadcast, :87-95), author, body and delivery are the values inserted (:488-491) and
// id and created_at the insert's returning (:492-493), each the broadcasts column of its name
// (store/migrations/0050_broadcasts.up.sql:15-19). created_at is held as an instant, since the
// captured row and the answer spell one time apart.
func wtobWB33Created(created map[string]any, w *identifierRequestEffectDelta) error {
	var added []r4TableRow
	if w != nil {
		added = wtobFxAdded(w, "broadcasts")
	}
	if len(added) != 1 {
		return fmt.Errorf("WB-33 requires W's 201 to be the broadcast it created, the one broadcasts row its window added, where its window added %d", len(added))
	}
	row := wtobFxImage(added[0], "after")
	differs := func(member string, answered, stored any) error {
		return fmt.Errorf("WB-33 requires W's 201 to be the broadcast it created: its %s is %s, where the broadcasts row its window added holds %s",
			member, wtobFxShownJSON(answered), wtobFxShownJSON(stored))
	}
	if id := wtobFxText(created["id"]); id == "" || id != wtobFxText(row["id"]) {
		return differs("id", created["id"], row["id"])
	}
	for _, member := range []string{"author", "body", "delivery"} {
		if answered, stated := created[member]; stated && !jsonEqualExact(answered, row[member]) {
			return differs(member, answered, row[member])
		}
	}
	if answered, stated := created["created_at"]; stated {
		at, atOK := wtobFxTime(answered)
		stored, storedOK := wtobFxTime(row["created_at"])
		if !atOK || !storedOK || !at.Equal(stored) {
			return differs("created_at", answered, row["created_at"])
		}
	}
	return nil
}

// wtobWB33TakeOuts takes out of W's window what W's broadcast wrote and sent and B's refusal did
// not: each row it added to wtobWB33Tables, each of which it added one at least to, the copy of each
// message it added that its listener stored on the message's target session's agent subject, keyed
// agent.<session>.<message id>:<delivery>, and its listener calls, of which one is its message's
// send.
func wtobWB33TakeOuts(c *identifierWToBCase) ([]identifierWToBTakeOut, error) {
	w, b := c.W.RequestEffects, c.B.RequestEffects
	if !identifierRequestEffectsObserved(w) || !identifierRequestEffectsObserved(b) {
		return nil, nil
	}
	var out []identifierWToBTakeOut
	var in struct {
		Delivery string `json:"delivery"`
	}
	if err := json.Unmarshal(c.Request.Body, &in); err != nil {
		return nil, fmt.Errorf("read the broadcast's delivery: %w", err)
	}
	copies := map[string]bool{}
	for _, table := range wtobWB33Tables {
		if len(b.Tables[table]) != 0 {
			return nil, fmt.Errorf("B's refusal wrote %d %s rows", len(b.Tables[table]), table)
		}
		var rows []string
		for _, row := range w.Tables[table] {
			if row.Columns["operation"] != "added" {
				return nil, fmt.Errorf("W's broadcast %v a %s row it did not add", row.Columns["operation"], table)
			}
			rows = append(rows, row.Key)
			if after, _ := row.Columns["after"].(map[string]any); table == "messages" {
				if session, targeted := strings.CutPrefix(wtobFxText(after["target"]), "session:"); targeted {
					copies[contracts.AgentTopicPrefix+session+"\x00agent."+session+"."+wtobFxText(after["id"])+":"+in.Delivery] = true
				}
			}
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("W's broadcast added no %s row", table)
		}
		out = append(out, identifierWToBTakeOut{Entry: "WB-33", Source: "WB-33:broadcast-" + table, Side: 0, Table: table, Rows: rows})
	}
	if len(b.Calls["nats"]) != 0 || len(b.Calls["listener"]) != 0 {
		return nil, fmt.Errorf("B's refusal published %d notifications and made %d listener calls", len(b.Calls["nats"]), len(b.Calls["listener"]))
	}
	publishes := make([]int, 0, len(w.Calls["nats"]))
	for i, call := range w.Calls["nats"] {
		subject, _ := call["subject"].(string)
		copied := subject + "\x00" + wtobFxText(identifierPublishEnvelope(call)["dedupe_key"])
		if !copies[copied] {
			return nil, fmt.Errorf("W's notification %d is no copy of a message its broadcast added on its target's agent subject, or a second copy of one", i)
		}
		delete(copies, copied)
		publishes = append(publishes, i)
	}
	out = append(out, wtobFxTakeCalls("WB-33", "WB-33:broadcast-message-copies", 0, "nats", publishes, w, "nats_stream_head"))
	calls := make([]int, 0, len(w.Calls["listener"]))
	sends := int64(0)
	for i, call := range w.Calls["listener"] {
		calls = append(calls, i)
		if path, _ := call["path"].(string); call["method"] == http.MethodPost && strings.Contains(path, "/messages") {
			sends++
		}
	}
	if sends != 1 {
		return nil, fmt.Errorf("W's broadcast made %d listener sends, where its one message makes one", sends)
	}
	listener := wtobFxTakeCalls("WB-33", "WB-33:broadcast-listener-calls", 0, "listener", calls, w, "listener_requests")
	if _, counted := w.Probes["listener_sends"]; counted {
		if listener.Probes == nil {
			listener.Probes = map[string]int64{}
		}
		listener.Probes["listener_sends"] = sends
	}
	return append(out, listener), nil
}

// wtobWB33KeyRow is the request_keys row of the refused broadcast: W's 201 committed with its
// recovery point, B's refusal kept as refusal, not committed, with none.
func wtobWB33KeyRow(at string, refusal []byte) identifierWToBPathRule {
	rule := wtobRule("WB-33")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, wOK := left.(map[string]any)
		b, bOK := right.(map[string]any)
		if !wOK || !bOK {
			return nil, nil, false, fmt.Errorf("WB-33 requires both key rows")
		}
		wStatus, _ := w["status"].(json.Number)
		bStatus, _ := b["status"].(json.Number)
		bResponse, _ := b["response"].(map[string]any)
		bRaw, _ := identifierEffectBytes(bResponse["raw"])
		switch {
		case wStatus.String() != "201" || w["committed_at"] == nil || w["recovery"] == nil:
			return nil, nil, false, fmt.Errorf("WB-33 requires W's row to keep its 201, committed, with its recovery point")
		case bStatus.String() != "400" || b["committed_at"] != nil || b["recovery"] != nil || !bytes.Equal(bRaw, refusal):
			return nil, nil, false, fmt.Errorf("WB-33 requires B's row to keep its 400 refusal, not committed, with no recovery point")
		case !jsonEqualExact(bResponse["json"], identifierDecodedBody(identifierObservedAnswer{Body: refusal})):
			return nil, nil, false, fmt.Errorf("WB-33 requires B's stored response JSON to hold its refusal's code and error")
		}
		normal := maps.Clone(b)
		normal["status"], normal["response"], normal["committed_at"], normal["recovery"] = w["status"], w["response"], w["committed_at"], w["recovery"]
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-33"})
		return w, normal, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB33Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-34: B's projects carry no rank_order ----

// wtobFxProjectCreated reports whether event is a project.created, the one event type WB-35
// judges.
func wtobFxProjectCreated(event map[string]any) bool {
	return event != nil && wtobFxText(event["type"]) == "project.created"
}

// wtobFxProjectRankOrder is the rank_order W's serializations of a project carry and B's lack,
// since 889f903887 (#7693) took Project.RankOrder out of B's model (model/model.go:543 at W): the
// payload of every project.* event, in its events row and its notification's copy, and every
// project object of an answer, a stored one too. W's value must be the setting w's rows store for
// that project (wtobFxRankSide.setting); census 21 and the runs after it recorded priority_first,
// the setting of a project whose row stores null.
func wtobFxProjectRankOrder(w wtobFxRankSide) wtobFxStamped {
	return wtobFxStamped{
		entry: "WB-34", member: "rank_order", want: "the setting W's project_rank_orders row stores", holder: "W",
		judge: func(event, object map[string]any, v any) error {
			stored, ok := w.setting(wtobFxProjectOf(event, object))
			switch {
			case !ok:
				return fmt.Errorf("W's rank_order is %v, and W's rows hold no project_rank_orders setting of that project", v)
			case v != stored:
				return fmt.Errorf("W's rank_order is %v, where W's project_rank_orders row of that project stores %s", v, stored)
			}
			return nil
		},
		object: func(obj map[string]any) bool { _, project := obj["gated_steps"]; return project },
		event:  func(kind string) bool { return strings.HasPrefix(kind, "project.") },
	}
}

// wtobFxWindowDeltas is the request effects of each window an R4 observation holds.
func wtobFxWindowDeltas(obs r4Observation) []*identifierRequestEffectDelta {
	var out []*identifierRequestEffectDelta
	for _, name := range slices.Sorted(maps.Keys(obs.Answers)) {
		out = append(out, obs.Answers[name].RequestEffects)
	}
	return out
}

// wtobFxSwapped is paths judged on the two sides swapped, so a member only W's copy carries is
// judged as wtobFxStamped judges one only B's carries.
func wtobFxSwapped(paths []identifierWToBPathRule) []identifierWToBPathRule {
	out := make([]identifierWToBPathRule, 0, len(paths))
	for _, p := range paths {
		unwrap := p.Rule.UnwrapBody
		p.Rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			r, l, done, err := unwrap(right, left, cfg, res)
			return l, r, done, err
		}
		out = append(out, p)
	}
	return out
}

// wtobWB34Answer permits W's rank_order, where B's project of the same place lacks the member, in
// a project.* event's payload, its events row and its notification's copy, and in each project
// object of the answer, its paired GET and its stored answers.
func wtobWB34Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, _, _ := wtobFxObserved(c)
	swapped := *c
	swapped.W, swapped.B = c.B, c.W
	var rules identifierWToBRules
	err := wtobFxProjectRankOrder(wtobFxRankSideOf(c.LeftAfter, w)).answer(&swapped, &rules)
	out.Paths = append(out.Paths, wtobFxSwapped(rules.Paths)...)
	return err
}

// wtobWB34Observation permits the same at an R4 observation's own events rows.
func wtobWB34Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	swapped := *c
	swapped.W, swapped.B = c.B, c.W
	var rules identifierWToBRules
	err := wtobFxProjectRankOrder(wtobFxRankSideOf(c.LeftAfter, wtobFxWindowDeltas(c.W)...)).observation(&swapped, &rules)
	out.Paths = append(out.Paths, wtobFxSwapped(rules.Paths)...)
	return err
}

// ---- WB-35: B's project.created payload carries the project's visibility ----

// wtobFxProjectVisibility is the visibility B writes beside the project in a project.created's
// payload (ProjectCreatedPayload, model/model.go:604-606 at B, 055ea8883d, #10058), where W's
// payload is the project alone: census 21 and the runs after it recorded public alone.
var wtobFxProjectVisibility = wtobFxStamped{
	entry: "WB-35", member: "visibility", want: `"public" on a project.created`,
	value:  func(event map[string]any, v any) bool { return v == "public" && wtobFxProjectCreated(event) },
	object: func(map[string]any) bool { return false },
	event:  func(kind string) bool { return kind == "project.created" },
}

// wtobWB35Answer permits B's visibility public in the payload of a project.created, in its events
// row and its notification's copy, where W's payload of the same event lacks the member.
func wtobWB35Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return wtobFxProjectVisibility.answer(c, out)
}

// wtobWB35Observation permits the same at an R4 observation's own events rows.
func wtobWB35Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxProjectVisibility.observation(c, out)
}

// ---- WB-36: B's runs listing names a failed page in go-github's words ----

// wtobWB36Words are a failed runs-listing page's words in W's text and in B's, each with W's words
// for B's page: W's "page N (after 3 attempts): ", "page N: mint installation token: " and
// "decode page N: " (delivery/github_runs.go:262,269,272,276 and delivery/github_pages.go:140 at
// W), and B's "list workflow runs (page N): ", "mint installation token for workflow runs (page
// N): " and "decode workflow runs (page N): " (githubapp/pages.go:343,348,355,359 at B,
// 6261507ab4, #9595), as the censuses recorded them, W's after 3 attempts alone. A run's jobs
// listing that GitHub answered 404 is W's "list jobs of <run> (page N): workflow run not found or
// gone: " (delivery/github_runs.go:405 and checkActionsAnswer :317-330 at W), and B's "workflow run
// not found or gone: list jobs of <run> (page N): " (githubapp/pages.go:355, then
// classifyActionsRead, delivery/github_runs.go:431,366 at B): the not-found words moved before the
// step's. A failed page of the merged-pull-request search is W's "page after "<cursor>" (after 3
// attempts): " (delivery/github_prs.go:577,580 and pageAttemptsNote, delivery/github_pages.go:139-140
// at W), and B's "page after "<cursor>": " (delivery/github_prs.go:654,657 at B ccd91893,
// f4e9cc8cca, #11195), the note dropped; its page is the quoted cursor. B's words there are also
// every build's for a search page whose answer names a GraphQL error (delivery/github_prs.go:664 at
// B ccd91893, :587 at W), so W's text may hold them too (shared). Each pattern names its page
// "page".
var wtobWB36Words = []wtobWB36Wording{
	{regexp.MustCompile(`page (?P<page>\d+) \(after 3 attempts\): `), regexp.MustCompile(`list workflow runs \(page (?P<page>\d+)\): `), "page ${page} (after 3 attempts): ", false},
	{regexp.MustCompile(`page (?P<page>\d+): mint installation token: `), regexp.MustCompile(`mint installation token for workflow runs \(page (?P<page>\d+)\): `), "page ${page}: mint installation token: ", false},
	{regexp.MustCompile(`decode page (?P<page>\d+): `), regexp.MustCompile(`decode workflow runs \(page (?P<page>\d+)\): `), "decode page ${page}: ", false},
	{regexp.MustCompile(`list jobs of [^:]+? \(page (?P<page>\d+)\): workflow run not found or gone: `),
		regexp.MustCompile(`workflow run not found or gone: (?P<step>list jobs of [^:]+? \(page (?P<page>\d+)\): )`), "${step}workflow run not found or gone: ", false},
	{regexp.MustCompile(`page after (?P<page>"(?:[^"\\]|\\.)*") \(after 3 attempts\): `), regexp.MustCompile(`page after (?P<page>"(?:[^"\\]|\\.)*"): `), "page after ${page} (after 3 attempts): ", true},
}

// wtobWB36Wording is one wording of a failed page: W's words, B's, W's words for B's page, and
// whether B's words are also W's for another failure (shared).
type wtobWB36Wording struct {
	w, b   *regexp.Regexp
	asW    string
	shared bool
}

// wtobWB36Names reports whether text names a failed page in one wording's words of side, W (0) or
// B (1).
func wtobWB36Names(text string, side int) bool {
	return slices.ContainsFunc(wtobWB36Words, func(words wtobWB36Wording) bool {
		return []*regexp.Regexp{words.w, words.b}[side].MatchString(text)
	})
}

// wtobFxPageError puts W's words for each failed page in B's text, where B's text names the same
// pages, in order, in its own words as W's names in W's, wording by wording, so the bindings that
// follow judge the rest of the text as before. Where a wording's B words are shared, W's pages are
// those in either words, and only a B page whose W page is in W's own words takes W's words; one in
// the shared words is left to the comparison. A B text that names none passes on.
func wtobFxPageError(left, right any) (any, any, bool, error) {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return left, right, false, nil
	}
	for _, words := range wtobWB36Words {
		bPages := words.b.FindAllStringSubmatchIndex(r, -1)
		if len(bPages) == 0 {
			continue
		}
		wPages := wtobWB36PagesOf(words, l)
		if len(wPages) != len(bPages) {
			return nil, nil, false, fmt.Errorf("B's text names %d failed pages in B's words %q, W's %d in its own", len(bPages), words.b, len(wPages))
		}
		var out strings.Builder
		end := 0
		for i, at := range bPages {
			page := words.b.SubexpIndex("page")
			if bPage := r[at[2*page]:at[2*page+1]]; bPage != wPages[i].page {
				return nil, nil, false, fmt.Errorf("B's failed page %s is not W's page %s", bPage, wPages[i].page)
			}
			out.WriteString(r[end:at[0]])
			if wPages[i].own {
				out.Write(words.b.ExpandString(nil, words.asW, r, at))
			} else {
				out.WriteString(r[at[0]:at[1]])
			}
			end = at[1]
		}
		out.WriteString(r[end:])
		r = out.String()
	}
	return l, r, false, nil
}

// wtobWB36Page is a failed page W's text names: its page, and whether W's own words name it, not
// the words a shared wording's B words are.
type wtobWB36Page struct {
	page string
	own  bool
}

// wtobWB36PagesOf is each failed page text names in W's words of a wording, and where its B words
// are shared, in those words too, in the order text names them.
func wtobWB36PagesOf(words wtobWB36Wording, text string) []wtobWB36Page {
	type match struct {
		at   int
		page wtobWB36Page
	}
	var found []match
	collect := func(re *regexp.Regexp, own bool) {
		page := re.SubexpIndex("page")
		for _, at := range re.FindAllStringSubmatchIndex(text, -1) {
			found = append(found, match{at[0], wtobWB36Page{text[at[2*page]:at[2*page+1]], own}})
		}
	}
	collect(words.w, true)
	if words.shared {
		collect(words.b, false)
	}
	slices.SortFunc(found, func(a, b match) int { return a.at - b.at })
	out := make([]wtobWB36Page, len(found))
	for i, m := range found {
		out[i] = m.page
	}
	return out
}

// wtobFxMemberAt is the value at path, "$" and dotted member names, of a decoded JSON value.
func wtobFxMemberAt(v any, path string) any {
	for _, name := range strings.Split(strings.TrimPrefix(path, "$"), ".")[1:] {
		obj, _ := v.(map[string]any)
		v = obj[name]
	}
	return v
}

// wtobWB36BodyPlaces are the members of a delivery read's answer, of the healthz read's and of a
// live frame's snapshot body that hold a failed pass's text.
var wtobWB36BodyPlaces = []string{"$.last_error", "$.freshness.last_error", "$.measures.freshness.last_error", "$.github.delivery_reconcile.cause",
	"$.body.freshness.last_error", "$.body.measures.freshness.last_error"}

// wtobWB36WindowPlaces are the table and column of each row a pass window wrote or found that holds
// a failed pass's or a run's jobs listing's text.
var wtobWB36WindowPlaces = [][2]string{{"delivery_settings", "last_error"}, {"github_read_attempts", "cause"}, {"delivery_runs", "jobs_unfetchable_reason"}}

// wtobWB36TextPaths adds a path rule of entry, unwrap, at each place of c's answer that WB-36 names
// where W's text holds holds(text, 0) and B's holds(text, 1): the read bodies' members
// (wtobWB36BodyPlaces) and each image of the rows a window wrote or found (wtobWB36WindowPlaces).
func wtobWB36TextPaths(entry string, c *identifierWToBCase, out *identifierWToBRules, holds func(text string, side int) bool, unwrap func(left, right any) (any, any, bool, error)) {
	w, b := identifierDecodedBody(c.W), identifierDecodedBody(c.B)
	for _, at := range wtobWB36BodyPlaces {
		wText, wok := wtobFxMemberAt(w, at).(string)
		bText, bok := wtobFxMemberAt(b, at).(string)
		if wok && bok && holds(wText, 0) && holds(bText, 1) {
			out.Paths = append(out.Paths, wtobFxPath(entry, at, unwrap))
		}
	}
	wd, bd, ok := wtobFxObserved(c)
	if !ok {
		return
	}
	for _, place := range wtobWB36WindowPlaces {
		for _, image := range []string{"before", "after"} {
			has := func(d *identifierRequestEffectDelta, side int) bool {
				return slices.ContainsFunc(d.Tables[place[0]], func(row r4TableRow) bool {
					text, _ := wtobFxImage(row, image)[place[1]].(string)
					return holds(text, side)
				})
			}
			if has(wd, 0) && has(bd, 1) {
				out.Paths = append(out.Paths, wtobFxPath(entry, "table:"+place[0]+"[*]."+image+"."+place[1], unwrap))
			}
		}
	}
}

// wtobWB36ObservationTextPaths adds a path rule of entry, unwrap, at each place of an R4
// observation's own rows and lines that WB-36 names where W's text holds holds(text, 0) and B's
// holds(text, 1): the column of wtobWB36Columns of each table, and the error attribute of the lines
// of each stream of wtobWB36Streams.
func wtobWB36ObservationTextPaths(entry string, c *identifierWToBObservationCase, out *identifierWToBRules, holds func(text string, side int) bool, unwrap func(left, right any) (any, any, bool, error)) {
	for _, name := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		column := wtobWB36Columns[name[strings.LastIndex(name, "|")+1:]]
		has := func(rows []r4TableRow, side int) bool {
			return slices.ContainsFunc(rows, func(row r4TableRow) bool {
				text, _ := wtobFxMemberAt(map[string]any(row.Columns), "$."+column).(string)
				return holds(text, side)
			})
		}
		if column != "" && has(c.W.Tables[name], 0) && has(c.B.Tables[name], 1) {
			out.Paths = append(out.Paths, wtobFxPath(entry, "table:"+name+"[*]."+column, unwrap))
		}
	}
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		has := func(lines []r4LogEntry, side int) bool {
			return slices.ContainsFunc(lines, func(line r4LogEntry) bool {
				text, _ := line.Attrs["error"].(string)
				return holds(text, side)
			})
		}
		named := slices.ContainsFunc(strings.Split(stream, "|"), func(part string) bool { return slices.Contains(wtobWB36Streams, part) })
		if named && has(c.W.Logs[stream], 0) && has(c.B.Logs[stream], 1) {
			out.Paths = append(out.Paths, wtobFxPath(entry, "log:"+stream+"[*].error", unwrap))
		}
	}
}

// wtobWB36Answer permits B's words for a failed runs-listing page where W's text at the same place
// has W's, and B's words for an answer past its byte limit where W's text has W's
// (wtobFxSizeCapError): in a delivery read's last_error and freshness members, in the healthz
// read's delivery reconcile cause, and in the delivery_settings last_error, github_read_attempts
// cause and delivery_runs jobs_unfetchable_reason a window wrote or found. In an R4 observation
// whose own tables record B's GitHub answers, it permits B's words for a pull request GitHub
// answered gone (wtobWB36PRGone) in the timeline read's prs and in the delivery_pull_requests
// unfetchable_reason a window wrote or found.
func wtobWB36Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	wtobWB36TextPaths("WB-36", c, out, wtobWB36Names, wtobFxPageError)
	wtobWB36TextPaths("WB-36", c, out, wtobWB36SizeCapNames, wtobFxSizeCapError)
	w, b := identifierDecodedBody(c.W), identifierDecodedBody(c.B)
	answers := wtobWB36PRAnswers(c.BTables)
	prsHold := func(body any, side int) bool {
		prs, _ := wtobFxMemberAt(body, "$.prs").([]any)
		return slices.ContainsFunc(prs, func(pr any) bool {
			text, _ := wtobFxMemberAt(pr, "$.unfetchable_reason").(string)
			return wtobWB36PRNames(text, side)
		})
	}
	if len(answers) > 0 && prsHold(w, 0) && prsHold(b, 1) {
		out.Paths = append(out.Paths, wtobFxPath("WB-36", "$.prs[*].unfetchable_reason", wtobWB36PRGone(answers)))
	}
	wd, bd, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	for _, image := range []string{"before", "after"} {
		holds := func(d *identifierRequestEffectDelta, side int) bool {
			return slices.ContainsFunc(d.Tables["delivery_pull_requests"], func(row r4TableRow) bool {
				text, _ := wtobFxImage(row, image)["unfetchable_reason"].(string)
				return wtobWB36PRNames(text, side)
			})
		}
		if len(answers) > 0 && holds(wd, 0) && holds(bd, 1) {
			out.Paths = append(out.Paths, wtobFxPath("WB-36", "table:delivery_pull_requests[*]."+image+".unfetchable_reason", wtobWB36PRGone(answers)))
		}
	}
	return nil
}

// wtobWB36Columns are, by an R4 observation table's name after its case's prefix, the column that
// holds a failed pass's text, members of a column's object written dotted.
var wtobWB36Columns = map[string]string{
	"delivery_settings": "last_error", "github_read_attempts": "cause", "healthz": "cause", "pass_log": "error",
	"diagnostics": "text", "named": "cause", "freshness_notify": "last_error", "live_frame": "freshness.last_error",
	"backfill_log": "error", "delivery_runs": "jobs_unfetchable_reason",
}

// wtobWB36Streams are the R4 log streams, a part of a stream's name between its "|"s, whose lines'
// error attribute holds a failed pass's or backfill step's text: the cause family's loop-log holds
// the failure lines of the pass its case drives (r4PreparedObserveCauseLog).
var wtobWB36Streams = []string{"error-log", "pass-log", "backfill-log", "loop-log"}

// wtobWB36Observation permits the same words in the column of wtobWB36Columns of an R4
// observation's own rows, and in the error attribute of the lines of its wtobWB36Streams, and B's
// words for a pull request GitHub answered gone (wtobWB36PRGone) in the db_reason of its own
// delivery_pull_requests rows.
func wtobWB36Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	wtobWB36ObservationTextPaths("WB-36", c, out, wtobWB36Names, wtobFxPageError)
	wtobWB36ObservationTextPaths("WB-36", c, out, wtobWB36SizeCapNames, wtobFxSizeCapError)
	answers := wtobWB36PRAnswers(c.B.Tables)
	for _, name := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		holds := func(rows []r4TableRow, side int) bool {
			return slices.ContainsFunc(rows, func(row r4TableRow) bool {
				text, _ := row.Columns["db_reason"].(string)
				return wtobWB36PRNames(text, side)
			})
		}
		if name[strings.LastIndex(name, "|")+1:] == "delivery_pull_requests" && len(answers) > 0 && holds(c.W.Tables[name], 0) && holds(c.B.Tables[name], 1) {
			out.Paths = append(out.Paths, wtobFxPath("WB-36", "table:"+name+"[*].db_reason", wtobWB36PRGone(answers)))
		}
	}
	return nil
}

// wtobWB36SizeCapW is an answer past its byte limit as W's REST error prints it, after the method
// and the request URI: W's ResponseTooLargeError names no endpoint (githubapp/client.go:146-147 at
// W, raised at :1810). wtobWB36SizeCapB is the same error in B's words, which name the endpoint
// B's REST reader read (ResponseTooLargeError, githubapp/client.go:150-154 at B, set by restBody,
// githubapp/rest.go:262,271 at B; 6261507ab4, #9595).
var (
	wtobWB36SizeCapW = regexp.MustCompile(`(?P<method>[A-Z]+) (?P<uri>https?://[^\s"]+?): GitHub response body exceeds the (?P<limit>\d+)-byte limit`)
	wtobWB36SizeCapB = regexp.MustCompile(`GitHub response body of (?P<endpoint>[A-Z]+ \S+) exceeds the (?P<limit>\d+)-byte limit`)
)

// wtobWB36SizeCapEndpoints are the endpoints whose answer past its limit the censuses recorded: a
// request path, as W's error prints it, that path matches is the endpoint B names as template,
// with W's method before it (restEndpoint, githubapp/rest.go:302-320 at B: the query left out, the
// owner, the repository and each id as placeholders). A runs listing's page is the one recorded.
var wtobWB36SizeCapEndpoints = []struct {
	path     *regexp.Regexp
	template string
}{
	{regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/[^/]+/runs$`), "/repos/{owner}/{repo}/actions/workflows/{id}/runs"},
}

// wtobWB36SizeCapNames reports whether text names an answer past its limit in W's words, side 0,
// or in either build's, side 1, so the rule judges a B text in W's words by name.
func wtobWB36SizeCapNames(text string, side int) bool {
	if side == 0 {
		return wtobWB36SizeCapW.MatchString(text)
	}
	return wtobWB36SizeCapB.MatchString(text) || wtobWB36SizeCapW.MatchString(text)
}

// wtobWB36SizeCapEndpoint is the endpoint B names for a request W's error prints as method and uri,
// false where no endpoint of wtobWB36SizeCapEndpoints holds its path.
func wtobWB36SizeCapEndpoint(method, uri string) (string, bool) {
	_, rest, ok := strings.Cut(uri, "://")
	slash := strings.IndexByte(rest, '/')
	if !ok || slash < 0 {
		return "", false
	}
	path, _, _ := strings.Cut(rest[slash:], "?")
	for _, endpoint := range wtobWB36SizeCapEndpoints {
		if endpoint.path.MatchString(path) {
			return method + " " + endpoint.template, true
		}
	}
	return "", false
}

// wtobFxSizeCapError puts W's words for each answer past its limit in B's text where B's names, in
// order, the endpoint of the request W's text prints before each (wtobWB36SizeCapEndpoint) and W's
// limit, so the bindings that follow judge the rest of the text as before. A B text in W's words
// fails, as B's REST reader names the endpoint of every such answer.
func wtobFxSizeCapError(left, right any) (any, any, bool, error) {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return left, right, false, nil
	}
	wAnswers := wtobWB36SizeCapW.FindAllStringSubmatch(l, -1)
	bAnswers := wtobWB36SizeCapB.FindAllStringSubmatchIndex(r, -1)
	if len(wAnswers) == 0 {
		return left, right, false, nil
	}
	if len(bAnswers) != len(wAnswers) {
		return nil, nil, false, fmt.Errorf("B's text names %d answers past their limit with an endpoint, where W's names %d", len(bAnswers), len(wAnswers))
	}
	group := func(match []int, name string) string {
		i := wtobWB36SizeCapB.SubexpIndex(name)
		return r[match[2*i]:match[2*i+1]]
	}
	var text strings.Builder
	last := 0
	for i, match := range bAnswers {
		method, uri := wAnswers[i][wtobWB36SizeCapW.SubexpIndex("method")], wAnswers[i][wtobWB36SizeCapW.SubexpIndex("uri")]
		limit := wAnswers[i][wtobWB36SizeCapW.SubexpIndex("limit")]
		endpoint, ok := wtobWB36SizeCapEndpoint(method, uri)
		if !ok {
			return nil, nil, false, fmt.Errorf("W's request past its limit, %s %s, names no endpoint the entry states", method, uri)
		}
		if got, gotLimit := group(match, "endpoint"), group(match, "limit"); got != endpoint || gotLimit != limit {
			return nil, nil, false, fmt.Errorf("B's answer past its limit names %q and %s bytes, where W's request gives %q and %s", got, gotLimit, endpoint, limit)
		}
		text.WriteString(r[last:match[0]])
		text.WriteString("GitHub response body exceeds the " + limit + "-byte limit")
		last = match[1]
	}
	text.WriteString(r[last:])
	return l, text.String(), false, nil
}

// wtobWB36PRGoneW is W's text of a pull request GitHub answered gone, naming its repository, its
// number and the status (fetchPullRequestPayload, delivery/github_prs.go:180 at W);
// wtobWB36PRGoneB is the start of B's, up to the status (delivery/github_prs.go:193 at B,
// 8d66fe9856, #9311).
var (
	wtobWB36PRGoneW = regexp.MustCompile(`^fetch (\S+) PR #(\d+): pull request not found or gone \(status (\d+)\)$`)
	wtobWB36PRGoneB = regexp.MustCompile(`^fetch \S+ PR #\d+: pull request not found or gone: status \d+`)
)

// wtobWB36PRNames reports whether text is W's text of a pull request GitHub answered gone, side 0,
// or starts as B's, side 1.
func wtobWB36PRNames(text string, side int) bool {
	if side == 0 {
		return wtobWB36PRGoneW.MatchString(text)
	}
	return wtobWB36PRGoneB.MatchString(text)
}

// wtobWB36PRAnswers are the rows of tables, a side's own R4 observation tables, that record what
// its GitHub stand-in answered (r4NativeStandInAnswers).
func wtobWB36PRAnswers(tables map[string][]r4TableRow) []r4TableRow {
	var out []r4TableRow
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		if name[strings.LastIndex(name, "|")+1:] == "github_answers" {
			out = append(out, tables[name]...)
		}
	}
	return out
}

// wtobWB36PRGone permits B's text of a pull request GitHub answered gone where it is the text B
// writes for W's: B wraps its not-found error around a StatusError of the status and the body
// GitHub answered, whose text shows the body as githubapp.StatusText does (githubapp/deliveries.go:597
// at B, the same code at H; WB-36's rule test holds its cut to B's). The body is the one answer
// that answers, B's own recorded GitHub answers, hold for GET of that pull request at that status;
// none, or two that differ, fails, as does any other B text. A W text in other words, such as
// another row's error at the same place, passes on unchanged, so the comparison judges it as before.
func wtobWB36PRGone(answers []r4TableRow) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(string)
		r, rok := right.(string)
		if !lok || !rok {
			return left, right, false, nil
		}
		m := wtobWB36PRGoneW.FindStringSubmatch(l)
		if m == nil {
			return left, right, false, nil
		}
		repo, number, status := m[1], m[2], m[3]
		target := "/repos/" + repo + "/pulls/" + number
		var bodies []string
		for _, row := range answers {
			if row.Columns["method"] != http.MethodGet || row.Columns["target"] != target || fmt.Sprint(row.Columns["status"]) != status {
				continue
			}
			if body, _ := row.Columns["answer"].(string); !slices.Contains(bodies, body) {
				bodies = append(bodies, body)
			}
		}
		if len(bodies) != 1 {
			return nil, nil, false, fmt.Errorf("B's GitHub stand-in recorded %d answers to GET %s at status %s, where the entry reads one", len(bodies), target, status)
		}
		code, _ := strconv.Atoi(status)
		if r != "fetch "+repo+" PR #"+number+": pull request not found or gone: "+githubapp.StatusText(code, bodies[0]) {
			return nil, nil, false, fmt.Errorf("B's text of GET %s is not W's in B's words with the %d-byte answer B's stand-in recorded", target, len(bodies[0]))
		}
		return l, l, false, nil
	}
}

// ---- WB-37: B's held-delivery warning names the role the send was kept for ----

// wtobWB37HeldWarning is the message of the one WARN a comment mention's send held behind an
// earlier event of its owner logs (warnHeld, api/comment_mention_held.go:23-28 at B, :21-25 at W).
const wtobWB37HeldWarning = "dispatch: a comment mention's send waits behind an earlier event of its owner"

// wtobWB37Observation takes out the kept_role attribute B's held-delivery warning adds after its
// session (f1a4fdbcbe, #6218) from each such line of every log stream whose W line, at the same
// place, lacks it. B's value must be "", the role a send to a session is kept for: none.
func wtobWB37Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if len(w) != len(b) {
			continue
		}
		var lines []int
		for i := range b {
			value, bHas := b[i].Attrs["kept_role"]
			_, wHas := w[i].Attrs["kept_role"]
			if !bHas || wHas || !wtobFxLine(b[i], "WARN", wtobWB37HeldWarning) || !wtobFxLine(w[i], "WARN", wtobWB37HeldWarning) {
				continue
			}
			if value != "" {
				return fmt.Errorf("log:%s line %d: B's held-delivery warning names kept_role=%v, where the entry permits only the empty role", stream, i, value)
			}
			lines = append(lines, i)
		}
		if len(lines) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-37", Source: "the held-delivery warning's kept role", Side: 1,
				Stream: stream, Lines: lines, Attrs: []string{"kept_role"}})
		}
	}
	return nil
}

func wtobWB37Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// ---- WB-39: B's /healthz names the bus streams it found missing ----

// wtobWB39Answer permits, on an answer of GET /healthz, the missing_streams member B's answer
// carries where W's lacks it (cmd/dispatch/startup_healthz.go:369 at B, 4cc95d80cf, #6946), with
// the value the runs saw on a healthy start: [], the last accepted read having found the
// notification stream (startup_healthz.go:232 at B). Every other member stays compared; a
// non-empty or null value fails.
func wtobWB39Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !strings.EqualFold(c.Request.Method, http.MethodGet) || c.Request.Pattern != "/healthz" && c.Request.Path != "/healthz" {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-39", "$", wtobFxMissingStreams))
	return nil
}

// wtobWB39Observation permits the gauge envoy_dispatch_nats_stream_missing{stream="ENVOY_NOTIFICATIONS"}
// B's metrics scrape serves (cmd/dispatch/startup_healthz.go:86 at B), which must be 0, the stream
// found, and which W's scrape lacks. The Nats-Expected-Stream header B's envelopes carry is WB-13's.
func wtobWB39Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxMetricTakeOut(c, out, "WB-39", "the notification stream's missing-stream gauge",
		[]wtobFxMetricFamily{{name: "envoy_dispatch_nats_stream_missing"}}, func(samples map[string]wtobFxMetricSample) error {
			for _, series := range slices.Sorted(maps.Keys(samples)) {
				s := samples[series]
				if len(s.labels) != 1 || s.labels["stream"] != wtobWB39Stream {
					return fmt.Errorf("B's scrape holds %s, where the entry permits only the label set {stream=%q}", series, wtobWB39Stream)
				}
				if s.value != "0" {
					return fmt.Errorf("B's %s is %s, where the entry permits only 0, the stream found", series, s.value)
				}
			}
			return nil
		})
}

// wtobWB39Stream is the notification stream B names in its missing-stream gauge's label.
const wtobWB39Stream = "ENVOY_NOTIFICATIONS"

// wtobFxMetricsStream is the log stream whose one entry is a case's metrics scrape: each attribute
// a series of Dispatch's own families, named by its name and labels as written, holding its value
// as written.
const wtobFxMetricsStream = "metrics"

// wtobFxMetricFamily is a metric family an entry permits on B alone; a histogram's series are its
// _bucket, _sum and _count. labels are its label names, a bucket's le aside, each with the values
// it may hold (wtobFxMetricShape). counted marks a counter whose series B creates only by counting
// a positive amount, so B never serves one of its series at 0.
type wtobFxMetricFamily struct {
	name      string
	histogram bool
	counted   bool
	labels    map[string]func(string) bool
}

func (f wtobFxMetricFamily) holds(name string) bool {
	if !f.histogram {
		return name == f.name
	}
	return name == f.name+"_bucket" || name == f.name+"_sum" || name == f.name+"_count"
}

// wtobFxMetricSample is one series of a scrape: its name, its labels, nil where they do not parse,
// and its value as written.
type wtobFxMetricSample struct {
	name   string
	labels map[string]string
	value  string
}

// wtobFxMetricSampleOf reads a series as a scrape names it, name{label="value",...}.
func wtobFxMetricSampleOf(series string, value any) wtobFxMetricSample {
	text, _ := value.(string)
	name, rest, braced := strings.Cut(series, "{")
	out := wtobFxMetricSample{name: name, labels: map[string]string{}, value: text}
	if !braced {
		return out
	}
	if !strings.HasSuffix(rest, "}") {
		out.labels = nil
		return out
	}
	rest = strings.TrimSuffix(rest, "}")
	for rest != "" {
		key, after, found := strings.Cut(rest, "=")
		quoted, err := strconv.QuotedPrefix(after)
		if !found || err != nil {
			out.labels = nil
			return out
		}
		if out.labels[key], err = strconv.Unquote(quoted); err != nil {
			out.labels = nil
			return out
		}
		rest = strings.TrimPrefix(after[len(quoted):], ",")
	}
	return out
}

// wtobFxMetricTakeOut takes each series of families out of B's metrics entry, where W's entry
// holds no series of them, once judge holds B's: so a family only B serves leaves the W-to-B
// comparison on B's side alone. W's entry holding one of them fails, named.
func wtobFxMetricTakeOut(c *identifierWToBObservationCase, out *identifierWToBRules, entry, source string, families []wtobFxMetricFamily,
	judge func(samples map[string]wtobFxMetricSample) error) error {
	w, b := c.W.Logs[wtobFxMetricsStream], c.B.Logs[wtobFxMetricsStream]
	if len(w) != 1 || len(b) != 1 {
		return nil
	}
	of := func(attrs map[string]any) map[string]wtobFxMetricSample {
		out := map[string]wtobFxMetricSample{}
		for series, value := range attrs {
			sample := wtobFxMetricSampleOf(series, value)
			if slices.ContainsFunc(families, func(f wtobFxMetricFamily) bool { return f.holds(sample.name) }) {
				out[series] = sample
			}
		}
		return out
	}
	bSamples := of(b[0].Attrs)
	if len(bSamples) == 0 {
		return nil
	}
	if wSamples := of(w[0].Attrs); len(wSamples) > 0 {
		return fmt.Errorf("log:%s: W's scrape holds %s, a series the entry permits on B alone", wtobFxMetricsStream, slices.Sorted(maps.Keys(wSamples))[0])
	}
	for _, series := range slices.Sorted(maps.Keys(bSamples)) {
		if bSamples[series].labels == nil {
			return fmt.Errorf("log:%s: B's series %s names labels that do not parse", wtobFxMetricsStream, series)
		}
	}
	if err := judge(bSamples); err != nil {
		return fmt.Errorf("log:%s: %w", wtobFxMetricsStream, err)
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: entry, Source: source, Side: 1,
		Stream: wtobFxMetricsStream, Lines: []int{0}, Attrs: slices.Sorted(maps.Keys(bSamples))})
	return nil
}

// wtobFxOneOf permits a label value that is one of values.
func wtobFxOneOf(values ...string) func(string) bool {
	return func(v string) bool { return slices.Contains(values, v) }
}

// wtobFxLabelText is labels as one series names them, sorted by name.
func wtobFxLabelText(labels map[string]string) string {
	pairs := make([]string, 0, len(labels))
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		pairs = append(pairs, name+"="+strconv.Quote(labels[name]))
	}
	return strings.Join(pairs, ",")
}

// wtobFxMetricShape holds each series of families to its family's label names, each value one its
// family permits, and to the shape of its kind: a counter, a _count and a bucket hold a non-negative
// integer, and a _sum a non-negative number. Each label set of a histogram holds its _sum, its
// _count and a +Inf bucket, its buckets do not decrease as their bound grows, and its +Inf bucket
// equals its _count.
func wtobFxMetricShape(families []wtobFxMetricFamily) func(map[string]wtobFxMetricSample) error {
	return func(samples map[string]wtobFxMetricSample) error {
		type bucket struct {
			bound float64
			le    string
			count float64
		}
		type histogram struct {
			count, sum *float64
			buckets    []bucket
		}
		histograms := map[string]*histogram{}
		for _, series := range slices.Sorted(maps.Keys(samples)) {
			s := samples[series]
			f := families[slices.IndexFunc(families, func(f wtobFxMetricFamily) bool { return f.holds(s.name) })]
			kind := strings.TrimPrefix(s.name, f.name)
			labels := maps.Clone(s.labels)
			le, bounded := labels["le"]
			if kind == "_bucket" {
				if !bounded {
					return fmt.Errorf("B's %s is a bucket with no le", series)
				}
				delete(labels, "le")
			}
			if names, want := slices.Sorted(maps.Keys(labels)), slices.Sorted(maps.Keys(f.labels)); !slices.Equal(names, want) {
				return fmt.Errorf("B's %s has the labels %v, where the entry permits only %v", series, names, want)
			}
			for _, name := range slices.Sorted(maps.Keys(labels)) {
				if !f.labels[name](labels[name]) {
					return fmt.Errorf("B's %s names %s %q, a value outside the ones the entry permits", series, name, labels[name])
				}
			}
			value, err := strconv.ParseFloat(s.value, 64)
			if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) || kind != "_sum" && value != math.Trunc(value) {
				want := "a non-negative integer"
				if kind == "_sum" {
					want = "a non-negative number"
				}
				return fmt.Errorf("B's %s is %s, where the entry permits only %s", series, s.value, want)
			}
			if f.counted && value == 0 {
				return fmt.Errorf("B's %s is 0, where B serves a series of %s only once it counts one, so the entry permits only a positive integer", series, f.name)
			}
			if !f.histogram {
				continue
			}
			set := f.name + "{" + wtobFxLabelText(labels) + "}"
			h := histograms[set]
			if h == nil {
				h = &histogram{}
				histograms[set] = h
			}
			switch kind {
			case "_count":
				h.count = &value
			case "_sum":
				h.sum = &value
			default:
				bound, err := strconv.ParseFloat(le, 64)
				if err != nil || math.IsNaN(bound) {
					return fmt.Errorf("B's %s has the bound le=%q, which is no number", series, le)
				}
				h.buckets = append(h.buckets, bucket{bound: bound, le: le, count: value})
			}
		}
		for _, set := range slices.Sorted(maps.Keys(histograms)) {
			h := histograms[set]
			slices.SortStableFunc(h.buckets, func(a, b bucket) int { return cmp.Compare(a.bound, b.bound) })
			switch {
			case h.count == nil:
				return fmt.Errorf("B's %s has no _count", set)
			case h.sum == nil:
				return fmt.Errorf("B's %s has no _sum", set)
			case len(h.buckets) == 0 || !math.IsInf(h.buckets[len(h.buckets)-1].bound, 1):
				return fmt.Errorf("B's %s has no +Inf bucket", set)
			}
			for i := 1; i < len(h.buckets); i++ {
				if h.buckets[i].count < h.buckets[i-1].count {
					return fmt.Errorf("B's %s bucket le=%q holds %v, fewer than le=%q's %v", set, h.buckets[i].le, h.buckets[i].count, h.buckets[i-1].le, h.buckets[i-1].count)
				}
			}
			if top := h.buckets[len(h.buckets)-1].count; top != *h.count {
				return fmt.Errorf("B's %s +Inf bucket holds %v, where its _count is %v", set, top, *h.count)
			}
		}
		return nil
	}
}

// ---- WB-40: B counts and times its calls to GitHub ----

// wtobWB40Callers are the caller kinds B tags its calls to GitHub with (githubrate.WithCaller), and
// "other" for a call no kind tagged: api and proxy (api/server.go:1697,1702 at B), results
// (api/results_ci.go:115), rate_reading (cmd/dispatch/ratereading.go:26), ci_verify
// (cireconcile/verify.go:80), webhook_intake (delivery/intake.go:68), the four leased reads
// (githubreads/githubreads.go:38-41), merge_bot (mergebot/bot.go:119), merge_window
// (mergewindow/model.go:49), merge_group_cancel (mergewindow/cancel/worker.go:75),
// parent_pull_requests (delivery/parent_pull_requests.go:31,57 at d00d0711, from 544d10cc14) and
// merge_state (cmd/dispatch/merge_state.go:23,58 at d00d0711, from 05bd599272).
var wtobWB40Callers = []string{"api", "proxy", "results", "rate_reading", "ci_verify", "webhook_intake",
	"webhook_redelivery", "architecture_import", "delivery_reconcile", "ci_reconcile",
	"merge_bot", "merge_window", "merge_group_cancel", "parent_pull_requests", "merge_state", "other"}

// wtobWB40Families are the two series B counts and times its calls to GitHub in
// (api/metrics_github.go:17-18,34-36 at B), and the count of its GitHub GraphQL queries that found
// every connection of their lane in use (envoy_dispatch_github_graphql_pool_waits_total{lane},
// store/pool.go:967-976 and cmd/dispatch/startup_services.go:234 at B ccd91893, f4e9cc8cca,
// #11195). B's start adds 0 to each lane, which creates no series (Counter.Add,
// internal/metrics/metrics.go:103-106 at B ccd91893), so a lane's series is absent until a query
// of that lane waits, and then a positive integer. A call's installation is
// the stand-in's installation, whose token B registered, the stand-in App's JWT, app-<its client
// id> (idRefGitHubAppClientID), or none; its resource is none, since the stand-in names no budget
// in X-RateLimit-Resource; and its status class is one of githubrate's five.
var wtobWB40Families = []wtobFxMetricFamily{
	{name: "envoy_dispatch_github_requests_total", labels: map[string]func(string) bool{
		"installation": wtobFxOneOf(strconv.FormatInt(idRefGitHubInstallationID, 10), "app-Iv1.idrefe2e", "none"),
		"resource":     wtobFxOneOf("none"),
		"caller":       wtobFxOneOf(wtobWB40Callers...),
		"status_class": wtobFxOneOf("2xx", "3xx", "4xx", "5xx", "error"),
	}},
	{name: "envoy_dispatch_github_request_seconds", histogram: true, labels: map[string]func(string) bool{
		"resource": wtobFxOneOf("none"),
		"caller":   wtobFxOneOf(wtobWB40Callers...),
	}},
	{name: "envoy_dispatch_github_graphql_pool_waits_total", counted: true, labels: map[string]func(string) bool{
		"lane": wtobFxOneOf("targeted", "bulk"),
	}},
}

func wtobWB40Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB40Observation takes B's series of its calls to GitHub out of a W-to-B comparison of a
// metrics scrape, where W's holds none of them, once each holds its shape and label values.
func wtobWB40Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxMetricTakeOut(c, out, "WB-40", "the series of B's calls to GitHub", wtobWB40Families, wtobFxMetricShape(wtobWB40Families))
}

// ---- WB-41: B times each request by method, route and status class ----

// wtobWB41Families is the histogram B times each answered request in (accesslog/metrics.go:17,62
// at B): its method is one the router mounts or "other" (:21), its route a pattern the router
// mounts or one of the two a line names beside them, and its code a status class.
var wtobWB41Families = []wtobFxMetricFamily{
	{name: "envoy_dispatch_http_request_duration_seconds", histogram: true, labels: map[string]func(string) bool{
		"method": wtobFxOneOf("DELETE", "GET", "HEAD", "PATCH", "POST", "PUT", "other"),
		"route":  func(route string) bool { return wtobFxMountedRoutes()[route] },
		"code":   wtobFxOneOf("1xx", "2xx", "3xx", "4xx", "5xx"),
	}},
}

// wtobFxMountedRoutes are the patterns the head's router mounts (api.DeclaredRoutes), B's among
// them, with the router's "unmatched" (routes/router.go:972 at B) and a refused request's "refused"
// (accesslog/accesslog.go:118 at B).
var wtobFxMountedRoutes = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{"unmatched": true, "refused": true}
	for _, route := range api.DeclaredRoutes() {
		out[route.Pattern] = true
	}
	return out
})

func wtobWB41Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB41Observation takes B's request series out of a W-to-B comparison of a metrics scrape,
// where W's holds none of them, once each holds its shape and label values.
func wtobWB41Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxMetricTakeOut(c, out, "WB-41", "the series of B's time for each request", wtobWB41Families, wtobFxMetricShape(wtobWB41Families))
}

// ---- WB-42: a document write leaves its display tree to the first display read ----

// wtobWB42TreeVersion is the display parser version W stores its trees at (WB-19).
const wtobWB42TreeVersion = 8

// wtobWB42Answer permits, in a window that stored a document version, the display tree W's write
// stores beside each version's markdown (docs/ledger.go:1161 at W, storeVersionTrees), which B's
// write leaves to the document's first display read (api/text_trees.go:434,509 at B). W's
// text_trees rows go from W's side only where each is the latest-mode tree at W's version of the
// markdown of a version the window added, keyed by the text's SHA-256, one row to a text, stored
// inside W's window, and B's window stores no tree at all.
func wtobWB42Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(w.Tables["text_trees"]) == 0 {
		return nil
	}
	texts := map[string]bool{}
	for _, row := range wtobFxAdded(w, "artifact_versions") {
		if markdown := wtobFxText(wtobFxImage(row, "after")["markdown"]); markdown != "" {
			sum := sha256.Sum256([]byte(markdown))
			texts[`\x`+hex.EncodeToString(sum[:])] = true
		}
	}
	if len(texts) == 0 {
		return nil
	}
	if n := len(b.Tables["text_trees"]); n > 0 {
		return fmt.Errorf("B's document write stores %d text_trees rows, where the entry permits B none", n)
	}
	stored, keys := map[string]bool{}, []string{}
	for _, row := range w.Tables["text_trees"] {
		image := wtobFxImage(row, "after")
		sum := wtobFxText(image["sum"])
		mode, _ := wtobFxInt(image["mode"])
		version, _ := wtobFxInt(image["version"])
		created, err := time.Parse(time.RFC3339Nano, wtobFxText(image["created_at"]))
		switch {
		case wtobFxOperation(row) != "added" || image == nil:
			return fmt.Errorf("W's text_trees row %s is %s, where the entry permits only the tree the write added", row.Key, wtobFxOperation(row))
		case !texts[sum]:
			return fmt.Errorf("W's text_trees row %s is the tree of no version the write stored", row.Key)
		case stored[sum]:
			return fmt.Errorf("W's text_trees holds more than one row for one version's text, %s among them", row.Key)
		case mode != 0 || version != wtobWB42TreeVersion || row.Key != fmt.Sprintf("sum=%s,mode=0,version=%d", sum, wtobWB42TreeVersion):
			return fmt.Errorf("W's text_trees row %s is not the version's latest-mode tree at version %d", row.Key, wtobWB42TreeVersion)
		case err != nil || !w.Window.contains(created):
			return fmt.Errorf("W's text_trees row %s was stored at %v, outside W's window", row.Key, image["created_at"])
		}
		stored[sum] = true
		keys = append(keys, row.Key)
	}
	takeOut := identifierWToBTakeOut{Entry: "WB-42", Source: "the display tree W's document write stores beside the version", Side: 0, Table: "text_trees"}
	// Where B's capture read the table and its window changed no row, W keeps the table with its
	// tree rows taken out, so the two tables' presence stays compared.
	if _, read := b.Tables["text_trees"]; read {
		takeOut.Rows = keys
	} else {
		takeOut.WholeTable = true
	}
	out.TakeOuts = append(out.TakeOuts, takeOut)
	return nil
}

func wtobWB42Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-43: W lacks the merge bot's and the merge window's tables and columns ----

// wtobWB43Migration is a migration of one of WB-43's commits: the tables it creates that B's schema
// keeps, and the columns it adds, as table.column.
type wtobWB43Migration struct {
	commit, file    string
	tables, columns []string
}

// wtobWB43Migrations are the migrations of the merge bot's and the merge window's tables that B's
// set holds and W's lacks, each with the commit that adds it. ee0fdefc9c's merge_bot_queue_actions
// and merge_bot_foreign_dequeues are not listed, since 20065cea41 drops them, nor its
// merge_bot_person_order_journal, since 1c7439509c drops it
// (20261221220100_merge_bot_drop_person_order_journal.up.sql:7 at B ccd91893).
var wtobWB43Migrations = []wtobWB43Migration{
	{"67d27b26a9", "20261207200400_merge_bot_groups.up.sql", []string{"merge_bot_groups", "merge_bot_judgements", "merge_bot_outcome_claims"}, nil},
	{"67d27b26a9", "20261207200415_merge_bot_outcomes.up.sql", []string{"merge_bot_outcomes"}, nil},
	{"67d27b26a9", "20261207200433_merge_bot_queue_reads.up.sql", []string{"merge_bot_queue_reads"}, nil},
	{"67d27b26a9", "20261207204505_pull_request_window_facts_mergeable_head.up.sql", nil,
		[]string{"pull_request_window_facts.mergeable_head", "pull_request_window_facts.mergeable_base_ref"}},
	{"67d27b26a9", "20261208014858_merge_bot_run_causes.up.sql", []string{"merge_bot_run_causes"}, nil},
	{"889f903887", "20261208135834_merge_window_stack_lending.up.sql", []string{"merge_window_stack_lending"}, nil},
	{"67d27b26a9", "20261210061216_pull_request_window_mergeable_read_at.up.sql", nil, []string{"pull_request_window_facts.mergeable_read_at"}},
	{"8d66fe9856", "20261212195151_pull_request_window_unread_causes.up.sql", nil, []string{"pull_request_window_facts.unread_causes"}},
	{"5284aea0c3", "20261212234330_merge_bot_stagings.up.sql", []string{"merge_bot_stagings"}, nil},
	{"5284aea0c3", "20261212234331_merge_bot_staging_pushes.up.sql", []string{"merge_bot_staging_pushes"}, nil},
	{"5284aea0c3", "20261212234332_merge_bot_staging_cancels.up.sql", []string{"merge_bot_staging_cancels"}, nil},
	{"5284aea0c3", "20261212234333_merge_bot_staging_left.up.sql", []string{"merge_bot_staging_left"}, nil},
	{"5284aea0c3", "20261212234334_merge_bot_tells.up.sql", []string{"merge_bot_tells"}, nil},
	{"5284aea0c3", "20261212234335_merge_bot_staging_claims.up.sql", []string{"merge_bot_staging_claims"}, nil},
	{"5284aea0c3", "20261212234336_merge_bot_tree_checks.up.sql", []string{"merge_bot_tree_checks"}, nil},
	{"5284aea0c3", "20261212234337_merge_bot_staging_prefixes.up.sql", []string{"merge_bot_staging_prefixes"}, nil},
	{"5284aea0c3", "20261212234342_merge_bot_tree_claims.up.sql", []string{"merge_bot_tree_claims"}, nil},
	{"8d66fe9856", "20261213070000_pull_request_window_checks_cause.up.sql", nil, []string{"pull_request_window_checks.version"}},
	{"ee0fdefc9c", "20261213172823_design_gate_publications.up.sql", []string{"design_gate_publications"}, nil},
	{"e58326e9d2", "20261215074101_merge_window_post_attempts_success_hold.up.sql", nil, []string{"merge_window_post_attempts.success_held_until"}},
	{"550aa6cfa5", "20261217165231_design_gate_changes.up.sql", []string{"design_gate_changes"}, nil},
	{"550aa6cfa5", "20261217165232_merge_window_events.up.sql",
		[]string{"merge_window_events", "merge_window_decisions", "merge_window_decision_inputs", "merge_window_dispatch_changes"}, nil},
	{"20065cea41", "20261218084107_merge_window_repositories_branch_rules.up.sql", nil,
		[]string{"merge_window_repositories.required_check_apps", "merge_window_repositories.merge_queue"}},
	{"20065cea41", "20261218172426_merge_bot_merges.up.sql", []string{"merge_bot_merges"}, nil},
	{"e8900b3dd4", "20261219115016_merge_window_code_owners.up.sql", []string{"merge_window_code_owners", "pull_request_window_files"},
		[]string{"merge_window_repositories.required_approving_review_count", "merge_window_repositories.require_code_owner_review",
			"merge_window_repositories.require_last_push_approval", "merge_window_repositories.required_review_thread_resolution",
			"merge_window_repositories.required_reviewers", "merge_window_repositories.reviews_read",
			"pull_request_window_facts.review_decision", "pull_request_window_facts.review_decision_head"}},
	{"b13e819d57", "20261219225547_window_reconcile_attempts.up.sql", []string{"merge_window_reconcile_attempts", "merge_window_mergeable_attempts"}, nil},
	{"8e79a10179", "20261220122548_window_file_failures.up.sql", []string{"merge_window_file_failures"}, nil},
	{"6d9d8ebba9", "20261220151619_merge_bot_staging_left_log.up.sql", nil, []string{"merge_bot_staging_left.log"}},
	{"9d2a3f77f6", "20261221010251_merge_bot_merges_refusals.up.sql", nil,
		[]string{"merge_bot_merges.refused_kind", "merge_bot_merges.refused_at", "merge_bot_merges.failure_posted_at"}},
	{"06895a7b63", "20261221220000_merge_bot_pull_request_claims.up.sql", []string{"merge_bot_pull_request_claims"}, nil},
	{"629b2dfbb7", "20261222054128_merge_bot_runner_events.up.sql",
		[]string{"merge_bot_runner_event_positions", "merge_bot_runner_events", "merge_bot_runner_events_parked", "merge_bot_runner_event_failures"}, nil},
	{"58b8850a58", "20261222135801_merge_window_repositories_private.up.sql", nil, []string{"merge_window_repositories.private"}},
	{"5c6a79d7ef", "20261222175400_merge_window_base_force_pushes.up.sql", []string{"merge_window_base_force_pushes", "merge_window_file_bootstrap_budget"}, nil},
}

// wtobMigrationSet is one build's migrations of the tables of WB-43's and WB-49's families, by file
// name: the tables each creates and drops and the columns it adds, as table.column.
type wtobMigrationSet struct {
	Commit     string
	Migrations map[string]wtobMigrationStatements
}

type wtobMigrationStatements struct {
	Creates, Drops, Adds []string
}

// schema is the tables the set's migrations leave, in file order, and the columns they add.
func (s wtobMigrationSet) schema() (tables, columns map[string]bool) {
	tables, columns = map[string]bool{}, map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(s.Migrations)) {
		m := s.Migrations[name]
		for _, t := range m.Creates {
			tables[t] = true
		}
		for _, t := range m.Drops {
			delete(tables, t)
		}
		for _, c := range m.Adds {
			columns[c] = true
		}
	}
	return tables, columns
}

// wtobSchemaAbsences is each table B's set leaves that W's does not, and each column B's set adds to
// a table W's set leaves that W's does not add, sorted.
func wtobSchemaAbsences(w, b wtobMigrationSet) []string {
	wTables, wColumns := w.schema()
	bTables, bColumns := b.schema()
	var out []string
	for t := range bTables {
		if !wTables[t] {
			out = append(out, t)
		}
	}
	for c := range bColumns {
		if table, _, _ := strings.Cut(c, "."); wTables[table] && !wColumns[c] {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// wtobSchemaEntry is an entry that names tables and columns W's schema lacks: its id, the prefixes
// of the table names it judges, and its commits' migrations. Each entry judges its own family
// alone, so an absence of another family is another entry's.
type wtobSchemaEntry struct {
	id         string
	family     []string
	migrations []wtobWB43Migration
}

// holds is whether absence, a table or a table.column, is of e's family.
func (e wtobSchemaEntry) holds(absence string) bool {
	table, _, _ := strings.Cut(absence, ".")
	return slices.ContainsFunc(e.family, func(prefix string) bool { return strings.HasPrefix(table, prefix) })
}

var wtobWB43Schema = wtobSchemaEntry{id: "WB-43", family: []string{"merge_bot_", "merge_window_", "pull_request_window_", "design_gate"}, migrations: wtobWB43Migrations}

// wtobSchemaJudge answers each absence of W's schema (wtobSchemaAbsences) of e's family that e does
// not explain, and an error naming where the two sets contradict the entry: a comparison that is
// not W-to-B; one of its migrations in W's set, or missing from B's; a table or column it names
// that its migration does not make; or a migration of W's that creates one of its tables.
func wtobSchemaJudge(e wtobSchemaEntry, mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	if mode != compareWToB {
		return nil, fmt.Errorf("%s judges W's schema against B's, not a %s comparison", e.id, mode)
	}
	named := map[string]bool{}
	for _, m := range e.migrations {
		statements, inB := b.Migrations[m.file]
		if _, inW := w.Migrations[m.file]; inW || !inB {
			return nil, fmt.Errorf("%s: %s's migration %s is not in B's set less W's", e.id, m.commit, m.file)
		}
		for _, t := range m.tables {
			if !slices.Contains(statements.Creates, t) {
				return nil, fmt.Errorf("%s: %s's migration %s creates no table %s", e.id, m.commit, m.file, t)
			}
			named[t] = true
		}
		for _, c := range m.columns {
			if !slices.Contains(statements.Adds, c) {
				return nil, fmt.Errorf("%s: %s's migration %s adds no column %s", e.id, m.commit, m.file, c)
			}
			named[c] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(w.Migrations)) {
		for _, t := range w.Migrations[name].Creates {
			if named[t] {
				return nil, fmt.Errorf("%s: W's migration %s creates %s, a table the entry says W's schema lacks", e.id, name, t)
			}
		}
	}
	var unexplained []string
	for _, absence := range wtobSchemaAbsences(w, b) {
		if e.holds(absence) && !named[absence] {
			unexplained = append(unexplained, absence)
		}
	}
	return unexplained, nil
}

// wtobWB43Judge is WB-43's judge of W's schema against B's (wtobSchemaJudge).
func wtobWB43Judge(mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	return wtobSchemaJudge(wtobWB43Schema, mode, w, b)
}

// wtobWB43JournalRoute is the merge bot's journal (api/route_api_v2_merge-bot_journal+get.go at B,
// ee0fdefc9c, with 9d2a3f77f6's members), a read of the merge_bot_merges rows W's schema lacks.
const wtobWB43JournalRoute = "/api/v2/merge-bot/journal"

// wtobWB43JournalAbsence is the record of W's answer to GET wtobWB43JournalRoute under WB-43: W
// mounts no merge-bot route, so its answer must be its router's 404 for a path under /api/v2
// (writeNoRoute, routes/router.go:1321-1330 at W). Any other answer fails naming the entry.
func wtobWB43JournalAbsence(status int, body []byte) (identifierBindingRecord, error) {
	want := map[string]any{"code": "NO_ROUTE", "error": "no route for GET " + wtobWB43JournalRoute, "hint": "GET /api/v2 lists every route"}
	var got any
	if status != http.StatusNotFound || json.Unmarshal(body, &got) != nil || !jsonEqualExact(got, want) {
		return identifierBindingRecord{}, fmt.Errorf("WB-43: W answered GET %s with %d (%d bytes, sha256 %s), where the entry holds W's router 404 NO_ROUTE alone, since W mounts no merge-bot route",
			wtobWB43JournalRoute, status, len(body), sha256HexString(string(body)))
	}
	return identifierBindingRecord{Path: "route:GET " + wtobWB43JournalRoute, Kind: "w-absence",
		Source: "WB-43: W mounts no merge-bot route, so not the journal of the merge_bot_merges rows its schema lacks (ee0fdefc9c, 9d2a3f77f6)"}, nil
}

// wtobWB43Records is a record of each of tables that WB-43 names, so that a B-to-H comparison of
// the merge bot's tables shows which entry covers W's lack of them.
func wtobWB43Records(tables []string) []identifierBindingRecord {
	var out []identifierBindingRecord
	for _, table := range slices.Sorted(slices.Values(tables)) {
		i := slices.IndexFunc(wtobWB43Migrations, func(m wtobWB43Migration) bool { return slices.Contains(m.tables, table) })
		if i >= 0 {
			out = append(out, identifierBindingRecord{Path: "table:" + table, Kind: "w-absence",
				Source: "WB-43: W's schema lacks the table (" + wtobWB43Migrations[i].commit + ", " + wtobWB43Migrations[i].file + ")"})
		}
	}
	return out
}

// wtobWB43DesignGateTables are WB-43's two design-gate tables, ee0fdefc9c's design_gate_publications
// (20261213172823) and 550aa6cfa5's design_gate_changes (20261217165231), which the harness
// captures on the routes that write design gates (identifierDesignGateWrites) and W's schema lacks.
var wtobWB43DesignGateTables = []string{"design_gate_changes", "design_gate_publications"}

// wtobWB43Answer takes each of WB-43's design-gate tables out of B's capture where W's capture lacks
// it, as W's schema does: whole where B's window changed none of its rows, and, on a design-gate
// write B answered 2xx, once its rows are B's writeDesignGates' (wtobWB43DesignGateRow,
// api/issue_design_gates.go:248-327 at B ccd91893). It also takes the publication B's PUT answers
// with out of B's answer (wtobWB43Publication). Any other row of those tables fails naming WB-43.
func wtobWB43Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	var published map[string]any
	for _, table := range wtobWB43DesignGateTables {
		rows, bHas := b.Tables[table]
		if _, wHas := w.Tables[table]; wHas || !bHas {
			continue
		}
		if len(rows) > 0 {
			row, err := wtobWB43DesignGateRow(c, b, table, rows)
			if err != nil {
				return fmt.Errorf("WB-43: B's %s: %w", table, err)
			}
			if table == "design_gate_publications" {
				published = row
			}
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-43", Side: 1, Table: table, WholeTable: true,
			Source: "WB-43: W's schema lacks the table, and B's rows are its design-gate write's"})
	}
	if identifierWToBRoute(c, http.MethodPut, "/api/v1/issues/{key}/design-gates") && wtobFxSucceeded(c.B) {
		out.Paths = append(out.Paths, wtobFxPath("WB-43", "$", wtobWB43Publication(published)))
	}
	return nil
}

// wtobWB43DesignGateRow holds B's rows of table, which W's schema lacks, to the design-gate write
// of c's request that B answered 2xx: PUT /api/v1/issues/{key}/design-gates, or PATCH
// /api/v2/issues/{key} naming design_gates (api/issue_patch.go:1055 at B ccd91893). The write
// upserts the issue's one design_gate_publications row (:309-320): published_at its
// clock_timestamp(), inside B's window; open null and open_present false for a writer that is not
// the issue's daemon; published_by an actor, the body's where it names one. It appends one
// design_gate_changes row of the issue, changed_at inside B's window, exactly where the record it
// leaves differs from the one it found (:291-296), which the harness's design-gate writes are where
// B's window changed a design_gates row of the issue. It answers the one row's after image.
func wtobWB43DesignGateRow(c *identifierWToBCase, b *identifierRequestEffectDelta, table string, rows []r4TableRow) (map[string]any, error) {
	var body map[string]any
	_ = json.Unmarshal(c.Request.Body, &body)
	_, gates := body["design_gates"]
	writes := identifierWToBRoute(c, http.MethodPut, "/api/v1/issues/{key}/design-gates") || identifierWToBRoute(c, http.MethodPatch, "/api/v2/issues/{key}") && gates
	issue, named := wtobFxParam(c.Request, "key")
	switch {
	case !writes || !named:
		return nil, fmt.Errorf("the window changed %d rows on %s %s, which writes no design gate", len(rows), c.Request.Method, c.Request.Pattern)
	case !wtobFxSucceeded(c.B):
		return nil, fmt.Errorf("the window changed %d rows on a design-gate write B answered %d", len(rows), c.B.Status)
	case len(rows) != 1:
		return nil, fmt.Errorf("the window changed %d rows, where a design-gate write writes one of its issue", len(rows))
	}
	row := rows[0]
	image := wtobFxImage(row, "after")
	inside := func(column string) bool {
		at, ok := wtobFxTime(image[column])
		return ok && b.Window.contains(at)
	}
	switch {
	case image == nil:
		return nil, fmt.Errorf("row %s was %s, where a design-gate write adds or upserts it", row.Key, wtobFxOperation(row))
	case wtobFxText(image["issue"]) != issue:
		return nil, fmt.Errorf("row %s names issue %s, not the request's %s", row.Key, wtobFxShownJSON(image["issue"]), issue)
	}
	if table == "design_gate_changes" {
		changed := slices.ContainsFunc(b.Tables["design_gates"], func(gate r4TableRow) bool {
			return wtobFxText(wtobFxRowImage(gate)["issue"]) == issue
		})
		switch {
		case wtobFxOperation(row) != "added":
			return nil, fmt.Errorf("row %s was %s, where a design-gate write appends one", row.Key, wtobFxOperation(row))
		case !changed:
			return nil, fmt.Errorf("row %s records a change of issue %s, whose design_gates rows the window did not change", row.Key, issue)
		case !inside("changed_at"):
			return nil, fmt.Errorf("row %s's changed_at %s is outside B's window", row.Key, wtobFxShownJSON(image["changed_at"]))
		}
		return image, nil
	}
	by, _ := image["published_by"].(map[string]any)
	actor, _ := body["actor"].(map[string]any)
	switch {
	case !inside("published_at"):
		return nil, fmt.Errorf("row %s's published_at %s is outside B's window", row.Key, wtobFxShownJSON(image["published_at"]))
	case image["open"] != nil || image["open_present"] != false:
		return nil, fmt.Errorf("row %s holds open %s and open_present %s, where a writer that is not the issue's daemon stores null and false",
			row.Key, wtobFxShownJSON(image["open"]), wtobFxShownJSON(image["open_present"]))
	case wtobFxText(by["kind"]) == "" || wtobFxText(by["id"]) == "":
		return nil, fmt.Errorf("row %s's published_by %s names no actor", row.Key, wtobFxShownJSON(image["published_by"]))
	case actor != nil && (wtobFxText(by["kind"]) != wtobFxText(actor["kind"]) || wtobFxText(by["id"]) != wtobFxText(actor["id"])):
		return nil, fmt.Errorf("row %s's published_by %s is not the body's actor %s", row.Key, wtobFxShownJSON(image["published_by"]), wtobFxShownJSON(body["actor"]))
	}
	return image, nil
}

// wtobWB43Publication takes open and published_at out of B's answer to PUT
// /api/v1/issues/{key}/design-gates, which W's answer lacks (issueDesignGates,
// api/issue_design_gates.go:66-71,177,186-187 at B ccd91893; :62-65 at W): open null, as published
// holds it, and published_at the same instant as published's published_at, the row B's window
// wrote. Where B's window wrote no publication row the members fail.
func wtobWB43Publication(published map[string]any) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		_, hasOpen := r["open"]
		_, hasAt := r["published_at"]
		if !hasOpen && !hasAt {
			return left, right, false, nil
		}
		_, wOpen := l["open"]
		_, wAt := l["published_at"]
		answered, ok := wtobFxTime(r["published_at"])
		row, rowOK := wtobFxTime(published["published_at"])
		switch {
		case wOpen || wAt:
			return nil, nil, false, errors.New("W's answer carries open or published_at, which W's design gates never answer")
		case published == nil:
			return nil, nil, false, errors.New("B answers a publication, and B's window wrote no design_gate_publications row")
		case r["open"] != nil:
			return nil, nil, false, fmt.Errorf("B's answer names open %s, where the row it wrote holds null", wtobFxShownJSON(r["open"]))
		case !ok || !rowOK || !answered.Equal(row):
			return nil, nil, false, fmt.Errorf("B's answer names published_at %s, not its row's %s", wtobFxShownJSON(r["published_at"]), wtobFxShownJSON(published["published_at"]))
		}
		o := maps.Clone(r)
		delete(o, "open")
		delete(o, "published_at")
		return left, o, false, nil
	}
}

func wtobWB43Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-48: W lacks two delivery migrations' columns ----

// wtobWB48Migrations are the migrations of WB-48's commits, each with the columns it adds to a
// delivery table W's schema holds without them.
var wtobWB48Migrations = []wtobWB43Migration{
	{"d6856e9e4f", "20261216202029_delivery_runs_jobs_complete_attempt.up.sql", nil, []string{"delivery_runs.jobs_complete_attempt"}},
	{"6be0106ab8", "20261215043907_delivery_pull_requests_head_repo.up.sql", nil,
		[]string{"delivery_pull_requests.attribution_head_repo", "delivery_pull_requests.attribution_gone_since", "delivery_pull_requests.attribution_retry_after"}},
}

// wtobWB48Columns is the columns of table that WB-48's migrations add.
func wtobWB48Columns(table string) []string {
	var out []string
	for _, m := range wtobWB48Migrations {
		for _, c := range m.columns {
			if t, column, _ := strings.Cut(c, "."); t == table {
				out = append(out, column)
			}
		}
	}
	return out
}

// wtobWB48Predict is the value WB-48 predicts for column of a B row whose image is row, from the
// row's other columns and never from column itself:
//   - jobs_complete_attempt: the row's run_attempt where its jobs were written for that attempt
//     (jobs_complete; delivery.UpsertRunJobs, delivery/store.go:865 at B), null otherwise, since a
//     run's write clears it with jobs_complete whenever run_attempt changes (:735-736);
//   - attribution_head_repo: null where B stored no attribution inputs for the row
//     (attribution_title_keys null), since B writes it with the inputs (delivery/store.go:363,449);
//   - attribution_gone_since and attribution_retry_after: null where the row's inputs are not
//     stale, the only rows a gone answer backs off (delivery.StoreGoneAttributionInputs,
//     delivery/store.go:438-439).
//
// A row in another state has no prediction the censuses recorded, and fails.
func wtobWB48Predict(column string, row map[string]any) (any, error) {
	switch column {
	case "jobs_complete_attempt":
		if row["jobs_complete"] == true {
			return row["run_attempt"], nil
		}
		return nil, nil
	case "attribution_head_repo":
		if row["attribution_title_keys"] == nil {
			return nil, nil
		}
		return nil, errors.New("a row whose attribution inputs B stored holds a head repository WB-48 predicts nothing for")
	case "attribution_gone_since", "attribution_retry_after":
		if row["attribution_inputs_stale"] != true {
			return nil, nil
		}
		return nil, errors.New("a row whose attribution inputs are stale holds a back-off WB-48 predicts nothing for")
	}
	return nil, fmt.Errorf("WB-48 names no column %s", column)
}

// wtobWB48Image permits, on a row image of table, B's columns of WB-48's migrations that W's image
// lacks, each at its predicted value (wtobWB48Predict). W's image holding one, or B's lacking one,
// contradicts the two schemas the entry names, and fails.
func wtobWB48Image(table string) func(left, right any) (any, any, bool, error) {
	columns := wtobWB48Columns(table)
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		o := maps.Clone(r)
		for _, column := range columns {
			if _, wHas := l[column]; wHas {
				return nil, nil, false, fmt.Errorf("W's %s row holds %s, a column W's schema lacks", table, column)
			}
			v, bHas := r[column]
			if !bHas {
				return nil, nil, false, fmt.Errorf("B's %s row lacks %s, a column B's schema adds", table, column)
			}
			want, err := wtobWB48Predict(column, r)
			if err != nil {
				return nil, nil, false, fmt.Errorf("%s.%s: %w", table, column, err)
			}
			if !jsonEqualExact(v, want) {
				return nil, nil, false, fmt.Errorf("B's %s.%s is %s, where WB-48 predicts %s", table, column, wtobFxShownJSON(v), wtobFxShownJSON(want))
			}
			delete(o, column)
		}
		return left, o, false, nil
	}
}

// wtobWB48Answer permits, in a window's before and after images of delivery_runs and
// delivery_pull_requests rows, B's columns of WB-48's migrations (wtobWB48Image).
func wtobWB48Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	_, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	for _, table := range []string{"delivery_runs", "delivery_pull_requests"} {
		for _, image := range []string{"before", "after"} {
			if slices.ContainsFunc(b.Tables[table], func(row r4TableRow) bool { return wtobFxImage(row, image) != nil }) {
				out.Paths = append(out.Paths, wtobFxPath("WB-48", "table:"+table+"[*]."+image, wtobWB48Image(table)))
			}
		}
	}
	return nil
}

func wtobWB48Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-44: a plan's tasks carry their attesters ----

// identifierWB44Routes are the writes that answer a plan record (model.PlanRecord at B).
var identifierWB44Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/plans/{id}"}, {http.MethodPut, "/api/v2/issues/{key}/plans/{id}"},
}

// wtobWB44Cut is both plan records with each task's attesters taken out of B's, where W's tasks
// lack the member and B's hold it null, as B records a plan whose write named no attester
// (model.PlanTask.Attesters, model/model.go:4712 at B, from fd27d708 #11138), and each path it cut.
// A task that names an attester, a task count of its own, or the member on W is outside the entry.
func wtobWB44Cut(left, right any) (map[string]any, map[string]any, []string, error) {
	w, wOK := left.(map[string]any)
	b, bOK := right.(map[string]any)
	if !wOK || !bOK {
		return nil, nil, nil, fmt.Errorf("WB-44 requires both plan records, got left=%T right=%T", left, right)
	}
	wTasks, wOK := w["tasks"].([]any)
	bTasks, bOK := b["tasks"].([]any)
	if !wOK || !bOK || len(wTasks) != len(bTasks) {
		return nil, nil, nil, errors.New("WB-44 requires both plan records to hold their tasks, as many on each side")
	}
	tasks := make([]any, len(bTasks))
	var paths []string
	for i := range bTasks {
		wTask, wOK := wTasks[i].(map[string]any)
		bTask, bOK := bTasks[i].(map[string]any)
		if !wOK || !bOK {
			return nil, nil, nil, fmt.Errorf("WB-44 requires task %d of both plan records as an object", i)
		}
		if _, has := wTask["attesters"]; has {
			return nil, nil, nil, fmt.Errorf("WB-44 requires W's task %d to lack attesters", i)
		}
		if value, has := bTask["attesters"]; !has || value != nil {
			return nil, nil, nil, fmt.Errorf("WB-44 requires B's task %d to carry attesters null: a plan that names an attester is outside the entry", i)
		}
		tasks[i] = wtobWithout(bTask, "attesters")
		paths = append(paths, fmt.Sprintf("$.tasks[%d].attesters", i))
	}
	cut := maps.Clone(b)
	cut["tasks"] = tasks
	return w, cut, paths, nil
}

// wtobWB44Answer permits B's plan record answer, and the answer a fresh key keeps of it, to carry
// each task's attesters null where W's tasks carry none; every other member compares as it is, and
// the answer's Content-Length follows from the bodies so compared.
func wtobWB44Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeObject || !wtobOnRoutes(c, identifierWB44Routes) {
		return nil
	}
	rule := wtobRule("WB-44")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, b, paths, err := wtobWB44Cut(left, right)
		if err != nil {
			return nil, nil, false, err
		}
		for _, path := range paths {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "compat", Source: "WB-44"})
		}
		return w, b, false, nil
	}
	out.Answer = append(out.Answer, rule)
	key, _, b, ok := wtobKeyRows(c)
	if !ok || c.Origin != wtobReplayFresh || b["response"] == nil {
		return nil
	}
	at := wtobKeyPath(key, "response")
	stored := wtobRule("WB-44")
	stored.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lStored, lOK := left.(map[string]any)
		rStored, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("WB-44 stored answers must be decoded on both sides, got left=%T right=%T", left, right)
		}
		_, rJSON, paths, err := wtobWB44Cut(lStored["json"], rStored["json"])
		if err != nil {
			return nil, nil, false, fmt.Errorf("stored answer: %w", err)
		}
		raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
		if !isRaw {
			return nil, nil, false, errors.New("WB-44 requires B's stored answer as JSON bytes")
		}
		cut := []byte(raw)
		for _, path := range paths {
			if cut, _, err = identifierCutMember(cut, path); err != nil {
				return nil, nil, false, fmt.Errorf("WB-44 stored answer: %w", err)
			}
		}
		newRight := maps.Clone(rStored)
		newRight["json"], newRight["raw"] = rJSON, identifierRawJSONBytes(cut)
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-44"})
		return lStored, newRight, false, nil
	}
	out.Paths = append(out.Paths, identifierWToBPathRule{At: at, Rule: stored})
	return nil
}

func wtobWB44Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobFxMissingStreams takes B's missing_streams out of a /healthz answer whose W copy lacks it,
// where B's value is [].
func wtobFxMissingStreams(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	v, has := r["missing_streams"]
	if _, wHas := l["missing_streams"]; !has || wHas {
		return left, right, false, nil
	}
	if streams, ok := v.([]any); !ok || len(streams) != 0 {
		text, _ := json.Marshal(v)
		return nil, nil, false, fmt.Errorf("B's missing_streams is %s, where the entry permits only [], the notification stream found", text)
	}
	o := maps.Clone(r)
	delete(o, "missing_streams")
	return left, o, false, nil
}

// identifierRedactedKey is key as a failure names it: a key holding a CR by its length alone.
func identifierRedactedKey(key string) string {
	if strings.ContainsRune(key, '\r') {
		return fmt.Sprintf("<a %d-byte key that holds a CR>", len(key))
	}
	return key
}

// ---- WB-45: B's commit refusals state a SHA-256 repository's 64 digits ----

// identifierWB45Routes are the step commit writes whose refusal of a value that is no commit W and
// B print with their own rule words (workflowstore/write.go:441 at W, :602 at B).
var identifierWB45Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/commit-set"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set"},
}

// wtobWB45WWords is W's commitRule (workflowstore/write.go:44 at W). wtobWB45BWords is B's,
// commitid.Words, which 2d7ace91a9 (#10204) makes contracts.CommitIDRule
// (internal/contracts/generated.go:697 at B ccd91893); it is held here as a value, so that a change
// of B's words fails the entry rather than moving it.
const (
	wtobWB45WWords = "40 lowercase hexadecimal digits"
	wtobWB45BWords = "40 lowercase hex characters, or 64 for a SHA-256 repository"
)

// wtobWB45Refused is the field of a commit-set body that W and B each refuse as no commit, and its
// value: the first of start_commit and end_commit that is set and is not 40 lowercase hex digits
// on W, nor 40 or 64 on B. It is false where the two would refuse different fields, or none.
func wtobWB45Refused(body []byte) (field, value string, ok bool) {
	var in map[string]any
	if json.Unmarshal(body, &in) != nil {
		return "", "", false
	}
	hex := func(s string, n int) bool {
		return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
	}
	first := func(commit func(string) bool) (string, string) {
		for _, name := range []string{"start_commit", "end_commit"} {
			if v, _ := in[name].(string); v != "" && !commit(v) {
				return name, v
			}
		}
		return "", ""
	}
	field, value = first(func(s string) bool { return hex(s, 40) })
	bField, _ := first(func(s string) bool { return hex(s, 40) || hex(s, 64) })
	return field, value, field != "" && field == bField
}

// wtobWB45StepInput is what each build's refusal of a commit-set value writes before its own words:
// refusal's "%w: %s" (workflowstore/write.go:613-614 at W, :802-803 at B) of ErrStepInput, "step
// input" (workflowstore.go:155 at W, :185 at B).
const wtobWB45StepInput = "step input: "

// wtobWB45Text is the refusal of field's value, quoted, under a side's rule words, as each build writes
// it (refusal(ErrStepInput, "%s %q is not a commit: %s"), workflowstore/write.go:441 at W, :602 at B).
func wtobWB45Text(field, quoted, words string) string {
	return wtobWB45StepInput + field + " " + quoted + " is not a commit: " + words
}

// wtobWB45Swapped is right, B's refusal text of field, with B's rule words written as W's, where
// left is W's exact text for value and right B's: the same value as %q writes it, or, in a W-to-H
// comparison where the value holds a lone CR, the words the head names such a value by, which the
// case's own permission then judges.
func wtobWB45Swapped(mode identifierComparisonMode, field, value, left, right string) (string, error) {
	if left != wtobWB45Text(field, strconv.Quote(value), wtobWB45WWords) {
		return "", fmt.Errorf("WB-45 requires W's refusal of %s to be W's text, ending in W's rule words %q", field, wtobWB45WWords)
	}
	shown := strconv.Quote(value)
	if mode == compareWToH && r4StringHoldsLoneCR(value) {
		shown = strconv.Quote(r4LoneCRWords)
	}
	if right != wtobWB45Text(field, shown, wtobWB45BWords) {
		return "", fmt.Errorf("WB-45 requires B's refusal of %s to be B's text, W's with W's rule words written as B's %q", field, wtobWB45BWords)
	}
	return wtobWB45Text(field, shown, wtobWB45WWords), nil
}

// wtobWB45Answer permits B's 400 STEP_INPUT refusal of a commit-set value that is no commit to
// state B's rule words where W's states W's, and nothing else: the error is W's with those words
// alone changed, in W-to-B B's body is W's bytes with them changed and its Content-Length W's plus
// their difference, and the copy a fresh key stores holds the same change in its JSON and bytes.
func wtobWB45Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusal || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh || !wtobOnRoutes(c, identifierWB45Routes) ||
		c.W.Status != http.StatusBadRequest || c.B.Status != http.StatusBadRequest {
		return nil
	}
	field, value, ok := wtobWB45Refused(c.Request.Body)
	if !ok {
		return nil
	}
	errorOf := func(v any) (map[string]any, string) {
		obj, _ := v.(map[string]any)
		text, _ := obj["error"].(string)
		return obj, text
	}
	rule := wtobRule("WB-45")
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		_, lText := errorOf(left)
		r, rText := errorOf(right)
		swapped, err := wtobWB45Swapped(cfg.Mode, field, value, lText, rText)
		if err != nil {
			return nil, nil, false, err
		}
		r = maps.Clone(r)
		r["error"] = swapped
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.error", Kind: "compat", Source: "WB-45"})
		return left, r, false, nil
	}
	if c.Mode == compareWToB {
		delta := len(wtobWB45BWords) - len(wtobWB45WWords)
		rule.WireCheck = func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
			want := bytes.Replace(left.Body, []byte(wtobWB45WWords), []byte(wtobWB45BWords), 1)
			if bytes.Count(left.Body, []byte(wtobWB45WWords)) != 1 || !bytes.Equal(right.Body, want) {
				return fmt.Errorf("WB-45 requires B's %d-byte refusal to be W's %d bytes with W's rule words written as B's, %d bytes longer", len(right.Body), len(left.Body), delta)
			}
			return nil
		}
		rule.HeaderChecks["Content-Length"] = wtobHeader("WB-45", "Content-Length", []string{strconv.Itoa(len(c.W.Body))}, []string{strconv.Itoa(len(c.W.Body) + delta)})
	}
	out.Answer = append(out.Answer, rule)
	key, _, b, ok := wtobKeyRows(c)
	if !ok || c.Origin != wtobReplayFresh || b["response"] == nil {
		return nil
	}
	at := wtobKeyPath(key, "response")
	stored := wtobRule("WB-45")
	stored.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lStored, lOK := left.(map[string]any)
		rStored, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("WB-45 stored answers must be decoded on both sides, got left=%T right=%T", left, right)
		}
		_, lText := errorOf(lStored["json"])
		rJSON, rText := errorOf(rStored["json"])
		swapped, err := wtobWB45Swapped(cfg.Mode, field, value, lText, rText)
		if err != nil {
			return nil, nil, false, fmt.Errorf("stored answer: %w", err)
		}
		raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
		if !isRaw || bytes.Count(raw, []byte(wtobWB45BWords)) != 1 {
			return nil, nil, false, fmt.Errorf("WB-45 requires B's stored answer as JSON bytes that state B's rule words once")
		}
		rJSON = maps.Clone(rJSON)
		rJSON["error"] = swapped
		newRight := maps.Clone(rStored)
		newRight["json"], newRight["raw"] = rJSON, identifierRawJSONBytes(bytes.Replace(raw, []byte(wtobWB45BWords), []byte(wtobWB45WWords), 1))
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-45"})
		return lStored, newRight, false, nil
	}
	out.Paths = append(out.Paths, identifierWToBPathRule{At: at, Rule: stored})
	return nil
}

func wtobWB45Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-49: W lacks the kept backlink counts' tables ----

// wtobWB49Schema is WB-49's family, the kept backlink counts' tables, which 848e8ab9fd (#10660)
// adds in one migration and which W's schema lacks.
var wtobWB49Schema = wtobSchemaEntry{id: "WB-49", family: []string{"backlink_"}, migrations: []wtobWB43Migration{
	{"848e8ab9fd", "20261221015400_backlink_counts.up.sql", []string{"backlink_counts", "backlink_marks", "backlink_pending", "backlink_count_epochs"}, nil},
}}

// wtobWB49Judge is WB-49's judge of W's schema against B's (wtobSchemaJudge).
func wtobWB49Judge(mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	return wtobSchemaJudge(wtobWB49Schema, mode, w, b)
}

// wtobWB49Answer takes out of B's side each of WB-49's tables that every effect snapshot compares
// (defaultSnapshotTables) and W's window lacks, where B's holds it: W's snapshot reads no table
// its schema lacks (captureEffectTables), and W's migration set lacks the table (wtobWB49Judge).
func wtobWB49Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	for _, m := range wtobWB49Schema.migrations {
		for _, table := range m.tables {
			_, wHas := w.Tables[table]
			_, bHas := b.Tables[table]
			if wHas || !bHas {
				continue
			}
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-49", Side: 1, Table: table, WholeTable: true,
				Source: "WB-49: W's schema lacks the table (" + m.commit + ", " + m.file + ")"})
		}
	}
	return nil
}

func wtobWB49Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-50: the agreement write W has no route for ----

// wtobWB50Pattern is the route B's 119e7ee128 (#7417) adds and W's router does not mount.
const wtobWB50Pattern = "/api/v1/asks/{id}/agreement"

// wtobWB50Answer holds W's answer of PUT /api/v1/asks/{id}/agreement to exactly the router's 404:
// its body (identifierWToBRouterNotFound), Content-Type application/json, the index Link, no Vary,
// and no row, event, call or counter; anything else on W is an error naming it. B's side is held to
// its agreement write (putAnswerAgreement, api/answer_agreements.go:60-66,69,185-210,257-275 at B
// ccd91893): its answer is wtobWB50BAnswer's, its Vary WB-9d's two lines, a 200's window adds
// exactly the one answer_agreements row of the ask and answer the request names and a 403's none,
// and a broker token spends its one DPoP proof and introspection (wtobFxBrokerProof). Only those
// are taken out of B's side; every other B row, call, counter and header stays compared. W's schema
// lacks the table (20261206012053_answer_agreements.up.sql, 119e7ee128), so W's snapshot reads none
// (captureEffectTables): where B's window holds the table and W's does not, B's table goes whole,
// once its rows are those.
func wtobWB50Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPut, wtobWB50Pattern) {
		return nil
	}
	w, b := c.W.RequestEffects, c.B.RequestEffects
	switch {
	case !identifierWToBRouterNotFound(c.W):
		return fmt.Errorf("WB-50: W's answer is %d %s, not the router's 404", c.W.Status, c.W.Body)
	case !slices.Equal(c.W.Header.Values("Content-Type"), []string{"application/json"}):
		return fmt.Errorf("WB-50: W's router 404 has Content-Type %q", c.W.Header.Values("Content-Type"))
	case len(c.W.Header.Values("Vary")) > 0:
		return fmt.Errorf("WB-50: W's router 404 carries Vary %q", c.W.Header.Values("Vary"))
	case !slices.Equal(c.W.Header.Values("Link"), []string{wtobLinkV1Index}):
		return fmt.Errorf("WB-50: W's router 404 carries Link %q, not the index's", c.W.Header.Values("Link"))
	case !identifierRequestEffectsObserved(w) || !identifierRequestEffectsObserved(b):
		return errors.New("WB-50: a side's request effects were not observed")
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		if rows := w.Tables[table]; len(rows) > 0 {
			return fmt.Errorf("WB-50: W's router 404 changed %s row %s", table, rows[0].Key)
		}
	}
	for _, log := range slices.Sorted(maps.Keys(w.Calls)) {
		if n := len(w.Calls[log]); n > 0 {
			return fmt.Errorf("WB-50: W's router 404 made %d %s calls", n, log)
		}
	}
	for _, probe := range slices.Sorted(maps.Keys(w.Probes)) {
		if n := w.Probes[probe]; n != 0 {
			return fmt.Errorf("WB-50: W's router 404 moved counter %s by %d", probe, n)
		}
	}
	want, err := wtobWB50BAnswer(c)
	if err != nil {
		return fmt.Errorf("WB-50: %w", err)
	}
	marks, bHas := b.Tables["answer_agreements"]
	_, wHas := w.Tables["answer_agreements"]
	whole := bHas && !wHas
	switch {
	case c.B.Status != http.StatusOK && len(marks) > 0:
		return fmt.Errorf("WB-50: B's refusal changed answer_agreements row %s", marks[0].Key)
	case c.B.Status == http.StatusOK:
		added := wtobFxAdded(b, "answer_agreements")
		if len(added) != 1 || len(marks) != 1 {
			return fmt.Errorf("WB-50: B's window changed %d answer_agreements rows, where its agreement adds one", len(marks))
		}
		image := wtobFxImage(added[0], "after")
		mark, _ := want.(map[string]any)
		if wtobFxText(image["ask_id"]) != wtobFxText(mark["ask_id"]) || wtobFxText(image["answer_event_id"]) != wtobFxText(mark["answer_event_id"]) {
			return fmt.Errorf("WB-50: B's answer_agreements row marks ask %v answer %v, not the ask and answer the request names", image["ask_id"], image["answer_event_id"])
		}
		if !whole {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-50", Source: "B's agreement mark", Side: 1, Table: "answer_agreements", Rows: []string{added[0].Key}})
		}
	}
	if whole {
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-50", Source: "WB-50: W's schema lacks the table (119e7ee128, 20261206012053_answer_agreements.up.sql)",
			Side: 1, Table: "answer_agreements", WholeTable: true})
	}
	if c.Request.Credential == credBrokerPerson {
		if err := wtobFxBrokerProof("WB-50", c, b, out); err != nil {
			return fmt.Errorf("WB-50: %w", err)
		}
	}
	rule := wtobRule("WB-50")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: c.B.Status}
	rule.UnwrapBody = func(_, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		got, _ := right.(map[string]any)
		if mark, ok := want.(map[string]any); ok && got != nil && c.B.Status == http.StatusOK {
			at, err := time.Parse(time.RFC3339Nano, wtobFxText(got["agreed_at"]))
			if err != nil || !c.B.Window.contains(at) {
				return nil, nil, false, fmt.Errorf("WB-50 requires B's agreed_at inside B's window, got %s", wtobFxShownJSON(got["agreed_at"]))
			}
			mark = maps.Clone(mark)
			mark["agreed_at"] = got["agreed_at"]
			want = mark
		}
		if !jsonEqualExact(right, want) {
			return nil, nil, false, fmt.Errorf("WB-50 requires B's answer to be %s", wtobFxShownJSON(want))
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-50"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-50", "Vary", nil, wtobVaryLines)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB50Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB50BAnswer is the answer B's agreement write gives the case's request, agreed_at aside: the
// 200 mark of the ask and answer the body names, agreed, its through_token the request's maker
// (agreementToken, api/answer_agreements.go:263-275 at B ccd91893) - a broker token's own session,
// or a personal token's name beside the request's session parameter trimmed, which it leaves out
// where that is empty - and a known audience of no event; or, where a broker token's session
// parameter names another session, 403 ACTOR_SESSION_MISMATCH with WB-9a's text.
func wtobWB50BAnswer(c *identifierWToBCase) (any, error) {
	session, named := wtobFxQuery(c.Request, "session")
	trimmed := strings.TrimSpace(session)
	switch {
	case c.B.Status == http.StatusForbidden && c.Request.Credential == credBrokerPerson && named && trimmed != c.Request.ProvedSession:
		return wtobNormalJSON(map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobSessionParamText})
	case c.B.Status != http.StatusOK:
		return nil, fmt.Errorf("B's answer is %d, where its agreement answers 200, or 403 ACTOR_SESSION_MISMATCH to a broker token naming another session", c.B.Status)
	}
	var body struct {
		AnswerEventID *json.Number `json:"answer_event_id"`
		Agreed        *bool        `json:"agreed"`
	}
	if json.Unmarshal(c.Request.Body, &body) != nil || body.AnswerEventID == nil || body.Agreed == nil || !*body.Agreed {
		return nil, errors.New("the request names no answer_event_id it agrees with, which the entry states no answer for")
	}
	ask, _ := wtobFxParam(c.Request, "id")
	through := map[string]any{}
	switch c.Request.Credential {
	case credBrokerPerson:
		through["session"] = c.Request.ProvedSession
	case credPersonalPerson:
		through["token_name"] = "idref-person"
		if token, ok := wtobFxPresentedToken(c); ok {
			through["token_name"] = token.Name
		}
		if trimmed != "" {
			through["session"] = trimmed
		}
	default:
		return nil, fmt.Errorf("B's agreement through a %s credential names a maker the entry does not state", c.Request.Credential)
	}
	return wtobNormalJSON(map[string]any{"ask_id": ask, "answer_event_id": *body.AnswerEventID, "agreed": true, "agreed_at": nil, "through_token": through,
		"write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": []any{}}})
}
