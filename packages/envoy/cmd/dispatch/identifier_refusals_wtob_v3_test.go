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

func wtobInterestReadsFailed(c *identifierWToBCase) bool {
	return c.Fixture.InterestReadsFailed[c.Answer]
}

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

func wtobSessionOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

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

func wtobHeldRoleAttempt(c *identifierWToBCase, item expectedRecipientItem) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleClaimed || r.Holder == "" || item.Kind != "role" || item.ID != r.Role || item.State != "attempted" ||
		item.SessionID == nil || *item.SessionID != r.Holder || len(item.Attempts) != 1 {
		return false
	}
	a := item.Attempts[0]
	return a.Target == "role:"+r.Role && a.SessionID != nil && *a.SessionID == r.Holder && a.State == "pending" && !a.Kept && a.Attempt == 1
}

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

func wtobDirectReplyReplay(c *identifierWToBCase, want expectedWriteRecipients) bool {
	person := wtobRootAuthor(c.Fixture.DirectRoot)
	return person != "" && want.Known && len(want.EventIDs) > 0 && len(want.Items) == 1 && wtobPersonItem(want.Items[0]) && want.Items[0].ID == person
}

func wtobIssueReplyReplay(c *identifierWToBCase, want expectedWriteRecipients) bool {
	root := c.Fixture.IssueRoot
	return root != nil && root.Author != "" && want.Known && len(want.EventIDs) == 1 && len(want.Items) == 1 &&
		wtobPersonItem(want.Items[0]) && want.Items[0].ID == root.Author
}

func wtobIssueReplySubjects(root identifierWToBIssueRoot) []string {
	return []string{
		wtobFxIssueSubjectPrefix + root.Issue + "." + root.Event,
		wtobFxIssueSubjectPrefix + root.Project + "." + root.Issue + "." + root.Event,
	}
}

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

var wtobWB9dPatterns = []string{"/api/v1/me/agreements"}

const wtobWB9dEmptyPage = `{"rows":[],"total":0,"limit":50,"offset":0}`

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

func wtobFxShownJSON(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(text)
}

var wtobWB12eTypes = []string{"subscription.remove_requested", "subscription.removed"}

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

const (
	wtobWB24AgentW     = "Go-http-client/1.1"
	wtobWB24AgentB     = "go-github/v93.0.0"
	wtobWB24APIVersion = "2022-11-28"
)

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

var wtobWB24URI = regexp.MustCompile(`https?://[^\s"]+`)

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

func wtobWB24URINames(text string, _ int) bool {
	return slices.ContainsFunc(wtobWB24URIs(text), func(at [2]int) bool { return strings.Contains(text[at[0]:at[1]], "?") })
}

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

const wtobWB27RankOrder = "one_board_order"

type wtobFxRankSide struct {
	added        map[string]int64
	written      map[string]bool
	standing     map[string]int64
	settings     map[string]string
	settingsRead bool
	created      map[string]bool
	lastSeq      map[string]int64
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

func (s wtobFxRankSide) setting(project string) (string, bool) {
	if order, ok := s.settings[project]; ok {
		return order, true
	}
	return "priority_first", s.settingsRead
}

func wtobFxProjectOf(event, object map[string]any) string {
	if event != nil {
		payload, _ := event["payload"].(map[string]any)
		return wtobFxText(payload["key"])
	}
	return wtobFxText(object["key"])
}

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

const identifierHeldWakeLog = "held-wake"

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

var identifierWB33Routes = []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}

var wtobWB33Tables = []string{"broadcasts", "events", "graph_nodes", "graph_tuples", "message_block_state", "message_blocks",
	"message_deliveries", "messages", "search_term_queue", "text_trees"}

func wtobWB33Refusal(id string) []byte {
	text, err := json.Marshal(map[string]string{"code": "BROADCAST_INPUT",
		"error": fmt.Sprintf("session_ids holds %q, which is no session id Dispatch sends to: letters, digits, '-' and '_' only", id)})
	if err != nil {
		panic(err)
	}
	return append(text, '\n')
}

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

