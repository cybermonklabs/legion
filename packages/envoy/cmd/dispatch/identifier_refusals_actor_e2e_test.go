//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Synthetic sessions for row 1 seeds. A seed names actorRowSeedSession so that nothing
// it writes carries a value the case under test sends.
const (
	actorRowSeedSession  = "0195d1a0-3242-7000-8000-00000000a001"
	actorRowOtherSession = "0195d1a0-3242-7000-8000-00000000a002"
)

var actorRowUUIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type actorRowSpec struct {
	id      string
	method  string
	pattern string
	field   string
	branch  string
	build   func(c *actorRowCase) identifierBuiltRequest
}

type actorRowCase struct {
	t          *testing.T
	env        *identifierCaseEnv
	entry      identifierInventoryEntry
	form       string
	stack      *identifierRoleStack
	project    string
	actorID    string
	sideTokens []identifierSideTokenPair
	tag        string
	seeds      []actorRowSeed
	seedTimes  []actorRowSeedTime
}

func (c *actorRowCase) recordSeed(source, value string) {
	c.seeds = append(c.seeds, actorRowSeed{source: source, value: value})
}

// recordSeedTime records at, a time a row one of the case's seeds wrote holds, under source in seed
// order. A copy of it the request sends or stores binds, as preexisting, to the time the other
// program's seeds recorded at the same place (actorRowBindDifferences).
func (c *actorRowCase) recordSeedTime(source string, at time.Time) {
	c.seedTimes = append(c.seedTimes, actorRowSeedTime{source: source, at: at})
}

// seedRowTime is the time query reads on the case's own stack from a row one of its seeds wrote.
func (c *actorRowCase) seedRowTime(query string, args ...any) time.Time {
	c.t.Helper()
	var at time.Time
	if err := c.stack.Pool.QueryRow(context.Background(), query, args...).Scan(&at); err != nil {
		c.t.Fatalf("read a seeded time of %s/%s on %s: %v", c.entry.ID, c.form, c.stack.Role, err)
	}
	return at
}

// seedRowText is the value query reads as text on the case's own stack from a row one of its seeds
// wrote.
func (c *actorRowCase) seedRowText(query string, args ...any) string {
	c.t.Helper()
	var value string
	if err := c.stack.Pool.QueryRow(context.Background(), query, args...).Scan(&value); err != nil {
		c.t.Fatalf("read a seeded value of %s/%s on %s: %v", c.entry.ID, c.form, c.stack.Role, err)
	}
	return value
}

var (
	actorRowInvOnce sync.Once
	actorRowInvByID map[string]identifierInventoryEntry
	actorRowSeedSeq atomic.Int64
)

// actorRowLoadInventory reads the inventory at registration time: each builder registers
// exactly the forms its entry names, so a form the inventory adds or drops is followed here.
func actorRowLoadInventory() map[string]identifierInventoryEntry {
	actorRowInvOnce.Do(func() {
		path := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-inventory.json")
		data, err := os.ReadFile(path)
		if err != nil {
			panic(fmt.Sprintf("actorRowLoadInventory read %s: %v", path, err))
		}
		var inv identifierInventoryFile
		if err := json.Unmarshal(data, &inv); err != nil {
			panic(fmt.Sprintf("actorRowLoadInventory decode %s: %v", path, err))
		}
		actorRowInvByID = make(map[string]identifierInventoryEntry, len(inv.Entries))
		for _, e := range inv.Entries {
			actorRowInvByID[e.ID] = e
		}
	})
	return actorRowInvByID
}

func actorRowFormsFor(id string) []string {
	entry, ok := actorRowLoadInventory()[id]
	if !ok {
		panic("actorRowFormsFor: unknown inventory id " + id)
	}
	// Ordinary, LF, CRLF and the already-refused compat forms run before the control forms, so a
	// lone-CR write H still accepts at the tests-only commit cannot change shared state (the
	// delivery settings row, a project's settings) before a B-to-H comparison reads it.
	required := requiredFormsForEntry(entry)
	var forms []string
	add := func(f string) {
		if slices.Contains(required, f) && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	add("ordinary")
	add("lf")
	add("crlf")
	for _, c := range entry.Compat {
		add(c.Form)
	}
	for _, f := range required {
		add(f)
	}
	return forms
}

func actorRowRegister(specs []actorRowSpec) {
	for _, spec := range specs {
		key := identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: spec.field, Branch: spec.branch}
		build := spec.build
		registerIdentifierWritingBuilder(spec.id, key, actorRowFormsFor(spec.id), func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
			t.Helper()
			return build(actorRowNewCase(t, env, entry, form))
		})
	}
}

func actorRowNewCase(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) *actorRowCase {
	t.Helper()
	val, tokens := actorRowValueAndTokens(entry.ID, entry.Field, form)
	return &actorRowCase{
		t:          t,
		env:        env,
		entry:      entry,
		form:       form,
		stack:      env.Stack,
		project:    actorRowProjectKey(entry.ID, env.Seq),
		actorID:    val,
		sideTokens: tokens,
		tag:        strings.ToLower(actorRowShortTag(entry.ID, form)),
	}
}

func actorRowShortTag(id, form string) string {
	sum := sha256.Sum256([]byte(id + "|" + form))
	return strings.ToUpper(hex.EncodeToString(sum[:4]))
}

// actorRowValueAndTokens is the body actor id a form sends, with distinct side tokens per entry
// and form around each lone CR. Clean forms carry no side token, so no ordinary write can put a
// token in a later refusal case's log window.
func actorRowValueAndTokens(id, field, form string) (string, []identifierSideTokenPair) {
	tag := actorRowShortTag(id, form)
	left := "AR1L" + tag
	right := "AR1R" + tag
	switch form {
	case "ordinary":
		return "sess-ord-" + strings.ToLower(tag), nil
	case "lf":
		return "sess-lf-" + strings.ToLower(tag) + "\nend", nil
	case "crlf":
		return "sess-crlf-" + strings.ToLower(tag) + "\r\nend", nil
	case "leading":
		return "\r" + right, []identifierSideTokenPair{{FieldID: field, Right: right}}
	case "trailing":
		return left + "\r", []identifierSideTokenPair{{FieldID: field, Left: left}}
	case "only":
		return "\r", nil
	default:
		return left + "\r" + right, []identifierSideTokenPair{{FieldID: field, Left: left, Right: right}}
	}
}

// actorRowProjectKey gives each case a project of its own, named alike on B and H (both build a
// case with one Seq), so each case's issue keys and per-project counts start equal on both.
func actorRowProjectKey(entryID string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", entryID, seq)))
	return "AR" + strings.ToUpper(hex.EncodeToString(sum[:4]))
}

func (c *actorRowCase) isLoneCRForm() bool {
	switch c.form {
	case "leading", "interior", "trailing", "only":
		return true
	}
	return false
}

func (c *actorRowCase) isControlForm() bool {
	return c.entry.Control != nil && slices.Contains(c.entry.Control.Forms, c.form)
}

func (c *actorRowCase) isAnsweredByForm() bool {
	_, ok := c.entry.AnsweredBy[c.form]
	return ok
}

func (c *actorRowCase) actorMap() map[string]string {
	return map[string]string{"kind": "session", "id": c.actorID}
}

func actorRowSession(id string) map[string]string {
	return map[string]string{"kind": "session", "id": id}
}

// seedActorID is who a seed writes as when the case's own actor must own the seeded object: the
// case's actor for a clean form, and the seed session for a lone-CR form, whose ownership the seed
// then assigns in storage (a legacy row the warning build stored), never through a write path
// enforcement refuses.
func (c *actorRowCase) seedActorID() string {
	if c.isLoneCRForm() {
		return actorRowSeedSession
	}
	return c.actorID
}

func (c *actorRowCase) needsOwnershipRewrite() bool {
	return c.isLoneCRForm() && c.form != "only"
}

func (c *actorRowCase) extraTables(more ...string) []string {
	var tables []string
	for _, eff := range c.entry.Effects {
		if strings.Contains(eff, ":") || eff == "blobs" {
			continue
		}
		if isSafeSQLIdent(eff) && !slices.Contains(tables, eff) {
			tables = append(tables, eff)
		}
	}
	for _, table := range more {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	return tables
}

func (c *actorRowCase) expectWarning() (bool, string, string) {
	route := c.entry.Method + " " + c.entry.Pattern
	switch {
	case c.isAnsweredByForm():
		target := actorRowLoadInventory()[c.entry.AnsweredBy[c.form]]
		return true, route, inventoryFieldWord(target.Field)
	case c.isControlForm():
		return true, route, "actor.id"
	}
	return false, "", ""
}

type actorRowReq struct {
	path    string
	body    any
	raw     string
	headers http.Header
	cred    identifierCredentialKind
	sources []actorRowSource
	stored  func(*testing.T, *identifierRoleStack, httpAnswer)
	// deriveETag computes each side's ETag from what that side answered, where a route's tag
	// covers values the comparator binds (identifierBuiltRequest.DeriveETag).
	deriveETag func(left, right identifierObservedAnswer) (wantLeft, wantRight, source string)
	// bearer is a token the request is sent on in place of the harness's credentials.
	bearer string
	// seeds is what the case's seeds give B's recipient selection for the request
	// (identifierBuiltRequest.RecipientSeeds); nil where the builder gives none.
	seeds *identifierRecipientSeeds
}

// recipientSeeds is the recipient seeds of a write by the case's actor whose answer names one event
// of each of kinds, each owned by an issue the case seeded where onIssue, else by a document. The
// case's actor is a session, and a session's event does not notify (events.Broker.Notify,
// events/broker.go:661-673 at d00d0711), so selectEventDestinations reads no route, claimant or
// author for it: the seeds hold what the other rules read, which each builder adds.
func (c *actorRowCase) recipientSeeds(onIssue bool, kinds ...string) *identifierRecipientSeeds {
	seeds := &identifierRecipientSeeds{Actor: identifierSelectActor{Kind: "session", ID: c.actorID}}
	for _, kind := range kinds {
		seeds.Events = append(seeds.Events, identifierSelectEvent{Kind: kind, Owned: true, OnIssue: onIssue})
	}
	return seeds
}

// askSeeds is the recipient seeds of a write of kind on an ask author opened on an issue the case
// seeded: the asker follows the ask it opened (asks.PlanFollowNewAsk, asks/followers.go:236 at
// d00d0711), and where the ask is still open after the write the Inbox lists it, asked of
// coalesce(asked_of, the issue's assignee, the project's default assignee) (inbox/inboxsql/asks.go:97,
// :214-230): the case's seeded issue names no assignee and its project's default
// assignee is idRefPersonEmail (identifierRoleStack.ensureSeedProject), and no seed names an
// asked_of.
func (c *actorRowCase) askSeeds(kind, author string, open bool) *identifierRecipientSeeds {
	seeds := c.recipientSeeds(true, kind)
	seeds.AskFollowers = []string{author}
	if open {
		seeds.AskPerson = idRefPersonEmail
	}
	return seeds
}

// redeliverySeeds is the recipient seeds of a request that delivers item, a comment or a message,
// again to target, a session the case registered again (v1) or whose listener it lapsed (v2)
// (identifierDeliveryTargetStep): the seed's own send made attempt 1, so the request makes attempt
// 2 in the mode it asks for (steer). Either way no relay subscriber holds the session, so the
// listener answers its send stopped (envoy.SendStateStopped, envoy/client.go:206-218 at
// d00d0711), which settles the attempt queued (deliveryOutcome, api/envoy_resolve.go:181-189).
// Nil where the route does not step its target.
func (c *actorRowCase) redeliverySeeds(kind, item, target string) *identifierRecipientSeeds {
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) == identifierTargetUntouched {
		return nil
	}
	session := strings.TrimPrefix(target, "session:")
	seeds := c.recipientSeeds(true, kind)
	seeds.Deliveries = []expectedRecipientAttempt{{ItemID: item, Target: target, SessionID: &session, State: "queued", Delivery: "steer", Attempt: 2}}
	return seeds
}

// TestIdentifierActorRowRedeliverySeedsPredictBsAttempt holds redeliverySeeds to the
// write_recipients B answered the actor-row redeliveries with in the final run at H 3d119549
// (r01-post-2, r01-post-api-v1-{messages,comments}-id-deliveries-actor-id/ordinary, event ids 379
// and 228): attempt 2 of the item to the target, queued and kept, in steer. Both versions of both
// routes step their target; a route that does not gives no seeds.
func TestIdentifierActorRowRedeliverySeedsPredictBsAttempt(t *testing.T) {
	t.Parallel()
	const recorded = `{"known":true,"items":[{"kind":"session","id":"` + actorRowOtherSession + `","state":"attempted","attempts":[{"item_id":"item-1",` +
		`"target":"session:` + actorRowOtherSession + `","session_id":"` + actorRowOtherSession + `","state":"queued","kept":true,"attempt":2,"delivery":"steer"}]}],"event_ids":[379]}`
	snapshot, err := decodeStrictJSON([]byte(recorded))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ pattern, kind string }{
		{"/api/v1/messages/{id}/deliveries", "message.delivery"},
		{"/api/v1/comments/{id}/deliveries", "comment.delivery"},
		{"/api/v2/messages/{id}/deliveries", "message.delivery"},
		{"/api/v2/comments/{id}/deliveries", "comment.delivery"},
	} {
		c := &actorRowCase{entry: identifierInventoryEntry{Method: http.MethodPost, Pattern: r.pattern}, actorID: "sess-ord-15be2396"}
		seeds := c.redeliverySeeds(r.kind, "item-1", "session:"+actorRowOtherSession)
		if seeds == nil {
			t.Errorf("%s gives no seeds", r.pattern)
			continue
		}
		p, err := identifierSeededPrediction(*seeds)
		if err != nil {
			t.Errorf("%s: %v", r.pattern, err)
			continue
		}
		want := expectedWriteRecipients{Known: p.Known, Items: p.Items, EventIDs: []int64{379}}
		if err := validateWriteRecipients(snapshot, want, nil); err != nil || len(p.Events) != 1 || p.Events[0].Kind != r.kind {
			t.Errorf("%s: the prediction %+v is not B's recorded answer: %v", r.pattern, p, err)
		}
	}
	c := &actorRowCase{entry: identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/deliveries/{attempt}/accept"}, actorID: "sess-ord-15be2396"}
	if seeds := c.redeliverySeeds("message.accepted", "item-1", "session:"+actorRowOtherSession); seeds != nil {
		t.Errorf("a route that does not step its target must give no seeds, got %+v", seeds)
	}
}

// expectStoredRefusal holds W's and B's answer to a lone-CR form whose control the inventory
// records as that build's refusal after the key claim, as the qualified delivery-acceptance and
// reply controls do: the key stores the refusal, status and code, so a repeat replays
// it and no accepted write stands for the form. On W it is held only for an entry W's build
// serves (warningBuild reads): a branch W predates is answered there by W's own rules. The row is
// found by the request's method and decoded path, as the key layer stores them (request_keys.go
// claimRequestKey inserts r.URL.Path), not by the key the builder chose: a caller may send the
// request under its own key, as the keyed family's warning seeds do, and the case's own seeds make
// the path unique to this request.
func (c *actorRowCase) expectStoredRefusal(method, path string) {
	t, stack, id, form := c.t, c.stack, c.entry.ID, c.form
	wantStatus, wantCode := c.entry.Control.WarningStatus, c.entry.Control.WarningCode
	u, err := url.Parse(path)
	if err != nil {
		t.Fatalf("parse the request path of %s/%s: %v", id, form, err)
	}
	t.Cleanup(func() {
		rows, err := stack.Pool.Query(context.Background(),
			`SELECT status, convert_from(response, 'UTF8')::jsonb->>'code' FROM request_keys WHERE method = $1 AND path = $2`, method, u.Path)
		if err != nil {
			t.Errorf("read %s request key of %s/%s: %v", stack.Role, id, form, err)
			return
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			n++
			var status *int
			var code *string
			if err := rows.Scan(&status, &code); err != nil {
				t.Errorf("scan %s request key of %s/%s: %v", stack.Role, id, form, err)
				return
			}
			if status == nil || *status != wantStatus || code == nil || *code != wantCode {
				t.Errorf("%s stored the key of %s/%s with status=%v code=%v, want %d %s", stack.Role, id, form, status, code, wantStatus, wantCode)
			}
		}
		if n != 1 {
			t.Errorf("%s stored %d request keys for %s/%s, want 1 holding its %d %s", stack.Role, n, id, form, wantStatus, wantCode)
		}
	})
}

// identifierSettingsWrites are the writes B puts behind the settings scope (OAuthScopes:
// settingsScope at B d00d0711: route_api_v1_projects_{key}_architecture-sources_{owner}_{repo}+delete.go:16
// and +put.go:18, route_api_v1_projects_{key}_default-assignee+put.go:22,
// route_api_v1_projects_{key}_default-repository+put.go:24,
// route_api_v1_projects_{key}_proven-sessions+delete.go:20 and +put.go:38,
// route_api_v1_projects_{key}_spec-sources_{owner}_{repo}+delete.go:15 and +put.go:17,
// route_api_v2_projects_{key}_architecture-sources_{owner}_{repo}+delete.go:22 and +put.go:28,
// route_api_v2_projects_{key}_legion_daemon+delete.go:19 and +put.go:25,
// route_api_v2_settings_delivery+put.go:18, route_api_v2_settings_new-issue+delete.go:15 and
// +put.go:19, the last five mounted at both versions). Only the cookie of the harness's other
// credentials holds that scope on B and H, so a row of these routes presents idref-settings
// (credPersonalSettings). PATCH /api/v2/projects/{key} asks for it only for default_assignee and
// proven_sessions (route_api_v2_projects_{key}+patch.go:55,57 at B), which the act family's rows
// write and the actor row's gated_steps does not.
var identifierSettingsWrites = map[string]bool{
	"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}": true,
	"DELETE /api/v1/projects/{key}/legion/daemon":                       true,
	"DELETE /api/v1/projects/{key}/proven-sessions":                     true,
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":         true,
	"DELETE /api/v1/settings/new-issue":                                 true,
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": true,
	"DELETE /api/v2/projects/{key}/legion/daemon":                       true,
	"DELETE /api/v2/settings/new-issue":                                 true,
	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}":    true,
	"PUT /api/v1/projects/{key}/default-assignee":                       true,
	"PUT /api/v1/projects/{key}/default-repository":                     true,
	"PUT /api/v1/projects/{key}/legion/daemon":                          true,
	"PUT /api/v1/projects/{key}/proven-sessions":                        true,
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":            true,
	"PUT /api/v1/settings/delivery":                                     true,
	"PUT /api/v1/settings/new-issue":                                    true,
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":    true,
	"PUT /api/v2/projects/{key}/legion/daemon":                          true,
	"PUT /api/v2/settings/delivery":                                     true,
	"PUT /api/v2/settings/new-issue":                                    true,
}

func (c *actorRowCase) built(r actorRowReq) identifierBuiltRequest {
	c.t.Helper()
	raw := r.raw
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			c.t.Fatalf("marshal body for %s: %v", c.entry.ID, err)
		}
		raw = string(b)
	}
	cred := r.cred
	switch {
	case cred != "":
	case identifierSettingsWrites[c.entry.Method+" "+c.entry.Pattern]:
		cred = credPersonalSettings
	default:
		cred = credSharedAgent
	}
	warn, wRoute, wField := c.expectWarning()
	req := identifierBuiltRequest{
		Method:               c.entry.Method,
		Path:                 r.path,
		Body:                 raw,
		Headers:              r.headers,
		Credential:           cred,
		SideTokens:           c.sideTokens,
		ExtraTables:          c.extraTables(),
		ExpectWarning:        warn,
		ExpectedWarningRoute: wRoute,
		ExpectedWarningField: wField,
		IDPaths:              map[string]string{},
		TimestampPaths:       map[string]identifierTimestampBinding{},
		RecipientSeeds:       r.seeds,
	}
	if c.isControlForm() {
		stored := r.stored
		if stored == nil {
			stored = c.storedEventActor()
		}
		req.AfterWarningWrite = stored
	}
	if r.deriveETag != nil {
		req.DeriveETag = r.deriveETag
	}
	if r.bearer != "" {
		req.Credential = credUnauthenticated
		req.Headers = r.headers.Clone()
		if req.Headers == nil {
			req.Headers = http.Header{}
		}
		req.Headers.Set("Authorization", "Bearer "+r.bearer)
	}
	if c.entry.Keyed && c.entry.Control != nil && c.entry.Control.WarningCode != "" {
		req.IdempotencyKey = fmt.Sprintf("ar1-%s-%d", c.tag, c.env.Seq)
		if c.isControlForm() && (c.stack.Role == "B" || c.stack.Role == "W" && c.entry.warningBuildMode() == "reads") {
			c.expectStoredRefusal(req.Method, req.Path)
		}
	}
	sources := append(slices.Clone(r.sources), actorRowEventSources...)
	req.ExchangeHook = actorRowSharedTimesHook(c.env.Seq, sources)
	var seededAt time.Time
	if err := c.stack.Pool.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&seededAt); err != nil {
		c.t.Fatalf("read %s clock after seeding %s/%s: %v", c.stack.Role, c.entry.ID, c.form, err)
	}
	actorRowRecords.Store(actorRowRecordKey{stack: c.stack, id: c.entry.ID, form: c.form, seq: c.env.Seq}, &actorRowRecord{
		project:   c.project,
		tag:       c.tag,
		seeds:     slices.Clone(c.seeds),
		seedTimes: slices.Clone(c.seedTimes),
		seededAt:  seededAt,
	})
	id, form, seq := c.entry.ID, c.form, c.env.Seq
	req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
		t.Helper()
		left := actorRowRecordOf(t, leftStack, id, form, seq)
		right := actorRowRecordOf(t, rightStack, id, form, seq)
		actorRowBindDifferences(t, built, leftStack, rightStack, left, right, leftAns, rightAns, binder, sources)
	}
	return req
}

// storedEventActor proves the warning build stored the exact lone-CR actor.id it accepted: the
// write's event records the actor as sent.
func (c *actorRowCase) storedEventActor() func(*testing.T, *identifierRoleStack, httpAnswer) {
	return c.storedCount(`SELECT count(*) FROM events WHERE actor->>'id' = $1`, c.actorID)
}

func (c *actorRowCase) storedCount(query string, args ...any) func(*testing.T, *identifierRoleStack, httpAnswer) {
	id := c.entry.ID
	return func(t *testing.T, stack *identifierRoleStack, _ httpAnswer) {
		t.Helper()
		var n int
		if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("read %s storage of %s: %v", stack.Role, id, err)
		}
		if n == 0 {
			t.Fatalf("%s stored no row holding the accepted actor.id for %s", stack.Role, id)
		}
	}
}

func (c *actorRowCase) storedAbsent(query string, args ...any) func(*testing.T, *identifierRoleStack, httpAnswer) {
	id := c.entry.ID
	return func(t *testing.T, stack *identifierRoleStack, _ httpAnswer) {
		t.Helper()
		var n int
		if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("read %s storage of %s: %v", stack.Role, id, err)
		}
		if n != 0 {
			t.Fatalf("%s retained %d rows after %s", stack.Role, n, id)
		}
	}
}

// actorRowRecordKey names one build of one case on one stack. W, B and H build a case with one
// Seq, so each comparison finds both programs' records of the case it compares.
type actorRowRecordKey struct {
	stack *identifierRoleStack
	id    string
	form  string
	seq   int64
}

type actorRowSeed struct {
	source string
	value  string
}

type actorRowSeedTime struct {
	source string
	at     time.Time
}

// actorRowRecord is what one build of a case wrote before its request: the project and tag every
// row it owns is found by, each value its seeds created and each time their rows hold, in order,
// and the database's clock once they had, which divides the times its seeds wrote from the times
// its request wrote.
type actorRowRecord struct {
	project   string
	tag       string
	seeds     []actorRowSeed
	seedTimes []actorRowSeedTime
	seededAt  time.Time
}

var actorRowRecords sync.Map

// actorRowRecordOf is the record one build of a case left on stack. It stays stored: B's record is
// read by the case's B-to-H comparison and again by its W-to-B comparison.
func actorRowRecordOf(t testing.TB, stack *identifierRoleStack, id, form string, seq int64) *actorRowRecord {
	t.Helper()
	value, ok := actorRowRecords.Load(actorRowRecordKey{stack: stack, id: id, form: form, seq: seq})
	if !ok {
		t.Fatalf("no seed record of %s/%s (seq %d) on %s", id, form, seq, stack.Role)
	}
	return value.(*actorRowRecord)
}