func wtobFxProjectCreated(event map[string]any) bool {
	return event != nil && wtobFxText(event["type"]) == "project.created"
}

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

func wtobFxWindowDeltas(obs r4Observation) []*identifierRequestEffectDelta {
	var out []*identifierRequestEffectDelta
	for _, name := range slices.Sorted(maps.Keys(obs.Answers)) {
		out = append(out, obs.Answers[name].RequestEffects)
	}
	return out
}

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

func wtobWB34Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, _, _ := wtobFxObserved(c)
	swapped := *c
	swapped.W, swapped.B = c.B, c.W
	var rules identifierWToBRules
	err := wtobFxProjectRankOrder(wtobFxRankSideOf(c.LeftAfter, w)).answer(&swapped, &rules)
	out.Paths = append(out.Paths, wtobFxSwapped(rules.Paths)...)
	return err
}

func wtobWB34Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	swapped := *c
	swapped.W, swapped.B = c.B, c.W
	var rules identifierWToBRules
	err := wtobFxProjectRankOrder(wtobFxRankSideOf(c.LeftAfter, wtobFxWindowDeltas(c.W)...)).observation(&swapped, &rules)
	out.Paths = append(out.Paths, wtobFxSwapped(rules.Paths)...)
	return err
}

var wtobFxProjectVisibility = wtobFxStamped{
	entry: "WB-35", member: "visibility", want: `"public" on a project.created`,
	value:  func(event map[string]any, v any) bool { return v == "public" && wtobFxProjectCreated(event) },
	object: func(map[string]any) bool { return false },
	event:  func(kind string) bool { return kind == "project.created" },
}

func wtobWB35Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return wtobFxProjectVisibility.answer(c, out)
}

func wtobWB35Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxProjectVisibility.observation(c, out)
}

var wtobWB36Words = []wtobWB36Wording{
	{regexp.MustCompile(`page (?P<page>\d+) \(after 3 attempts\): `), regexp.MustCompile(`list workflow runs \(page (?P<page>\d+)\): `), "page ${page} (after 3 attempts): ", false},
	{regexp.MustCompile(`page (?P<page>\d+): mint installation token: `), regexp.MustCompile(`mint installation token for workflow runs \(page (?P<page>\d+)\): `), "page ${page}: mint installation token: ", false},
	{regexp.MustCompile(`decode page (?P<page>\d+): `), regexp.MustCompile(`decode workflow runs \(page (?P<page>\d+)\): `), "decode page ${page}: ", false},
	{regexp.MustCompile(`list jobs of [^:]+? \(page (?P<page>\d+)\): workflow run not found or gone: `),
		regexp.MustCompile(`workflow run not found or gone: (?P<step>list jobs of [^:]+? \(page (?P<page>\d+)\): )`), "${step}workflow run not found or gone: ", false},
	{regexp.MustCompile(`page after (?P<page>"(?:[^"\\]|\\.)*") \(after 3 attempts\): `), regexp.MustCompile(`page after (?P<page>"(?:[^"\\]|\\.)*"): `), "page after ${page} (after 3 attempts): ", true},
}

type wtobWB36Wording struct {
	w, b   *regexp.Regexp
	asW    string
	shared bool
}

func wtobWB36Names(text string, side int) bool {
	return slices.ContainsFunc(wtobWB36Words, func(words wtobWB36Wording) bool {
		return []*regexp.Regexp{words.w, words.b}[side].MatchString(text)
	})
}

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

type wtobWB36Page struct {
	page string
	own  bool
}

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

func wtobFxMemberAt(v any, path string) any {
	for _, name := range strings.Split(strings.TrimPrefix(path, "$"), ".")[1:] {
		obj, _ := v.(map[string]any)
		v = obj[name]
	}
	return v
}

var wtobWB36BodyPlaces = []string{"$.last_error", "$.freshness.last_error", "$.measures.freshness.last_error", "$.github.delivery_reconcile.cause",
	"$.body.freshness.last_error", "$.body.measures.freshness.last_error"}