// actorRowBindDifferences binds each scalar that differs between two programs' answers. A value one
// of the case's own seeds created binds to its counterpart from the other program's seeds, in seed
// order, and so does a time one of their rows holds, as preexisting, wherever a request effect
// holds exactly the two. Any other value binds only where a row this case owns in each program's
// own database holds it, from the sources the builder declared, or where a row every case of the
// stack rewrites held it right after that program's own request (actorRowSharedRows): an id as a
// generated id, a time as written by the request when both sides wrote it after their seeds (the
// comparator holds it to the operation window) and as preexisting when both sides wrote it before.
// A value no source holds for this case stays unbound, and the comparator reports it.
func actorRowBindDifferences(
	t testing.TB,
	built *identifierBuiltRequest,
	leftStack, rightStack *identifierRoleStack,
	left, right *actorRowRecord,
	leftAns, rightAns httpAnswer,
	binder *identifierIDBinder,
	sources []actorRowSource,
) {
	t.Helper()
	leftShared := identifierBoundExchangeRead[actorRowSharedTimes](leftStack, built)
	rightShared := identifierBoundExchangeRead[actorRowSharedTimes](rightStack, built)
	if len(left.seeds) != len(right.seeds) {
		t.Fatalf("%s seeded %d values and %s %d", leftStack.Role, len(left.seeds), rightStack.Role, len(right.seeds))
	}
	seedPairs := map[string]actorRowSeed{}
	for i := range left.seeds {
		l, r := left.seeds[i], right.seeds[i]
		if l.source != r.source {
			t.Fatalf("seed %d is %s on %s and %s on %s", i, l.source, leftStack.Role, r.source, rightStack.Role)
		}
		if l.value == r.value {
			continue
		}
		if err := binder.BindPair(l.value, r.value, l.source); err != nil {
			t.Fatalf("bind seed %d (%s): %v", i, l.source, err)
		}
		seedPairs[l.value] = r
	}
	if len(left.seedTimes) != len(right.seedTimes) {
		t.Fatalf("%s recorded %d seeded times and %s %d", leftStack.Role, len(left.seedTimes), rightStack.Role, len(right.seedTimes))
	}
	for i := range left.seedTimes {
		l, r := left.seedTimes[i], right.seedTimes[i]
		if l.source != r.source {
			t.Fatalf("seeded time %d is %s on %s and %s on %s", i, l.source, leftStack.Role, r.source, rightStack.Role)
		}
		// The key is no JSON path, so no answer path takes the binding: only a request effect that
		// holds exactly these two times reaches it (identifierEffectContext.timeBinding).
		built.TimestampPaths[fmt.Sprintf("seed:%d:%s", i, l.source)] = identifierTimestampBinding{
			SourceColumn:  l.source,
			LeftExpected:  l.at,
			RightExpected: r.at,
			Preexisting:   true,
		}
	}
	if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
		return
	}
	lVal, lErr := decodeStrictJSON(leftAns.body)
	rVal, rErr := decodeStrictJSON(rightAns.body)
	if lErr != nil || rErr != nil {
		return
	}
	// bindEmbedded binds a value that differs only in the generated ids it carries, a reference
	// such as dispatch://KEY/ask/<id>, a finding's address or a summary naming a lens: each id
	// pair is one the binder already holds, or one a row this case owns carries on each side, and
	// the value with the left ids put for the right ones is the right value.
	bindEmbedded := func(path, ls, rs string) {
		lIDs := actorRowUUIDPattern.FindAllStringIndex(ls, -1)
		rIDs := actorRowUUIDPattern.FindAllStringIndex(rs, -1)
		if len(lIDs) == 0 || len(lIDs) != len(rIDs) {
			return
		}
		var rebuilt strings.Builder
		prev := 0
		pairs := make([][2]string, 0, len(lIDs))
		for i := range lIDs {
			ru := rs[rIDs[i][0]:rIDs[i][1]]
			rebuilt.WriteString(ls[prev:lIDs[i][0]])
			rebuilt.WriteString(ru)
			prev = lIDs[i][1]
			pairs = append(pairs, [2]string{ls[lIDs[i][0]:lIDs[i][1]], ru})
		}
		rebuilt.WriteString(ls[prev:])
		if rebuilt.String() != rs {
			return
		}
		var labels []string
		for _, pair := range pairs {
			if pair[0] == pair[1] {
				continue
			}
			if source, ok := binder.match(pair[0], pair[1]); ok {
				labels = append(labels, source)
				continue
			}
			owner := ""
			for _, src := range sources {
				if !src.time && actorRowOwnsValue(t, leftStack, left, leftShared, src, pair[0], true) && actorRowOwnsValue(t, rightStack, right, rightShared, src, pair[1], true) {
					owner = src.label()
					break
				}
			}
			if owner == "" {
				return
			}
			if err := binder.BindPair(pair[0], pair[1], owner); err != nil {
				t.Fatalf("bind an id %s carries (%s): %v", path, owner, err)
			}
			labels = append(labels, owner)
		}
		if len(labels) == 0 {
			return
		}
		label := strings.Join(labels, "+")
		if len(pairs) > 1 || ls != pairs[0][0] {
			label = "carries " + label
			if err := binder.BindPair(ls, rs, label); err != nil {
				t.Fatalf("bind %s (%s): %v", path, label, err)
			}
		}
		built.IDPaths[path] = label
	}
	bindScalar := func(path, ls, rs string) {
		if seed, ok := seedPairs[ls]; ok && seed.value == rs {
			built.IDPaths[path] = seed.source
			return
		}
		lt, ltErr := time.Parse(time.RFC3339Nano, ls)
		rt, rtErr := time.Parse(time.RFC3339Nano, rs)
		if ltErr == nil && rtErr == nil {
			for _, src := range sources {
				if !src.time || !actorRowOwnsValue(t, leftStack, left, leftShared, src, ls, false) || !actorRowOwnsValue(t, rightStack, right, rightShared, src, rs, false) {
					continue
				}
				leftWritten, rightWritten := !lt.Before(left.seededAt), !rt.Before(right.seededAt)
				if leftWritten != rightWritten {
					return
				}
				built.TimestampPaths[path] = identifierTimestampBinding{
					SourceColumn:  src.label(),
					LeftExpected:  lt,
					RightExpected: rt,
					Preexisting:   !leftWritten,
				}
				return
			}
			return
		}
		for _, src := range sources {
			if src.time || !actorRowOwnsValue(t, leftStack, left, leftShared, src, ls, false) || !actorRowOwnsValue(t, rightStack, right, rightShared, src, rs, false) {
				continue
			}
			if err := binder.BindPair(ls, rs, src.label()); err != nil {
				t.Fatalf("bind %s (%s): %v", path, src.label(), err)
			}
			built.IDPaths[path] = src.label()
			return
		}
		bindEmbedded(path, ls, rs)
	}
	var walk func(path string, l, r any)
	walk = func(path string, l, r any) {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok {
				return
			}
			keys := make([]string, 0, len(lv))
			for k := range lv {
				if _, has := rv[k]; has {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(path+"."+k, lv[k], rv[k])
			}
		case []any:
			rv, ok := r.([]any)
			if !ok || len(lv) != len(rv) {
				return
			}
			for i := range lv {
				walk(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i])
			}
		default:
			if jsonEqualExact(l, r) {
				return
			}
			ls, lok := jsonScalarString(l)
			rs, rok := jsonScalarString(r)
			if lok && rok && ls != "" && rs != "" {
				bindScalar(path, ls, rs)
			}
		}
	}
	walk("$", lVal, rVal)
}

// actorRowCommentBodyETag derives the strong ETag PUT /api/v2/comments/{id}/body writes
// (comment_body.go etag): the revision prefix both sides agree on, and the SHA-256 of each side's
// own answered id, indexed flag, body and block spans.
func actorRowCommentBodyETag(left, right identifierObservedAnswer) (wantLeft, wantRight, source string) {
	rev := func(ans identifierObservedAnswer) (string, bool) {
		raw := strings.Trim(ans.Header.Get("ETag"), `"`)
		r, _, ok := strings.Cut(raw, "-")
		if !ok || r == "" {
			return "", false
		}
		if _, err := strconv.Atoi(r); err != nil {
			return "", false
		}
		return r, true
	}
	lRev, lok := rev(left)
	rRev, rok := rev(right)
	if !lok || !rok || lRev != rRev {
		return "", "", ""
	}
	tag := func(rev string, body []byte) (string, bool) {
		var ans struct {
			ID      string `json:"id"`
			Body    string `json:"body"`
			Indexed bool   `json:"indexed"`
			Blocks  []struct {
				ID   string `json:"id"`
				From int    `json:"from"`
				To   int    `json:"to"`
			} `json:"blocks"`
		}
		if err := json.Unmarshal(body, &ans); err != nil || ans.ID == "" {
			return "", false
		}
		hash := sha256.New()
		_, _ = fmt.Fprintf(hash, "%d %s %t %d %d\n", len(ans.ID), ans.ID, ans.Indexed, len(ans.Blocks), len(ans.Body))
		_, _ = io.WriteString(hash, ans.Body)
		for _, block := range ans.Blocks {
			_, _ = fmt.Fprintf(hash, "\n%d %s %d %d", len(block.ID), block.ID, block.From, block.To)
		}
		return `"` + rev + "-" + hex.EncodeToString(hash.Sum(nil)) + `"`, true
	}
	wl, wok := tag(lRev, left.Body)
	wr, rok := tag(rRev, right.Body)
	if !wok || !rok {
		return "", "", ""
	}
	return wl, wr, "comment-body-v2-etag"
}

// actorRowSource names a column a generated JSON value of an answer comes from.
type actorRowSource struct {
	table  string
	column string
	time   bool
	expr   string
}

func (s actorRowSource) label() string {
	return s.table + "." + s.column
}

const (
	actorRowCaseIssues    = `(SELECT key FROM issues WHERE project_key = $2)`
	actorRowCaseArtifacts = `(SELECT id FROM artifacts WHERE project_key = $2 OR issue_key IN ` + actorRowCaseIssues +
		` OR (session_id IS NOT NULL AND name ILIKE '%' || $3 || '%'))`
	actorRowCaseAsks     = `(SELECT id FROM asks WHERE issue_key IN ` + actorRowCaseIssues + ` OR artifact_id IN ` + actorRowCaseArtifacts + `)`
	actorRowCaseComments = `(SELECT id FROM comments WHERE issue_key IN ` + actorRowCaseIssues + ` OR artifact_id IN ` + actorRowCaseArtifacts + `)`
	actorRowCaseMessages = `(SELECT id FROM messages WHERE issue_key IN ` + actorRowCaseIssues + ` OR target ILIKE '%' || $3 || '%' OR id::text = ANY($4)` +
		` OR in_reply_to::text = ANY($4))`
	actorRowCaseResults  = `(SELECT id FROM check_results WHERE issue_key IN ` + actorRowCaseIssues + `)`
	actorRowCaseWorkflow = `(SELECT id FROM workflow_nodes WHERE id LIKE '%' || $2 || '%' OR attributes::text LIKE '%' || $2 || '%')`
)

// actorRowOwnedBy is, for each table a source reads, the rows that belong to one case: $2 is the
// case's project key, $3 its tag, which the names and ids of the global rows it writes carry, and
// $4 the values its seeds created, which name the direct messages it wrote to another session, the
// replies to them, the definitions it made and the events that name any of them.
var actorRowOwnedBy = map[string]string{
	"issues":             `project_key = $2`,
	"projects":           `key = $2 OR key = 'AP' || substr($2, 3)`,
	"artifacts":          `id IN ` + actorRowCaseArtifacts,
	"artifact_versions":  `artifact_id IN ` + actorRowCaseArtifacts,
	"artifact_deletions": `artifact_id IN ` + actorRowCaseArtifacts,
	"artifact_reviews":   `artifact_id IN ` + actorRowCaseArtifacts,
	"events": `issue_key IN ` + actorRowCaseIssues + ` OR project_key = $2 OR project_key = 'AP' || substr($2, 3) OR artifact_id IN ` +
		actorRowCaseArtifacts + ` OR payload::text ILIKE '%' || $3 || '%'` +
		` OR EXISTS (SELECT 1 FROM unnest($4::text[]) seed WHERE length(seed) >= 32 AND strpos(payload::text, seed) > 0)`,
	"definitions":                `id::text = ANY($4)`,
	"issue_role_holders":         `issue_key IN ` + actorRowCaseIssues,
	"issue_role_session_holders": `issue_key IN ` + actorRowCaseIssues,
	"design_gate_publications":   `issue IN ` + actorRowCaseIssues,
	"asks":                       `id IN ` + actorRowCaseAsks,
	"ask_followers":              `ask_id IN ` + actorRowCaseAsks,
	"comments":                   `id IN ` + actorRowCaseComments,
	"comment_deliveries":         `comment_id IN ` + actorRowCaseComments,
	"messages":                   `id IN ` + actorRowCaseMessages,
	"message_deliveries":         `message_id IN ` + actorRowCaseMessages,
	// A broadcast's intent names its message as its post (api/broadcasts.go:371-372 at d00d0711).
	"delivery_intents": `(post_kind = 'comment' AND post_id IN ` + actorRowCaseComments + `) OR (post_kind IN ('message', 'broadcast') AND post_id IN ` +
		actorRowCaseMessages + `)`,
	"check_results":            `id IN ` + actorRowCaseResults,
	"check_result_retractions": `result_id IN ` + actorRowCaseResults,
	"graph_nodes":              `project_key = $2`,
	"graph_tuples":             `(from_kind, from_id) IN (SELECT kind, id FROM graph_nodes WHERE project_key = $2)`,
	"handoffs":                 `issue_key IN ` + actorRowCaseIssues,
	"project_controllers":      `project_key = $2`,
	"architecture_sources":     `project_key = $2`,
	"spec_sources":             `project_key = $2`,
	"legion_settings":          `project = $2`,
	"delivery_session_groups":  `name ILIKE '%' || $3 || '%'`,
	"priority_nodes":           `id ILIKE '%' || $3 || '%'`,
	"priority_tuples":          `from_id ILIKE '%' || $3 || '%'`,
	"workflow_nodes":           `id IN ` + actorRowCaseWorkflow,
	"workflow_tuples":          `from_id IN ` + actorRowCaseWorkflow,
}

// actorRowSharedRows is, for each table a source reads that holds one row every case of a stack
// rewrites, the condition that selects that row. No case owns it, so a time of it binds only as the
// row stood right after each side's own request, which the case's exchange hook reads
// (actorRowSharedTimesHook), never as a later case of the stack left it.
var actorRowSharedRows = map[string]string{
	"delivery_settings": `singleton`,
}

// actorRowSharedTimes is each time source of a shared row one exchange hook read, by label; a row
// not yet written holds none.
type actorRowSharedTimes map[string]time.Time