var wtobWB36WindowPlaces = [][2]string{{"delivery_settings", "last_error"}, {"github_read_attempts", "cause"}, {"delivery_runs", "jobs_unfetchable_reason"}}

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

var wtobWB36Columns = map[string]string{
	"delivery_settings": "last_error", "github_read_attempts": "cause", "healthz": "cause", "pass_log": "error",
	"diagnostics": "text", "named": "cause", "freshness_notify": "last_error", "live_frame": "freshness.last_error",
	"backfill_log": "error", "delivery_runs": "jobs_unfetchable_reason",
}

var wtobWB36Streams = []string{"error-log", "pass-log", "backfill-log", "loop-log"}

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

var (
	wtobWB36SizeCapW = regexp.MustCompile(`(?P<method>[A-Z]+) (?P<uri>https?://[^\s"]+?): GitHub response body exceeds the (?P<limit>\d+)-byte limit`)
	wtobWB36SizeCapB = regexp.MustCompile(`GitHub response body of (?P<endpoint>[A-Z]+ \S+) exceeds the (?P<limit>\d+)-byte limit`)
)

var wtobWB36SizeCapEndpoints = []struct {
	path     *regexp.Regexp
	template string
}{
	{regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/[^/]+/runs$`), "/repos/{owner}/{repo}/actions/workflows/{id}/runs"},
}

func wtobWB36SizeCapNames(text string, side int) bool {
	if side == 0 {
		return wtobWB36SizeCapW.MatchString(text)
	}
	return wtobWB36SizeCapB.MatchString(text) || wtobWB36SizeCapW.MatchString(text)
}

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

var (
	wtobWB36PRGoneW = regexp.MustCompile(`^fetch (\S+) PR #(\d+): pull request not found or gone \(status (\d+)\)$`)
	wtobWB36PRGoneB = regexp.MustCompile(`^fetch \S+ PR #\d+: pull request not found or gone: status \d+`)
)

func wtobWB36PRNames(text string, side int) bool {
	if side == 0 {
		return wtobWB36PRGoneW.MatchString(text)
	}
	return wtobWB36PRGoneB.MatchString(text)
}

func wtobWB36PRAnswers(tables map[string][]r4TableRow) []r4TableRow {
	var out []r4TableRow
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		if name[strings.LastIndex(name, "|")+1:] == "github_answers" {
			out = append(out, tables[name]...)
		}
	}
	return out
}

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

func wtobWB39Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !strings.EqualFold(c.Request.Method, http.MethodGet) || c.Request.Pattern != "/healthz" && c.Request.Path != "/healthz" {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-39", "$", wtobFxMissingStreams))
	return nil
}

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

const wtobWB39Stream = "ENVOY_NOTIFICATIONS"

const wtobFxMetricsStream = "metrics"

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

type wtobFxMetricSample struct {
	name   string
	labels map[string]string
	value  string
}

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

func wtobFxOneOf(values ...string) func(string) bool {
	return func(v string) bool { return slices.Contains(values, v) }
}

func wtobFxLabelText(labels map[string]string) string {
	pairs := make([]string, 0, len(labels))
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		pairs = append(pairs, name+"="+strconv.Quote(labels[name]))
	}
	return strings.Join(pairs, ",")
}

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

var wtobWB40Callers = []string{"api", "proxy", "results", "rate_reading", "ci_verify", "webhook_intake",
	"webhook_redelivery", "architecture_import", "delivery_reconcile", "ci_reconcile",
	"merge_bot", "merge_window", "merge_group_cancel", "parent_pull_requests", "merge_state", "other"}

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

func wtobWB40Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxMetricTakeOut(c, out, "WB-40", "the series of B's calls to GitHub", wtobWB40Families, wtobFxMetricShape(wtobWB40Families))
}