// actorRowSharedTimesHook is the exchange hook of the case keyed seq: it reads each time source of
// sources whose row actorRowSharedRows names, and is no hook where sources hold none.
func actorRowSharedTimesHook(seq int64, sources []actorRowSource) identifierExchangeHook {
	var shared []actorRowSource
	for _, src := range sources {
		if _, ok := actorRowSharedRows[src.table]; ok && src.time {
			shared = append(shared, src)
		}
	}
	if len(shared) == 0 {
		return identifierExchangeHook{}
	}
	return identifierExchangeHook{Key: strconv.FormatInt(seq, 10), Read: func(ctx context.Context, at identifierExchangePoint) (any, error) {
		times := actorRowSharedTimes{}
		for _, src := range shared {
			expr := src.column
			if src.expr != "" {
				expr = src.expr
			}
			var held *time.Time
			err := at.Stack.Pool.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s`, expr, src.table, actorRowSharedRows[src.table])).Scan(&held)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				return nil, err
			case held != nil:
				times[src.label()] = *held
			}
		}
		return times, nil
	}}
}

// actorRowOwnsValue reports whether a row this case owns holds val in src: the column equal to it,
// or, where contains is true, the column's text carrying it, as a lens finding's node id carries
// the lens and the block it names. A time matches within one microsecond: an answer can carry the
// nanoseconds of the Go value the row was written from, which the database stores truncated, or
// the text of a JSON member, which a cast rounds. A shared row (actorRowSharedRows) holds val where
// shared, the times the side's own request left it holding, does.
func actorRowOwnsValue(t testing.TB, stack *identifierRoleStack, rec *actorRowRecord, shared actorRowSharedTimes, src actorRowSource, val string, contains bool) bool {
	t.Helper()
	if _, ok := actorRowSharedRows[src.table]; ok {
		held, read := shared[src.label()]
		at, err := time.Parse(time.RFC3339Nano, val)
		off := at.Sub(held)
		return read && err == nil && off >= -time.Microsecond && off <= time.Microsecond
	}
	owned, ok := actorRowOwnedBy[src.table]
	if !ok || !isSafeSQLIdent(src.table) || !isSafeSQLIdent(src.column) {
		t.Fatalf("source %s has no ownership rule", src.label())
	}
	expr := src.column
	if src.expr != "" {
		expr = src.expr
	}
	cmp := `(` + expr + `)::text = $1::text`
	switch {
	case src.time:
		cmp = `(` + expr + `) BETWEEN ($1::text)::timestamptz - interval '1 microsecond' AND ($1::text)::timestamptz + interval '1 microsecond'`
	case contains:
		cmp = `strpos((` + expr + `)::text, $1::text) > 0`
	}
	var found bool
	// $2-$4 are typed before the rule reads them: a rule that leaves one of them out (the
	// definitions' names $4 alone) leaves Postgres no other place to infer its type from.
	query := fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE $2::text IS NOT NULL AND $3::text IS NOT NULL AND $4::text[] IS NOT NULL AND %s AND (%s))`, src.table, cmp, owned)
	seeded := make([]string, 0, len(rec.seeds))
	for _, seed := range rec.seeds {
		seeded = append(seeded, seed.value)
	}
	if err := stack.Pool.QueryRow(context.Background(), query, val, rec.project, rec.tag, seeded).Scan(&found); err != nil {
		t.Fatalf("read %s ownership of %s: %v", stack.Role, src.label(), err)
	}
	return found
}

func actorRowID(table, col string) actorRowSource {
	return actorRowSource{table: table, column: col}
}

func actorRowTimes(table string, cols ...string) []actorRowSource {
	out := make([]actorRowSource, 0, len(cols))
	for _, col := range cols {
		out = append(out, actorRowSource{table: table, column: col, time: true})
	}
	return out
}

func actorRowJoin(groups ...[]actorRowSource) []actorRowSource {
	var out []actorRowSource
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

var (
	actorRowEventSources = actorRowJoin(
		[]actorRowSource{actorRowID("events", "id")},
		actorRowTimes("events", "created_at"),
	)
	actorRowArtifactSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("artifacts", "created_at"),
		actorRowTimes("artifact_versions", "created_at"),
		actorRowTimes("artifact_deletions", "deleted_at"),
	)
	actorRowAskSources = actorRowJoin(
		[]actorRowSource{actorRowID("asks", "id"), actorRowID("artifacts", "id")},
		actorRowTimes("asks", "created_at", "edited_at"),
		[]actorRowSource{
			{table: "asks", column: "resolution", time: true, expr: "(resolution->>'at')::timestamptz"},
			{table: "ask_followers", column: "since", time: true},
		},
	)
	actorRowCommentSources = actorRowJoin(
		[]actorRowSource{
			actorRowID("comments", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id"),
			actorRowID("comment_deliveries", "envelope_id"), actorRowID("comments", "anchor"),
		},
		actorRowTimes("comments", "created_at", "edited_at", "deleted_at", "resolved_at"),
		actorRowTimes("comment_deliveries", "created_at", "claimed_at"),
		actorRowTimes("delivery_intents", "created_at", "claimed_at", "first_tried_at", "next_attempt_at", "settled_at"),
	)
	actorRowMessageSources = actorRowJoin(
		[]actorRowSource{actorRowID("messages", "id"), actorRowID("message_deliveries", "envelope_id")},
		actorRowTimes("messages", "created_at", "edited_at", "deleted_at"),
		actorRowTimes("message_deliveries", "created_at", "claimed_at", "accepted_at"),
		actorRowTimes("delivery_intents", "created_at", "claimed_at", "first_tried_at", "next_attempt_at", "settled_at"),
	)
	actorRowIssueSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifacts", "id")},
		actorRowTimes("issues", "created_at", "updated_at", "claimed_at"),
	)
	// A design gate publish answers the published_at of the publication row it writes, the
	// clock_timestamp() of that row's insert (writeDesignGates, api/issue_design_gates.go:196-197 at
	// B d00d0711, :197-198 at H); W writes no such row and answers no such member.
	actorRowDesignGateSources = actorRowJoin(
		actorRowIssueSources,
		actorRowTimes("design_gate_publications", "published_at"),
	)
	actorRowRoleHolderSources = actorRowJoin(
		actorRowIssueSources,
		actorRowTimes("issue_role_session_holders", "recorded_at"),
		actorRowTimes("issue_role_holders", "recorded_at"),
	)
	actorRowGraphSources = actorRowJoin(
		[]actorRowSource{
			actorRowID("graph_nodes", "id"),
			{table: "graph_nodes", column: "address", expr: "'dispatch://' || kind || '/' || id"},
			actorRowID("graph_tuples", "seq"),
		},
		actorRowTimes("graph_nodes", "made_at"),
		actorRowTimes("graph_tuples", "at"),
	)
	actorRowResultSources = actorRowJoin(
		[]actorRowSource{actorRowID("check_results", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("check_results", "created_at"),
		actorRowTimes("check_result_retractions", "created_at"),
	)
	actorRowProjectSources = actorRowJoin(
		actorRowTimes("projects", "created_at"),
		actorRowTimes("project_controllers", "written_at"),
		actorRowTimes("architecture_sources", "created_at", "last_sync_at"),
		actorRowTimes("spec_sources", "created_at", "updated_at"),
		actorRowTimes("delivery_settings", "updated_at"),
		actorRowTimes("legion_settings", "updated_at"),
	)
	actorRowSessionGroupSources = actorRowJoin(
		[]actorRowSource{actorRowID("delivery_session_groups", "id")},
		actorRowTimes("delivery_session_groups", "created_at", "updated_at"),
	)
	actorRowPrioritySources = actorRowJoin(
		[]actorRowSource{actorRowID("priority_nodes", "id"), {table: "priority_nodes", column: "rank", expr: "attributes->>'rank'"}},
		actorRowTimes("priority_nodes", "made_at"),
		actorRowTimes("priority_tuples", "at"),
	)
	actorRowWorkflowSources = actorRowJoin(
		[]actorRowSource{actorRowID("workflow_nodes", "id")},
		actorRowTimes("workflow_nodes", "made_at"),
		actorRowTimes("workflow_tuples", "at"),
	)
	actorRowHandoffSources = actorRowJoin(
		[]actorRowSource{actorRowID("handoffs", "id")},
		actorRowTimes("handoffs", "created_at"),
	)
	actorRowReviewSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifact_reviews", "id"), actorRowID("asks", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("artifact_reviews", "created_at"),
		actorRowTimes("asks", "created_at"),
		actorRowTimes("artifact_versions", "created_at"),
	)
)

// --- Seeds: ordinary API writes; direct SQL only for a precondition no unbound caller can write
// (a lone-CR owner on a build that stores one, a standing controller, a thread follow). ---

func (c *actorRowCase) seedCall(method, path string, body any, cred identifierCredentialKind, wantStatuses ...int) httpAnswer {
	c.t.Helper()
	var raw string
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("seed marshal %s %s: %v", method, path, err)
		}
		raw = string(b)
	}
	h := c.stack.credentialHeaders(c.t, cred, method, path)
	h.Set("User-Agent", fmt.Sprintf("ar1-seed-%d", actorRowSeedSeq.Add(1)))
	ans := doHTTPRequest(c.t, c.stack.DirectHTTP, method, c.stack.Process.url(path), idRefCanonicalHost, h, raw)
	if !slices.Contains(wantStatuses, ans.status) {
		c.t.Fatalf("seed %s %s (%s/%s on %s): status=%d want %v body=%s",
			method, path, c.entry.ID, c.form, c.stack.Role, ans.status, wantStatuses, string(ans.body))
	}
	return ans
}

func (c *actorRowCase) seedCallBearer(method, path string, body any, token string, wantStatuses ...int) httpAnswer {
	c.t.Helper()
	h := http.Header{
		"Authorization": {"Bearer " + token},
		"Content-Type":  {"application/json"},
		"User-Agent":    {fmt.Sprintf("ar1-seed-%d", actorRowSeedSeq.Add(1))},
	}
	ans := doHTTPRequest(c.t, c.stack.DirectHTTP, method, c.stack.Process.url(path), idRefCanonicalHost, h, actorRowMarshal(c.t, body))
	if !slices.Contains(wantStatuses, ans.status) {
		c.t.Fatalf("seed %s %s (%s/%s on %s): status=%d want %v body=%s",
			method, path, c.entry.ID, c.form, c.stack.Role, ans.status, wantStatuses, string(ans.body))
	}
	return ans
}

// mintNoScopeToken mints a personal agent token that holds no scope: a credential that acts for
// the person and proves no session, yet holds no person scope, as the no-person-credential branch
// of a node write takes it. A node such a token writes has that person as its author. Its expiry is
// noted as a fixture token's (noteTokenExpiry), since each answer to a request it carries names it.
func (c *actorRowCase) mintNoScopeToken() string {
	c.t.Helper()
	name := "actor row " + c.tag
	ans := c.seedCall(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name":   name,
		"scopes": []string{},
	}, credPersonCookie, http.StatusOK, http.StatusCreated)
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Token == "" {
		c.t.Fatalf("decode minted token on %s: err=%v", c.stack.Role, err)
	}
	c.stack.noteTokenExpiry(c.t, name, out.Token)
	return out.Token
}

type actorRowListenerKey struct {
	stack   *identifierRoleStack
	session string
}

// actorRowListenerSessions holds, by stack and session, the body registerListenerSession registered
// each case session with, which a renewal of that session posts again unchanged (actorRowRenew).
var actorRowListenerSessions sync.Map

// registerListenerSession subscribes sessionID on the stack's native listener in the shape the
// reply-path captures (e7052d0b, capture-reply-paths.go.txt) registered each owner with: the
// delivery modes it takes and the topics it follows. A send to it is then taken, so its attempt
// stands sent, and a subscriber removal finds its topic. It is never given a lone-CR id: the
// listener refuses one, and no case forces an answer that way.
func (c *actorRowCase) registerListenerSession(sessionID string, topics []string) {
	c.t.Helper()
	key := actorRowListenerKey{stack: c.stack, session: sessionID}
	if _, done := actorRowListenerSessions.Load(key); done {
		return
	}
	body := actorRowListenerBody(c.t, sessionID, topics)
	c.postListenerSession(c.t, sessionID, body, false)
	actorRowListenerSessions.Store(key, body)
}

// actorRowListenerBody is the registration registerListenerSession posts for sessionID.
func actorRowListenerBody(t *testing.T, sessionID string, topics []string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(sessionID))
	return actorRowMarshal(t, map[string]any{
		"session_id":   sessionID,
		"dir":          "/work/idref-actor-row",
		"title":        "actor row session",
		"host":         "idref-actor-row",
		"topics":       topics,
		"capabilities": []string{"aside", "btw", "steer"},
		"delivery":     map[string]any{"consumer": true, "epoch": "ep-" + hex.EncodeToString(sum[:6])},
	})
}

// renewListenerSession registers sessionID on the case's stack's listener again, posting exactly
// the body registerListenerSession registered it with there (actorRowRenew), and waits until the
// listener lists it live. It fails t for a session the case never registered on that stack, which
// it does not register.
func (c *actorRowCase) renewListenerSession(t *testing.T, sessionID string) {
	t.Helper()
	if !actorRowRenew(&actorRowListenerSessions, c.stack, sessionID, func(id, body string) { c.postListenerSession(t, id, body, true) }) {
		t.Fatalf("%s renewal of a listener session of %s/%s that the case never registered on this stack", c.stack.Role, c.entry.ID, c.form)
	}
}

// actorRowRenew posts again, through post, the body registered holds for sessionID on stack, and
// answers whether it held one: a session never registered on stack is posted nothing.
func actorRowRenew(registered *sync.Map, stack *identifierRoleStack, sessionID string, post func(sessionID, body string)) bool {
	body, ok := registered.Load(actorRowListenerKey{stack: stack, session: sessionID})
	if ok {
		post(sessionID, body.(string))
	}
	return ok
}

// postListenerSession posts body to the stack's listener as sessionID's registration and waits until
// the listener lists the session, and where live is set lists it live.
func (c *actorRowCase) postListenerSession(t *testing.T, sessionID, body string, live bool) {
	t.Helper()
	auth := http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}
	h := auth.Clone()
	h.Set("Content-Type", "application/json")
	ans := doHTTPRequest(t, c.stack.DirectHTTP, http.MethodPost, c.stack.Listener.url("/v1/interests/subscribe"), "", h, body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s register listener session for %s/%s: status=%d", c.stack.Role, c.entry.ID, c.form, ans.status)
	}
	// The listener lists a session once its registration has landed, which is when a send to it,
	// or a read of its interest, finds it.
	testwait.Until(t, fmt.Sprintf("%s listener to list the session of %s/%s (live=%t)", c.stack.Role, c.entry.ID, c.form, live), func() (string, bool) {
		list := doHTTPRequest(t, c.stack.DirectHTTP, http.MethodGet, c.stack.Listener.url("/v1/sessions"), "", auth, "")
		if list.status == http.StatusOK {
			sessions, err := parseNativeListenerSessions(list.body)
			if err == nil && slices.ContainsFunc(sessions, func(s nativeListenerSession) bool {
				return s.SessionID == sessionID && (!live || s.State == "live")
			}) {
				return "", true
			}
		}
		return fmt.Sprintf("status=%d", list.status), false
	})
}

// registryAnswer is the stack's listener's answer to GET /v1/registry/<sessionID>, with include as
// its include query where it names one: the status, and the state a 200 names.
func (c *actorRowCase) registryAnswer(t *testing.T, sessionID, include string) (int, string) {
	t.Helper()
	path := "/v1/registry/" + url.PathEscape(sessionID)
	if include != "" {
		path += "?include=" + include
	}
	ans := doHTTPRequest(t, c.stack.DirectHTTP, http.MethodGet, c.stack.Listener.url(path), "", http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
	var entry nativeListenerSession
	if ans.status == http.StatusOK {
		_ = json.Unmarshal(ans.body, &entry)
	}
	return ans.status, entry.State
}

// lapseDeliveryTarget, for a case whose route lapses its delivery target
// (identifierDeliveryTargetStep), has the stack's listener reap actorRowOtherSession before the
// case's seeds, and answers where the seeds' sends begin; any other case it leaves alone. It
// registers the target first, so it holds a record and a consumer whatever an earlier case left,
// has the listener reap it (lapseListenerSession) and logs that lapse's waits on one line. It fails
// the case, naming the stack, where the registry read with include=unresponsive, which reads as the
// send route does (liveSessionEntry with notGone, cmd/listener/api.go:2318-2324 at W 6cece6d2,
// :1493-1499 at B d00d0711), still finds the target. It then forgets the registration
// registerListenerSession remembers, so a later case registers the target again.
func (c *actorRowCase) lapseDeliveryTarget() identifierWakeMark {
	c.t.Helper()
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) != identifierTargetLapsed {
		return identifierWakeMark{}
	}
	c.postListenerSession(c.t, actorRowOtherSession, actorRowListenerBody(c.t, actorRowOtherSession, []string{}), false)
	lapse := c.stack.lapseListenerSession(c.t, actorRowOtherSession)
	c.t.Logf("target-lapse: role=%s case=%s/%s consumer_wait=%s reap_wait=%s relay_restarts=%d", c.stack.Role, c.entry.ID, c.form,
		lapse.consumerWait.Round(time.Millisecond), lapse.reapWait.Round(time.Millisecond), lapse.restarts)
	if status, _ := c.registryAnswer(c.t, actorRowOtherSession, "unresponsive"); status != http.StatusNotFound {
		c.t.Fatalf("%s listener's registry answers %d for the lapsed target of %s/%s, want 404", c.stack.Role, status, c.entry.ID, c.form)
	}
	actorRowListenerSessions.Delete(actorRowListenerKey{stack: c.stack, session: actorRowOtherSession})
	return c.stack.wakeMark()
}

// awaitSeededWake, for a case whose route lapses its delivery target, waits until the seeds' send
// to the target since mark has owed its agent wake and the listener's publish of that wake is
// acknowledged (awaitOwedWakes), so the stream holds the wake before the case's window opens.
func (c *actorRowCase) awaitSeededWake(mark identifierWakeMark) {
	c.t.Helper()
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) != identifierTargetLapsed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*identifierOwedWakeBound)
	defer cancel()
	if _, err := c.stack.awaitOwedWakes(ctx, mark, actorRowOtherSession, identifierOwedWakeBound); err != nil {
		c.t.Fatalf("the seeded send of %s/%s to its lapsed target: %v", c.entry.ID, c.form, err)
	}
}

// renewDeliveryTarget, for a case whose route registers its delivery target again
// (identifierDeliveryTargetStep), gives req a Renew that registers actorRowOtherSession through
// registerListenerSession, the seeds' call, once its remembered registration is forgotten so the
// call posts again, and fails the case, naming the stack, unless GET /v1/registry/<id> then answers
// 200 live. Any other case's req it answers unchanged.
func (c *actorRowCase) renewDeliveryTarget(req identifierBuiltRequest) identifierBuiltRequest {
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) != identifierTargetRegistered {
		return req
	}
	req.Renew = func(t *testing.T) {
		t.Helper()
		actorRowListenerSessions.Delete(actorRowListenerKey{stack: c.stack, session: actorRowOtherSession})
		c.registerListenerSession(actorRowOtherSession, []string{})
		if status, state := c.registryAnswer(t, actorRowOtherSession, ""); status != http.StatusOK || state != "live" {
			t.Fatalf("%s listener's registry answers %d %q for the registered target of %s/%s, want 200 live", c.stack.Role, status, state, c.entry.ID, c.form)
		}
	}
	return req
}

func (c *actorRowCase) seedSQL(query string, args ...any) {
	c.t.Helper()
	if _, err := c.stack.Pool.Exec(context.Background(), query, args...); err != nil {
		c.t.Fatalf("seed SQL for %s/%s on %s: %v", c.entry.ID, c.form, c.stack.Role, err)
	}
}

func (c *actorRowCase) ensureProject() string {
	c.t.Helper()
	c.stack.ensureSeedProject(c.t, c.project)
	return c.project
}

type actorRowIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

const actorRowSpecText = "alpha beta\n\ngamma delta\n"

func (c *actorRowCase) seedIssue() actorRowIssue {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": c.ensureProject(),
		"title":   "Actor row seed issue",
		"spec":    actorRowSpecText,
		"actor":   actorRowSession(actorRowSeedSession),
	}, credPersonalPerson, http.StatusCreated)
	var out actorRowIssue
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		c.t.Fatalf("decode seeded issue: err=%v body=%s", err, string(ans.body))
	}
	c.recordSeed("issues.key", out.Key)
	c.recordSeed("artifacts.id", out.PrimaryArtifactID)
	return out
}

// awaitProjectTermStats waits, failing the case by the project's name once identifierTermStatsBound
// passes, until the related-terms refresh that the seeded issue's related check started for the
// case's new project has committed or logged its failure (awaitTermStats). That refresh runs on its
// own goroutine from the check's pick (ensureSearchTermStats, api/related_terms.go:487 and :299-315
// at B d00d0711 and H, :727 and :434-450 at W) and drops every search_term_queue row of the project
// its statement's snapshot sees (searchTermStatsRebuild, :276-279 at W, :169-172 at B and H), so a queue row a
// later seed writes stands at the request on each build only where that seed follows the commit.
func (c *actorRowCase) awaitProjectTermStats() {
	c.t.Helper()
	if err := c.stack.awaitTermStats(c.t.Name(), c.t.Logf, "seed", c.project, true); err != nil {
		c.t.Fatalf("%s %s/%s: %v", c.stack.Role, c.entry.ID, c.form, err)
	}
}

// recordIssueSearchSeeds records the ids the seeded issue's keyword and coverage rows name: its
// first event, which its keyword version names (search_text_versions.event_id), and its spec's
// head version, which its coverage inputs name (search_coverage_issues.inputs). A write that
// rewrites those rows carries the ids in the rows' images: a patch, and an accepted suggestion of
// the spec, whose version replaces the keyword version and refreshes the coverage row.
func (c *actorRowCase) recordIssueSearchSeeds(issue actorRowIssue) {
	c.recordSeed("events.id", c.seedRowText(`SELECT id::text FROM events WHERE issue_key = $1 AND seq = 1`, issue.Key))
	c.recordSeed("artifact_versions.id", c.seedRowText(
		`SELECT id::text FROM artifact_versions WHERE artifact_id = $1::uuid ORDER BY number DESC LIMIT 1`, issue.PrimaryArtifactID))
}

func (c *actorRowCase) seedIssueTodo() actorRowIssue {
	c.t.Helper()
	issue := c.seedIssue()
	c.seedCall(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"status": "todo",
		"actor":  actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusOK)
	return issue
}

type actorRowArtifact struct {
	ID   string
	Slug string
	Name string
}