var wtobWB41Families = []wtobFxMetricFamily{
	{name: "envoy_dispatch_http_request_duration_seconds", histogram: true, labels: map[string]func(string) bool{
		"method": wtobFxOneOf("DELETE", "GET", "HEAD", "PATCH", "POST", "PUT", "other"),
		"route":  func(route string) bool { return wtobFxMountedRoutes()[route] },
		"code":   wtobFxOneOf("1xx", "2xx", "3xx", "4xx", "5xx"),
	}},
}

var wtobFxMountedRoutes = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{"unmatched": true, "refused": true}
	for _, route := range api.DeclaredRoutes() {
		out[route.Pattern] = true
	}
	return out
})

func wtobWB41Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB41Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxMetricTakeOut(c, out, "WB-41", "the series of B's time for each request", wtobWB41Families, wtobFxMetricShape(wtobWB41Families))
}

const wtobWB42TreeVersion = 8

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
	if _, read := b.Tables["text_trees"]; read {
		takeOut.Rows = keys
	} else {
		takeOut.WholeTable = true
	}
	out.TakeOuts = append(out.TakeOuts, takeOut)
	return nil
}

func wtobWB42Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

type wtobWB43Migration struct {
	commit, file    string
	tables, columns []string
}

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

type wtobMigrationSet struct {
	Commit     string
	Migrations map[string]wtobMigrationStatements
}

type wtobMigrationStatements struct {
	Creates, Drops, Adds []string
}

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

type wtobSchemaEntry struct {
	id         string
	family     []string
	migrations []wtobWB43Migration
}

func (e wtobSchemaEntry) holds(absence string) bool {
	table, _, _ := strings.Cut(absence, ".")
	return slices.ContainsFunc(e.family, func(prefix string) bool { return strings.HasPrefix(table, prefix) })
}

var wtobWB43Schema = wtobSchemaEntry{id: "WB-43", family: []string{"merge_bot_", "merge_window_", "pull_request_window_", "design_gate"}, migrations: wtobWB43Migrations}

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

func wtobWB43Judge(mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	return wtobSchemaJudge(wtobWB43Schema, mode, w, b)
}

const wtobWB43JournalRoute = "/api/v2/merge-bot/journal"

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

var wtobWB43DesignGateTables = []string{"design_gate_changes", "design_gate_publications"}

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

var wtobWB48Migrations = []wtobWB43Migration{
	{"d6856e9e4f", "20261216202029_delivery_runs_jobs_complete_attempt.up.sql", nil, []string{"delivery_runs.jobs_complete_attempt"}},
	{"6be0106ab8", "20261215043907_delivery_pull_requests_head_repo.up.sql", nil,
		[]string{"delivery_pull_requests.attribution_head_repo", "delivery_pull_requests.attribution_gone_since", "delivery_pull_requests.attribution_retry_after"}},
}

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

var identifierWB44Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/plans/{id}"}, {http.MethodPut, "/api/v2/issues/{key}/plans/{id}"},
}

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

func identifierRedactedKey(key string) string {
	if strings.ContainsRune(key, '\r') {
		return fmt.Sprintf("<a %d-byte key that holds a CR>", len(key))
	}
	return key
}

var identifierWB45Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/commit-set"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set"},
}

const (
	wtobWB45WWords = "40 lowercase hexadecimal digits"
	wtobWB45BWords = "40 lowercase hex characters, or 64 for a SHA-256 repository"
)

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

const wtobWB45StepInput = "step input: "

func wtobWB45Text(field, quoted, words string) string {
	return wtobWB45StepInput + field + " " + quoted + " is not a commit: " + words
}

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

var wtobWB49Schema = wtobSchemaEntry{id: "WB-49", family: []string{"backlink_"}, migrations: []wtobWB43Migration{
	{"848e8ab9fd", "20261221015400_backlink_counts.up.sql", []string{"backlink_counts", "backlink_marks", "backlink_pending", "backlink_count_epochs"}, nil},
}}

func wtobWB49Judge(mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	return wtobSchemaJudge(wtobWB49Schema, mode, w, b)
}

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

const wtobWB50Pattern = "/api/v1/asks/{id}/agreement"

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