func (c *actorRowCase) seedDoc(ownerPath, name, content string) actorRowArtifact {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, ownerPath+"/artifacts", map[string]any{
		"name":    name,
		"content": content,
		"actor":   actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	var resp struct {
		ID       string `json:"id"`
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Artifact *struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Name string `json:"name"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &resp); err != nil {
		c.t.Fatalf("decode seeded artifact: %v (body=%s)", err, string(ans.body))
	}
	seeded := actorRowArtifact{ID: resp.ID, Slug: resp.Slug, Name: resp.Name}
	if resp.Artifact != nil && resp.Artifact.ID != "" {
		seeded = actorRowArtifact{ID: resp.Artifact.ID, Slug: resp.Artifact.Slug, Name: resp.Artifact.Name}
	}
	if seeded.ID == "" {
		c.t.Fatalf("seeded artifact missing id: %s", string(ans.body))
	}
	c.recordSeed("artifacts.id", seeded.ID)
	// The document's node names this event as the cause of its write, so a request that writes the
	// node again binds the node's before image through this seed.
	var eventID string
	if err := c.stack.Pool.QueryRow(context.Background(),
		`SELECT id::text FROM events WHERE type = 'artifact.created' AND payload->'artifact'->>'id' = $1`, seeded.ID).Scan(&eventID); err != nil {
		c.t.Fatalf("read the artifact.created event of seeded artifact %s (%s/%s on %s): %v", seeded.ID, c.entry.ID, c.form, c.stack.Role, err)
	}
	c.recordSeed("events.id", eventID)
	return seeded
}

func (c *actorRowCase) seedIssueDoc(issueKey, name string) actorRowArtifact {
	return c.seedDoc("/api/v1/issues/"+issueKey, name, "# Seed document\n\nalpha beta\n")
}

func (c *actorRowCase) seedProjectDoc(name string) actorRowArtifact {
	return c.seedDoc("/api/v1/projects/"+c.ensureProject(), name, "# Seed document\n\nalpha beta\n")
}

func (c *actorRowCase) docName(prefix string) string {
	return fmt.Sprintf("%s-%s.md", prefix, strings.ToLower(actorRowShortTag(c.entry.ID, c.form)))
}

func (c *actorRowCase) rewriteAuthor(table, id string) {
	c.t.Helper()
	if !c.needsOwnershipRewrite() {
		return
	}
	c.seedSQL(fmt.Sprintf(`UPDATE %s SET author = $1::jsonb WHERE id = $2::uuid`, table), actorRowMarshal(c.t, c.actorMap()), id)
}

func (c *actorRowCase) seedAsk(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": "Should this batch ship today?",
		"actor":    actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("asks.id", id)
	if owned {
		c.rewriteAuthor("asks", id)
	}
	return id
}

func (c *actorRowCase) seedComment(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":  "Seeded comment body.",
		"actor": actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("comments.id", id)
	if owned {
		c.rewriteAuthor("comments", id)
	}
	return id
}

func (c *actorRowCase) seedResolvedComment(issueKey string) string {
	c.t.Helper()
	id := c.seedComment(issueKey, false)
	c.seedCall(http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusOK)
	return id
}

func (c *actorRowCase) seedSuggestion(issueKey string) string {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":       "Suggested wording",
		"anchor":     map[string]any{"artifact": "spec", "quote": "alpha beta"},
		"suggestion": map[string]string{"replace_with": "omega"},
		"actor":      actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("comments.id", id)
	return id
}

func (c *actorRowCase) seedMessage(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body":  "Seeded message body.",
		"actor": actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	if owned {
		c.rewriteAuthor("messages", id)
	}
	return id
}

// seedMentionedComment writes a comment mentioning actorRowOtherSession, which the stack's
// listener knows, so attempt 1 is a real delivery that session owns, and records what the write
// made (recordMention).
func (c *actorRowCase) seedMentionedComment(issueKey string) (commentID, target string) {
	c.t.Helper()
	// A case that lapses its target (lapseDeliveryTarget) sends this seed to the target unregistered.
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) != identifierTargetLapsed {
		c.registerListenerSession(actorRowOtherSession, []string{})
	}
	target = "session:" + actorRowOtherSession
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":     "A question for the other session.",
		"mentions": []map[string]string{{"target": target}},
		"delivery": "steer",
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	m := actorRowMention{commentID: actorRowExtractID(c.t, ans.body)}
	if err := c.stack.Pool.QueryRow(context.Background(), `
		SELECT c.created_at, e.id::text, e.created_at
		FROM comments c JOIN events e ON e.type = 'comment.created' AND e.payload->>'id' = c.id::text
		WHERE c.id = $1::uuid`, m.commentID).Scan(&m.commentAt, &m.eventID, &m.eventAt); err != nil {
		c.t.Fatalf("read seeded comment %s and its comment.created event (%s/%s on %s): %v", m.commentID, c.entry.ID, c.form, c.stack.Role, err)
	}
	m.envelopeID = c.mentionEnvelope(m.commentID, target)
	c.recordMention(m)
	return m.commentID, target
}

// actorRowMention is what a seeded mention made: the comment, its comment.created event, which a
// delivery of the comment sends again, the times of the two, and the envelope attempt 1 went in.
type actorRowMention struct {
	commentID, eventID, envelopeID string
	commentAt, eventAt             time.Time
}

// recordMention records what a seeded mention made, in one order on every build.
func (c *actorRowCase) recordMention(m actorRowMention) {
	c.recordSeed("comments.id", m.commentID)
	c.recordSeed("events.id", m.eventID)
	c.recordSeedTime("comments.created_at", m.commentAt)
	c.recordSeedTime("events.created_at", m.eventAt)
	c.recordSeed("comment_deliveries.envelope_id", m.envelopeID)
}

// mentionEnvelope is the envelope attempt 1 of the comment's mention of target was sent in. The
// comment's answer carries the attempt pending, because W's mention sender and B's and H's relay
// send it after the commit, so the envelope is read from the attempt's own row once that send has
// stored it, before the case's request opens its window.
func (c *actorRowCase) mentionEnvelope(commentID, target string) string {
	c.t.Helper()
	return c.attemptEnvelope(fmt.Sprintf("comment_deliveries row (comment_id %s, target %s, attempt 1)", commentID, target),
		`SELECT envelope_id, state FROM comment_deliveries WHERE comment_id = $1::uuid AND target = $2 AND attempt = 1`, commentID, target)
}

// attemptEnvelope is the envelope_id of the delivery attempt row query reads, with its state, once
// the row holds one; row names the row in the failure.
func (c *actorRowCase) attemptEnvelope(row, query string, args ...any) string {
	c.t.Helper()
	return testwait.Until(c.t, fmt.Sprintf("%s %s seeded for %s/%s to hold an envelope_id", c.stack.Role, row, c.entry.ID, c.form), func() (string, bool) {
		var envelope *string
		var state string
		err := c.stack.Pool.QueryRow(context.Background(), query, args...).Scan(&envelope, &state)
		if err == nil && envelope != nil && *envelope != "" {
			return *envelope, true
		}
		return fmt.Sprintf("state %q, read error %v", state, err), false
	})
}

// seedTargetedMessage writes an issue message targeting actorRowOtherSession, which the stack's
// listener knows, so attempt 1 is a real delivery that session owns, and records what the write
// made (recordTargetedMessage). Attempt 1's envelope is read as mentionEnvelope reads a mention's.
func (c *actorRowCase) seedTargetedMessage(issueKey string) string {
	c.t.Helper()
	// A case that lapses its target (lapseDeliveryTarget) sends this seed to the target unregistered.
	if identifierDeliveryTargetStep(c.entry.Method, c.entry.Pattern) != identifierTargetLapsed {
		c.registerListenerSession(actorRowOtherSession, []string{})
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body":     "A message for the other session.",
		"target":   "session:" + actorRowOtherSession,
		"delivery": "steer",
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	m := actorRowTargetedMessage{messageID: actorRowExtractID(c.t, ans.body)}
	m.messageAt = c.seedRowTime(`SELECT created_at FROM messages WHERE id = $1::uuid`, m.messageID)
	m.envelopeID = c.attemptEnvelope(fmt.Sprintf("message_deliveries row (message_id %s, attempt 1)", m.messageID),
		`SELECT envelope_id, state FROM message_deliveries WHERE message_id = $1::uuid AND attempt = 1`, m.messageID)
	c.recordTargetedMessage(m)
	return m.messageID
}

// actorRowTargetedMessage is what a seeded targeted message made: the message; the time it was
// written, which a delivery of the message sends again; and the envelope attempt 1 went in, which
// a reply keeps in that attempt's row as it settles it (api's answerMessageDelivery).
type actorRowTargetedMessage struct {
	messageID, envelopeID string
	messageAt             time.Time
}

// recordTargetedMessage records what a seeded targeted message made, in one order on every build.
func (c *actorRowCase) recordTargetedMessage(m actorRowTargetedMessage) {
	c.recordSeed("messages.id", m.messageID)
	c.recordSeedTime("messages.created_at", m.messageAt)
	c.recordSeed("message_deliveries.envelope_id", m.envelopeID)
}

// seedDirectMessage writes a person's aside to actorRowOtherSession, which the stack's listener
// knows, so the send's own first attempt is a fresh one that session owns, as the reply-path
// captures sent it. No session id holding a control character can own a delivery
// (model.ParseRoute), so every form of an accept is sent against this delivery a clean session owns.
func (c *actorRowCase) seedDirectMessage() string {
	c.t.Helper()
	c.registerListenerSession(actorRowOtherSession, []string{})
	ans := c.seedCall(http.MethodPost, "/api/v1/agents/"+url.PathEscape(actorRowOtherSession)+"/messages", map[string]any{
		"body":     "A direct message from the person.",
		"delivery": "aside",
	}, credPersonCookie, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	return id
}

func (c *actorRowCase) seedSessionGroup() string {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name":     fmt.Sprintf("seed-grp-%s-%d", strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq),
		"sessions": []string{fmt.Sprintf("seed-member-%s-%d", strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq)},
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("delivery_session_groups.id", id)
	return id
}

func (c *actorRowCase) priorityID(prefix string) string {
	return fmt.Sprintf("%s-%s-%d", prefix, strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq)
}

func (c *actorRowCase) seedPriority() string {
	c.t.Helper()
	id := c.priorityID("seed")
	c.seedCall(http.MethodPost, "/api/v1/priorities", map[string]any{
		"id":    id,
		"title": "Seed priority",
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	c.recordSeed("priority_nodes.id", id)
	return id
}

const actorRowVerificationDoc = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe suite passes.\n:::\n"

func (c *actorRowCase) seedVerificationIssue() actorRowIssue {
	c.t.Helper()
	issue := c.seedIssue()
	c.seedDoc("/api/v1/issues/"+issue.Key, "verification.md", actorRowVerificationDoc)
	return issue
}

func actorRowResultBody(actor map[string]string) map[string]any {
	return map[string]any{
		"check":            "k1",
		"surface":          "cli",
		"run":              "go test ./...",
		"observed":         "every test passed",
		"commit":           idRefGitHubCommit,
		"negative_control": "broke the check and watched it fail",
		"verdict":          "pass",
		"actor":            actor,
	}
}

func (c *actorRowCase) seedResult(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/results", actorRowResultBody(actorRowSession(author)), credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	if owned && c.needsOwnershipRewrite() {
		c.seedSQL(`UPDATE check_results SET session = $1, actor = $2::jsonb WHERE id = $3::uuid`,
			c.actorID, actorRowMarshal(c.t, c.actorMap()), id)
	}
	c.recordSeed("check_results.id", id)
	return id
}

type actorRowLens struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

func (c *actorRowCase) seedLens(issueKey, kind string) actorRowLens {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/lenses", map[string]any{
		"on":    "dispatch://" + issueKey + "/spec",
		"kind":  kind,
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	return c.recordLens(ans)
}

// seedLensAs invokes the lens on a personal token, so the person the token acts for is its author.
func (c *actorRowCase) seedLensAs(issueKey, kind, token string) actorRowLens {
	c.t.Helper()
	ans := c.seedCallBearer(http.MethodPost, "/api/v1/issues/"+issueKey+"/lenses", map[string]any{
		"on":    "dispatch://" + issueKey + "/spec",
		"kind":  kind,
		"actor": actorRowSession(actorRowSeedSession),
	}, token, http.StatusCreated)
	return c.recordLens(ans)
}

func (c *actorRowCase) recordLens(ans httpAnswer) actorRowLens {
	c.t.Helper()
	var out actorRowLens
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		c.t.Fatalf("decode seeded lens: err=%v body=%s", err, string(ans.body))
	}
	c.recordSeed("graph_nodes.id", out.ID)
	c.recordSeed("graph_nodes.address", out.Address)
	return out
}

// multipartUpload is an upload's multipart body: a name, the actor as a form field or in the
// query (where the v1 reader's r.FormValue takes the query first), and one file part.
func (c *actorRowCase) multipartUpload(ownerPath, name, fileType, fileContent string, actorInQuery bool) (string, string, http.Header) {
	c.t.Helper()
	actorJSON := actorRowMarshal(c.t, c.actorMap())
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("name", name); err != nil {
		c.t.Fatal(err)
	}
	if !actorInQuery {
		if err := mw.WriteField("actor", actorJSON); err != nil {
			c.t.Fatal(err)
		}
	}
	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	partHeader.Set("Content-Type", fileType)
	part, err := mw.CreatePart(partHeader)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := part.Write([]byte(fileContent)); err != nil {
		c.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		c.t.Fatal(err)
	}
	path := ownerPath + "/artifacts"
	if actorInQuery {
		path += "?actor=" + url.QueryEscape(actorJSON)
	}
	return path, buf.String(), http.Header{"Content-Type": {mw.FormDataContentType()}}
}

func actorRowMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func actorRowExtractID(t *testing.T, body []byte) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("decode id response: %v (body=%s)", err, string(body))
	}
	if id, ok := obj["id"].(string); ok && id != "" {
		return id
	}
	for _, key := range []string{"ask", "comment", "message", "result", "group", "priority", "artifact"} {
		if sub, ok := obj[key].(map[string]any); ok {
			if id, ok := sub["id"].(string); ok && id != "" {
				return id
			}
		}
	}
	t.Fatalf("response holds no id: %s", string(body))
	return ""
}

// actorRowSeedComparison is the W-to-B comparison of a seeded case's request effects: the case's
// binder (actorRowBindDifferences) run over the two programs' seed records, with answers that
// carry no body, as a 204 does, and the comparison of the two effects under what it bound. It
// answers whether they compared equal and how many of the binder's checks failed.
func actorRowSeedComparison(t *testing.T, binder *identifierIDBinder, left, right *actorRowRecord, lEffects, rEffects *identifierRequestEffectDelta) (equal bool, failed int) {
	t.Helper()
	built := &identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
	failed = identifierRunSoftly(t, func(tb testing.TB) {
		actorRowBindDifferences(tb, built, &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}, left, right, httpAnswer{}, httpAnswer{}, binder, nil)
	})
	answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
	}
	w, b := answer(lEffects), answer(rEffects)
	res := compareIdentifierAnswersUnrecorded(w, b, identifierRefusalBuildWToBConfig(w, b, identifierRefusalBuildWToB{
		Binder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths,
	}))
	return res.Equal, failed
}

// actorRowMentionRecord is the seed record of a build whose seeds wrote the mentions ms, in order.
func actorRowMentionRecord(ms ...actorRowMention) *actorRowRecord {
	c := &actorRowCase{}
	for _, m := range ms {
		c.recordMention(m)
	}
	return &actorRowRecord{seeds: c.seeds, seedTimes: c.seedTimes}
}

// TestActorRowSeedTimesBindInSeedOrder holds a time a seeded row holds, which the request sends
// again, to the time each program's own seeds recorded, paired in seed order and bound as
// preexisting: a delivery of a seeded mention publishes the comment.created event the seed wrote,
// with the event's id and time and the comment's time, all from before the request's window. No
// recorded time, a time paired with the other side's, another row's time, times recorded in
// another order and an event the seeds did not write each stay unbound.
func TestActorRowSeedTimesBindInSeedOrder(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lSeeded := actorRowMention{
		commentID: "0195d1a0-3242-7000-8000-0000000000c1", eventID: "370", envelopeID: "0195d1a0-3242-7000-8000-0000000000e1",
		commentAt: lWin.Start.Add(-time.Hour), eventAt: lWin.Start.Add(-time.Hour + 3*time.Millisecond),
	}
	rSeeded := actorRowMention{
		commentID: "0195d1a0-3242-7000-8000-0000000000c2", eventID: "498", envelopeID: "0195d1a0-3242-7000-8000-0000000000e2",
		commentAt: rWin.Start.Add(-time.Hour), eventAt: rWin.Start.Add(-time.Hour + 5*time.Millisecond),
	}
	delivery := func(win identifierTimeWindow, m actorRowMention) *identifierRequestEffectDelta {
		event, _ := json.Marshal(map[string]any{"event": map[string]any{
			"id": json.Number(m.eventID), "type": "comment.created", "created_at": m.eventAt.Format(time.RFC3339Nano),
			"payload": map[string]any{"id": m.commentID, "created_at": m.commentAt.Format(time.RFC3339Nano)},
		}})
		data, _ := json.Marshal(map[string]string{"event_id": strings.Repeat("e", 32), "payload": string(event)})
		message := map[string]any{
			"stream": "S", "sequence": json.Number("1"), "subject": "notifications.agent." + actorRowOtherSession,
			"headers": map[string]any{}, "data": identifierEffectPayload(data),
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{"nats": {message}}, Window: win,
		}
	}
	left, right := actorRowMentionRecord(lSeeded), actorRowMentionRecord(rSeeded)
	if equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), left, right, delivery(lWin, lSeeded), delivery(rWin, rSeeded)); !equal || failed > 0 {
		t.Fatalf("the event and the times each program's own seeds recorded must bind (equal=%t, failed binder checks=%d)", equal, failed)
	}

	unrecorded := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seedTimes = nil
		return &out
	}
	reordered := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seedTimes = slices.Clone(rec.seedTimes)
		slices.Reverse(out.seedTimes)
		return &out
	}
	otherSide, otherRow, otherEvent := rSeeded, rSeeded, rSeeded
	otherSide.commentAt = lSeeded.commentAt
	otherRow.commentAt = rSeeded.commentAt.Add(time.Millisecond)
	otherEvent.eventID = "499"
	for _, c := range []struct {
		name        string
		left, right *actorRowRecord
		sent        actorRowMention
		binderFails bool
	}{
		{"no-time-recorded", unrecorded(left), unrecorded(right), rSeeded, false},
		{"the-other-side's-time-recorded", left, actorRowMentionRecord(otherSide), rSeeded, false},
		{"another-row's-time-recorded", left, actorRowMentionRecord(otherRow), rSeeded, false},
		{"times-recorded-in-another-order", left, reordered(right), rSeeded, true},
		{"an-event-the-seeds-did-not-write-sent", left, right, otherEvent, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), c.left, c.right, delivery(lWin, lSeeded), delivery(rWin, c.sent))
			if equal {
				t.Fatal("the delivery's effects must not compare equal")
			}
			if (failed > 0) != c.binderFails {
				t.Fatalf("failed binder checks=%d, want failures: %t", failed, c.binderFails)
			}
		})
	}
}

// TestActorRowSeededRowTimesBindWhereAWriteCopiesThem holds a time of a row a case seeded, which a
// removal or an edit copies into the event it appends and into that event's notification (the
// document's created_at in artifact.removed, the cleared claim's time in issue.released, the
// comment's created_at in comment.edited), to the time each program's own seed recorded. No
// recorded time, the other side's time recorded, another row's time sent and another row's time
// recorded each stay unbound.
func TestActorRowSeededRowTimesBindWhereAWriteCopiesThem(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lAt, rAt := lWin.Start.Add(-5*time.Second), rWin.Start.Add(-4*time.Second+7*time.Millisecond)
	for _, copied := range []struct {
		source, event string
		payload       func(at string) map[string]any
	}{
		{"artifacts.created_at", "artifact.removed", func(at string) map[string]any {
			return map[string]any{"artifact": map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000a9", "created_at": at}}
		}},
		{"issues.claimed_at", "issue.released", func(at string) map[string]any {
			return map[string]any{"claim": nil, "previous_claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "sess-ord"}, "at": at}}
		}},
		{"comments.created_at", "comment.edited", func(at string) map[string]any {
			return map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000c9", "created_at": at}
		}},
	} {
		appended := func(win identifierTimeWindow, at time.Time) *identifierRequestEffectDelta {
			event := map[string]any{
				"id": json.Number("5"), "type": copied.event, "created_at": win.Start.Add(time.Second).Format(time.RFC3339Nano),
				"payload": copied.payload(at.Format(time.RFC3339Nano)),
			}
			text, _ := json.Marshal(event)
			data, _ := json.Marshal(map[string]string{"event_id": "dispatch-5", "payload": string(text)})
			return &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"events": {{Key: "id=5", Columns: map[string]any{"operation": "added", "after": event}}}},
				Probes: map[string]int64{},
				Calls: map[string][]map[string]any{"nats": {{
					"stream": "S", "sequence": json.Number("1"), "subject": "notifications.dispatch.issue.K-1." + copied.event,
					"headers": map[string]any{}, "data": identifierEffectPayload(data),
				}}},
				Window: win,
			}
		}
		recorded := func(at time.Time) *actorRowRecord {
			return &actorRowRecord{seedTimes: []actorRowSeedTime{{source: copied.source, at: at}}}
		}
		t.Run(copied.source, func(t *testing.T) {
			if equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), recorded(lAt), recorded(rAt), appended(lWin, lAt), appended(rWin, rAt)); !equal || failed > 0 {
				t.Fatalf("the time each program's own seed recorded must bind in the event and its notification (equal=%t, failed binder checks=%d)", equal, failed)
			}
			for _, c := range []struct {
				name        string
				left, right *actorRowRecord
				sent        time.Time
			}{
				{"no-time-recorded", &actorRowRecord{}, &actorRowRecord{}, rAt},
				{"the-other-side's-time-recorded", recorded(lAt), recorded(lAt), rAt},
				{"another-row's-time-sent", recorded(lAt), recorded(rAt), rAt.Add(time.Millisecond)},
				{"another-row's-time-recorded", recorded(lAt), recorded(rAt.Add(time.Millisecond)), rAt},
			} {
				t.Run(c.name, func(t *testing.T) {
					equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), c.left, c.right, appended(lWin, lAt), appended(rWin, c.sent))
					if equal || failed > 0 {
						t.Fatalf("the write's effects must differ with every binder check passing (equal=%t, failed binder checks=%d)", equal, failed)
					}
				})
			}
		})
	}
}

// TestActorRowSeedBindingsRejectOtherRows holds a value a case's seed created to its counterpart
// from the other program's seeds, in seed order: the envelope a seeded mention's attempt 1 went in
// binds where a reply changes that attempt's row. No recorded envelope, another attempt's
// envelope, another seeded mention's envelope, mentions recorded in another order and seeds
// recorded in another order each leave it unbound.
func TestActorRowSeedBindingsRejectOtherRows(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	seeded := func(commentID, eventID, envelopeID string, at time.Time) actorRowMention {
		return actorRowMention{commentID: commentID, eventID: eventID, envelopeID: envelopeID, commentAt: at, eventAt: at}
	}
	lA := seeded("0195d1a0-3242-7000-8000-0000000000c1", "370", "0195d1a0-3242-7000-8000-0000000000e1", lWin.Start.Add(-time.Hour))
	lB := seeded("0195d1a0-3242-7000-8000-0000000000c3", "372", "0195d1a0-3242-7000-8000-0000000000e3", lWin.Start.Add(-time.Hour+time.Second))
	rA := seeded("0195d1a0-3242-7000-8000-0000000000c2", "498", "0195d1a0-3242-7000-8000-0000000000e2", rWin.Start.Add(-time.Hour))
	rB := seeded("0195d1a0-3242-7000-8000-0000000000c4", "500", "0195d1a0-3242-7000-8000-0000000000e4", rWin.Start.Add(-time.Hour+time.Second))
	const lReply, rReply = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000d2"
	reply := func(win identifierTimeWindow, m actorRowMention, envelopeID, replyID string) *identifierRequestEffectDelta {
		target := "session:" + actorRowOtherSession
		image := func(replied any) map[string]any {
			return map[string]any{
				"comment_id": m.commentID, "target": target, "attempt": json.Number("1"), "delivery": "steer",
				"envelope_id": envelopeID, "state": "sent", "reply_id": replied,
			}
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"comment_deliveries": {{
				Key:     "comment_id=" + m.commentID + ",target=" + target + ",attempt=1",
				Columns: map[string]any{"operation": "changed", "before": image(nil), "after": image(replyID)},
			}}},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
		}
	}
	// The reply's own id binds through the reply's answer, which these records leave out.
	binder := func(t *testing.T) *identifierIDBinder {
		b := newIdentifierIDBinder()
		if err := b.BindPair(lReply, rReply, "comments.id"); err != nil {
			t.Fatal(err)
		}
		return b
	}
	left, right := actorRowMentionRecord(lA, lB), actorRowMentionRecord(rA, rB)
	if equal, failed := actorRowSeedComparison(t, binder(t), left, right, reply(lWin, lA, lA.envelopeID, lReply), reply(rWin, rA, rA.envelopeID, rReply)); !equal || failed > 0 {
		t.Fatalf("the envelope each program's own seeded mention went in must bind (equal=%t, failed binder checks=%d)", equal, failed)
	}

	withoutEnvelope := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seeds = slices.DeleteFunc(slices.Clone(rec.seeds), func(s actorRowSeed) bool { return s.source == "comment_deliveries.envelope_id" })
		return &out
	}
	swappedSeeds := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seeds = slices.Clone(rec.seeds)
		out.seeds[0], out.seeds[1] = out.seeds[1], out.seeds[0]
		return &out
	}
	for _, c := range []struct {
		name        string
		left, right *actorRowRecord
		envelopeID  string
		binderFails bool
	}{
		{"no-envelope-recorded", withoutEnvelope(left), withoutEnvelope(right), rA.envelopeID, false},
		{"another-attempt's-envelope", left, right, "0195d1a0-3242-7000-8000-0000000000e9", false},
		{"another-seeded-mention's-envelope", left, right, rB.envelopeID, false},
		{"mentions-recorded-in-another-order", left, actorRowMentionRecord(rB, rA), rA.envelopeID, false},
		{"seeds-recorded-in-another-order", left, swappedSeeds(right), rA.envelopeID, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			equal, failed := actorRowSeedComparison(t, binder(t), c.left, c.right, reply(lWin, lA, lA.envelopeID, lReply), reply(rWin, rA, c.envelopeID, rReply))
			if equal {
				t.Fatal("the reply's effects must not compare equal")
			}
			if (failed > 0) != c.binderFails {
				t.Fatalf("failed binder checks=%d, want failures: %t", failed, c.binderFails)
			}
		})
	}
}

// TestActorRowTargetedMessageSeedBindsItsAttemptsEnvelope holds the envelope a seeded targeted
// message's attempt 1 went in to its counterpart from the other program's seeds
// (recordTargetedMessage), where a reply settles that attempt and keeps the envelope in both of the
// row's images. No recorded envelope, another attempt's envelope and seeds recorded in another
// order each leave it unbound.
func TestActorRowTargetedMessageSeedBindsItsAttemptsEnvelope(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	l := actorRowTargetedMessage{messageID: "0195d1a0-3242-7000-8000-0000000000f1", envelopeID: "dba76d02793474f2c88a6cebfe20a8ed", messageAt: lWin.Start.Add(-time.Hour)}
	r := actorRowTargetedMessage{messageID: "0195d1a0-3242-7000-8000-0000000000f2", envelopeID: "f5aff6544d00ca1282bad8d1514844a7", messageAt: rWin.Start.Add(-time.Hour)}
	const lReply, rReply = "0195d1a0-3242-7000-8000-0000000000f3", "0195d1a0-3242-7000-8000-0000000000f4"
	record := func(m actorRowTargetedMessage) *actorRowRecord {
		c := &actorRowCase{}
		c.recordTargetedMessage(m)
		return &actorRowRecord{seeds: c.seeds, seedTimes: c.seedTimes}
	}
	reply := func(win identifierTimeWindow, m actorRowTargetedMessage, envelopeID, replyID string) *identifierRequestEffectDelta {
		image := func(replied any) map[string]any {
			return map[string]any{
				"message_id": m.messageID, "attempt": json.Number("1"), "delivery": "steer", "session_id": actorRowOtherSession,
				"envelope_id": envelopeID, "state": "sent", "reply_id": replied,
			}
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"message_deliveries": {{
				Key:     "message_id=" + m.messageID + ",attempt=1",
				Columns: map[string]any{"operation": "changed", "before": image(nil), "after": image(replyID)},
			}}},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
		}
	}
	// The reply's own id binds through the reply's answer, which these records leave out.
	binder := func(t *testing.T) *identifierIDBinder {
		b := newIdentifierIDBinder()
		if err := b.BindPair(lReply, rReply, "messages.id"); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if equal, failed := actorRowSeedComparison(t, binder(t), record(l), record(r), reply(lWin, l, l.envelopeID, lReply), reply(rWin, r, r.envelopeID, rReply)); !equal || failed > 0 {
		t.Fatalf("the envelope each program's own seeded message went in must bind (equal=%t, failed binder checks=%d)", equal, failed)
	}

	withoutEnvelope := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seeds = slices.DeleteFunc(slices.Clone(rec.seeds), func(s actorRowSeed) bool { return s.source == "message_deliveries.envelope_id" })
		return &out
	}
	swappedSeeds := func(rec *actorRowRecord) *actorRowRecord {
		out := *rec
		out.seeds = slices.Clone(rec.seeds)
		out.seeds[0], out.seeds[1] = out.seeds[1], out.seeds[0]
		return &out
	}
	for _, c := range []struct {
		name        string
		left, right *actorRowRecord
		envelopeID  string
		binderFails bool
	}{
		{"no-envelope-recorded", withoutEnvelope(record(l)), withoutEnvelope(record(r)), r.envelopeID, false},
		{"another-attempt's-envelope", record(l), record(r), "0b5c3a96e1d24f7f8a1c2e3d4f5a6b7c", false},
		{"seeds-recorded-in-another-order", record(l), swappedSeeds(record(r)), r.envelopeID, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			equal, failed := actorRowSeedComparison(t, binder(t), c.left, c.right, reply(lWin, l, l.envelopeID, lReply), reply(rWin, r, c.envelopeID, rReply))
			if equal {
				t.Fatal("the reply's effects must not compare equal")
			}
			if (failed > 0) != c.binderFails {
				t.Fatalf("failed binder checks=%d, want failures: %t", failed, c.binderFails)
			}
		})
	}
}

// TestActorRowPatchedIssueSeedsBindItsSearchRows holds the ids a patched issue's seeds created,
// which the patch's rewrite of the issue's search rows names (its first event as
// search_text_versions.event_id, its spec's head version in search_coverage_issues.inputs), to the
// other program's ids recorded in the same seed order. No recorded ids, another event, another
// version and seeds recorded in another order each leave them unbound.
func TestActorRowPatchedIssueSeedsBindItsSearchRows(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	type seeded struct {
		artifact, event, version string
		created                  time.Time
	}
	l := seeded{"0195d1a0-3242-7000-8000-0000000000b1", "580", "0195d1a0-3242-7000-8000-0000000000b3", lWin.Start.Add(-time.Hour)}
	r := seeded{"0195d1a0-3242-7000-8000-0000000000b2", "538", "0195d1a0-3242-7000-8000-0000000000b4", rWin.Start.Add(-time.Hour)}
	record := func(s seeded, sources ...string) *actorRowRecord {
		values := map[string]string{"issues.key": "K-1", "artifacts.id": s.artifact, "events.id": s.event, "artifact_versions.id": s.version}
		c := &actorRowCase{}
		for _, source := range sources {
			c.recordSeed(source, values[source])
		}
		return &actorRowRecord{seeds: c.seeds}
	}
	all := []string{"issues.key", "artifacts.id", "events.id", "artifact_versions.id"}
	// Both xmin parts of the inputs are written as having no row, so beside each side's own creation
	// time the inputs differ only by the spec version's id, the one part a binding must explain.
	patched := func(win identifierTimeWindow, s seeded, event, version string) *identifierRequestEffectDelta {
		epoch := fmt.Sprintf("%d.%06d", s.created.Unix(), s.created.Nanosecond()/int(time.Microsecond))
		text := func(search string) map[string]any {
			return map[string]any{
				"kind": "issue", "id": "K-1", "event_seq": json.Number("1"), "event_id": json.Number(event), "spec_artifact_id": s.artifact,
				"spec_version": json.Number("1"), "body": "Actor row seed issue", "body_from": "event", "search": search,
			}
		}
		coverage := func(hash, title string) map[string]any {
			return map[string]any{"key": "K-1", "has_text": true, "matched": false, "model": "", "dead": false, "inputs": epoch + ":K-1:-:" + version + ":-:" + hash + ":" + title}
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{
				"search_text_versions": {{Key: "kind=issue,id=K-1,event_seq=1", Columns: map[string]any{
					"operation": "changed", "before": text("'seed':5A"), "after": text("'seed'"),
				}}},
				"search_coverage_issues": {{Key: "key=K-1", Columns: map[string]any{
					"operation": "changed", "before": coverage("cf4b6098", "Actor row seed issue"), "after": coverage("7d1b7014", "Patched issue title"),
				}}},
			},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
		}
	}
	if equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), record(l, all...), record(r, all...), patched(lWin, l, l.event, l.version), patched(rWin, r, r.event, r.version)); !equal || failed > 0 {
		t.Fatalf("the event and the version each program's own seeds created must bind (equal=%t, failed binder checks=%d)", equal, failed)
	}
	for _, c := range []struct {
		name           string
		left, right    *actorRowRecord
		event, version string
		binderFails    bool
	}{
		{"no-patched-issue-ids-recorded", record(l, all[:2]...), record(r, all[:2]...), r.event, r.version, false},
		{"the-patch's-own-event", record(l, all...), record(r, all...), "539", r.version, false},
		{"another-version", record(l, all...), record(r, all...), r.event, "0195d1a0-3242-7000-8000-0000000000b6", false},
		{"seeds-recorded-in-another-order", record(l, all...), record(r, "issues.key", "artifacts.id", "artifact_versions.id", "events.id"), r.event, r.version, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			equal, failed := actorRowSeedComparison(t, newIdentifierIDBinder(), c.left, c.right, patched(lWin, l, l.event, l.version), patched(rWin, r, c.event, c.version))
			if equal {
				t.Fatal("the patch's effects must not compare equal")
			}
			if (failed > 0) != c.binderFails {
				t.Fatalf("failed binder checks=%d, want failures: %t", failed, c.binderFails)
			}
		})
	}
}

// TestActorRowSingletonTimesBindTheirOwnRequestsRead holds a time of the one delivery_settings row,
// which every form of a stack rewrites, to the row as the case's exchange hook read it on each
// side's own stack right after that side's own request. The time a later form wrote, the other
// side's time, and a time no read or only a failed read holds each leave it unbound, a difference.
func TestActorRowSingletonTimesBindTheirOwnRequestsRead(t *testing.T) {
	t.Parallel()
	const seq = 3242039
	key := strconv.Itoa(seq)
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lAt, rAt := lWin.Start.Add(time.Second), rWin.Start.Add(time.Second)
	lLater, rLater := lAt.Add(30*time.Minute), rAt.Add(30*time.Minute)
	sources := actorRowTimes("delivery_settings", "updated_at")
	own := func(at time.Time) []identifierExchangeRead {
		return []identifierExchangeRead{{Method: http.MethodPut, Moment: identifierAfterExchange, Value: actorRowSharedTimes{"delivery_settings.updated_at": at}}}
	}
	failed := own(rAt)
	failed[0].Err = errors.New("read failed")
	// compare binds the two answers from the reads each stack holds for the case. Each stack also
	// holds what a later form left in the row, under that form's own key, which a read when the
	// comparison runs would find.
	compare := func(t *testing.T, lReads, rReads []identifierExchangeRead) identifierComparisonResult {
		t.Helper()
		lStack, rStack := &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}
		for _, side := range []struct {
			stack *identifierRoleStack
			reads []identifierExchangeRead
			later time.Time
		}{{lStack, lReads, lLater}, {rStack, rReads, rLater}} {
			side.stack.keepExchangeRead(strconv.Itoa(seq+1), own(side.later)[0])
			for _, read := range side.reads {
				side.stack.keepExchangeRead(key, read)
			}
		}
		body := func(at time.Time) []byte {
			return []byte(`{"deploy_repo":"acme/widgets","updated_at":"` + at.Format(time.RFC3339Nano) + `"}` + "\n")
		}
		lBody, rBody := body(lAt), body(rAt)
		built := identifierBuiltRequest{
			Method: http.MethodPut, ExchangeHook: identifierExchangeHook{Key: key},
			IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{},
		}
		binder := newIdentifierIDBinder()
		left := &actorRowRecord{project: "ARSINGLE", seededAt: lWin.Start.Add(-time.Second)}
		right := &actorRowRecord{project: "ARSINGLE", seededAt: rWin.Start.Add(-time.Second)}
		actorRowBindDifferences(t, &built, lStack, rStack, left, right,
			httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder, sources)
		return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, nil, nil), actRowEffectAnswer(rBody, nil, rWin, nil, nil), built, binder)
	}

	t.Run("only-a-case-whose-sources-read-a-shared-row-reads-it", func(t *testing.T) {
		if hook := actorRowSharedTimesHook(seq, actorRowProjectSources); hook.Read == nil || hook.Key != key {
			t.Errorf("project sources: hook key %q reads=%t, want key %s and a read", hook.Key, hook.Read != nil, key)
		}
		if hook := actorRowSharedTimesHook(seq, actorRowSessionGroupSources); hook.Read != nil || hook.Key != "" {
			t.Errorf("session group sources read no shared row, yet their hook reads under key %q", hook.Key)
		}
	})
	t.Run("each-side's-own-read-binds", func(t *testing.T) {
		res := compare(t, own(lAt), own(rAt))
		if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "$.updated_at" && b.Source == "delivery_settings.updated_at"
		}) {
			t.Fatalf("the time each side's own request left in the row must bind $.updated_at: %v", res.Differences)
		}
	})
	for _, c := range []struct {
		name        string
		left, right []identifierExchangeRead
	}{
		{"a-later-form's-time-fails", own(lLater), own(rAt)},
		{"the-other-side's-time-fails", own(lAt), own(lAt)},
		{"no-read-fails", own(lAt), nil},
		{"a-failed-read-fails", own(lAt), failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := compare(t, c.left, c.right)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.updated_at ") }) {
				t.Fatalf("$.updated_at must stay a difference: %v", res.Differences)
			}
		})
	}
}

// TestActorRowDesignGatePublishedAtBindsItsOwnPublication holds the published_at a design gate
// publish answers to the publication row of the case's own issue on each side's own database,
// written after that side's seeds and held to that side's own window, and the Content-Length the
// time's text lengthens to the bodies the binding makes equal. The issue's sources without the
// publication's, another case's publication time, the other side's time and a time of the case's
// own row outside its side's window each leave $.published_at a difference.
func TestActorRowDesignGatePublishedAtBindsItsOwnPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 12, 19, 23, 23, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(-4 * time.Second), End: start.Add(-2 * time.Second)}
	// Go writes the left time with five digits of fraction and the right with six, so the two bodies
	// differ in length by the time's text alone.
	lAt, rAt := lWin.Start.Add(634570*time.Microsecond), rWin.Start.Add(491547*time.Microsecond)
	type side struct {
		stack *identifierRoleStack
		rec   *actorRowRecord
		other time.Time
	}
	open := func(role string, win identifierTimeWindow, at time.Time) side {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		other := at.Add(-time.Second)
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('ARDG', 'ARDG', 'alice'), ('ARDH', 'ARDH', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank) values
				('ARDG-1', 'ARDG', 1, 'Gated', '{"kind":"session","id":"s"}', 'U'),
				('ARDH-1', 'ARDH', 1, 'Another case''s', '{"kind":"session","id":"s"}', 'V')`,
		} {
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: seed the issues: %v", role, err)
			}
		}
		if _, err := pool.Exec(ctx, `insert into design_gate_publications (issue, published_at) values ('ARDG-1', $1), ('ARDH-1', $2)`, at, other); err != nil {
			t.Fatalf("%s: seed the publications: %v", role, err)
		}
		return side{
			stack: &identifierRoleStack{Role: role, Pool: pool},
			rec:   &actorRowRecord{project: "ARDG", tag: "ardg", seededAt: win.Start.Add(-time.Second)},
			other: other,
		}
	}
	left, right := open("B", lWin, lAt), open("H", rWin, rAt)
	compare := func(t *testing.T, sources []actorRowSource, lSent, rSent time.Time) identifierComparisonResult {
		t.Helper()
		body := func(at time.Time) []byte {
			return []byte(`{"issue":"ARDG-1","gates":[{"step":"spec","artifact_id":"0195d1a0-3242-7000-8000-0000000000d1","holds":null}],"open":null,"published_at":"` +
				at.Format(time.RFC3339Nano) + `"}` + "\n")
		}
		lBody, rBody := body(lSent), body(rSent)
		built := identifierBuiltRequest{Method: http.MethodPut, IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
		binder := newIdentifierIDBinder()
		actorRowBindDifferences(t, &built, left.stack, right.stack, left.rec, right.rec,
			httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder, sources)
		length := func(b []byte) http.Header { return http.Header{"Content-Length": {strconv.Itoa(len(b))}} }
		return compareIdentifierAnswersUnrecorded(actRowEffectAnswer(lBody, length(lBody), lWin, nil, nil), actRowEffectAnswer(rBody, length(rBody), rWin, nil, nil),
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths})
	}
	bound := func(res identifierComparisonResult, path, kind string) bool {
		return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Path == path && b.Kind == kind })
	}
	t.Run("each-side's-own-publication-binds", func(t *testing.T) {
		res := compare(t, actorRowDesignGateSources, lAt, rAt)
		if !res.Equal || !bound(res, "$.published_at", "timestamp") || !bound(res, "header:Content-Length", "derived-content-length") {
			t.Fatalf("each side's own publication time must bind $.published_at to its window and derive Content-Length: %v (bindings %v)", res.Differences, res.Bindings)
		}
	})
	unbound := func(t *testing.T, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.published_at ") }) {
			t.Fatalf("$.published_at must stay a difference: %v", res.Differences)
		}
		t.Logf("differences: %v", res.Differences)
	}
	t.Run("the-issue's-sources-alone-fail", func(t *testing.T) { unbound(t, compare(t, actorRowIssueSources, lAt, rAt)) })
	t.Run("another-case's-publication-fails", func(t *testing.T) { unbound(t, compare(t, actorRowDesignGateSources, lAt, right.other)) })
	t.Run("the-other-side's-time-fails", func(t *testing.T) { unbound(t, compare(t, actorRowDesignGateSources, rAt, lAt)) })
	t.Run("a-time-outside-its-window-fails", func(t *testing.T) {
		late := lWin.End.Add(time.Minute)
		if _, err := left.stack.Pool.Exec(ctx, `update design_gate_publications set published_at = $1 where issue = 'ARDG-1'`, late); err != nil {
			t.Fatal(err)
		}
		unbound(t, compare(t, actorRowDesignGateSources, late, rAt))
	})
}
