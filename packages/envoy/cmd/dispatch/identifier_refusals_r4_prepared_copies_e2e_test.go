//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func init() {
	for _, name := range []string{"last-error-notification", "last-error-live-frame", "last-error-reads", "cause-healthz"} {
		registerR4Case(r4Case{
			Name: "copies/" + name, PRow: "P17", DRows: []string{"D29", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedCopies(t, h, name) },
		})
	}
	for _, name := range []string{"deliveries", "feed", "live", "asof", "success-replay", "publication", "audit", "anchor-refresh", "resumed-copy"} {
		registerR4Case(r4Case{
			Name: "historical/" + name, PRow: "P17", DRows: []string{"D37", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedHistorical(t, h, name) },
		})
	}
	registerR4Case(r4Case{
		Name: "historical/broadcast-id-slot", PRow: "P17", DRows: []string{"D37", "D38"},
		Run: r4PreparedHistoricalBroadcastIDSlot,
	})
}

// r4PreparedHistoryDocument is the historical issue's document; each historical comment quotes
// r4PreparedHistoryQuote in it. A refresh appends comment.anchor_refreshed only when an anchor's
// quote or orphaned flag changes (docs refreshAnchors), so the refreshing edit rewrites a word of
// the quote.
const (
	r4PreparedHistoryDocument = "The quick brown fox jumps over the lazy cat."
	r4PreparedHistoryQuote    = "quick brown"
)

func r4PreparedEditDocument(t *testing.T, s *r4PreparedStack, artifactID string, op map[string]any) httpAnswer {
	t.Helper()
	return s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/artifacts/"+url.PathEscape(artifactID)+"/edits",
		r4PreparedJSON(t, map[string]any{
			"ops":   []map[string]any{op},
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}), nil)
}

// r4PreparedFreshnessCut is the transient cut of migration 0156's delivery_freshness notification
// and the hub's HeadRunes copy of it: the first 1,000 characters of the stored last_error.
const r4PreparedFreshnessCut = 1000

// r4PreparedCRAtCutMessage is a GraphQL error message whose CRLF straddles character 1,000 of the
// joined last_error, so the full stored value keeps the pair while the transient 1,000-character
// cut ends in a CR the cut itself made lone.
func r4PreparedCRAtCutMessage(prefixLen int, tag string) string {
	pad := r4PreparedFreshnessCut - 1 - prefixLen - len(tag)
	return tag + strings.Repeat("n", pad) + "\r\n" + strings.Repeat("t", 60)
}

func r4PreparedCopies(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	type observed struct {
		stored    string
		transient string
		cause     string
		health    string
		obs       *r4Observation
		// copies is every table column of the program's database holding the case's tag, with
		// its row count: the persisted copies of the value.
		copies map[string]int
	}
	run := func(role r4PreparedRole) observed {
		gh := r4PreparedNewReconcileGitHub(t)
		// Each pass runs alone in a restarted process, so every value the case reads is one known
		// pass's (identifierPassRecord).
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "copies-"+name, "1h")
		defer stack.stop(t)
		r4PreparedRestartReconcile(t, stack, gh)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		var out observed
		out.obs = r4PreparedNewObservation(role.Name)
		switch name {
		case "last-error-notification", "last-error-live-frame":
			prefixLen, _ := r4PreparedCalibrateGraphQL(t, stack, gh)
			const tag = "R4P17CUT:"
			failure := &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(r4PreparedCRAtCutMessage(prefixLen, tag))}
			var conn *gws.Conn
			var listen *pgx.Conn
			if name == "last-error-notification" {
				var err error
				listen, err = pgx.Connect(context.Background(), stack.DatabaseURL)
				if err != nil {
					t.Fatalf("%s connect for LISTEN: %v", role.Name, err)
				}
				defer listen.Close(context.Background())
				if _, err := listen.Exec(context.Background(), "listen delivery_freshness"); err != nil {
					t.Fatalf("%s LISTEN delivery_freshness: %v", role.Name, err)
				}
				gh.setOverride("graphql", failure)
				identifierObservePass(t, out.obs, "", r4PreparedRestartReconcile(t, stack, gh))
			} else {
				// The pass is held at its search read until the live socket on its process holds
				// its snapshot, so the hub hears the pass's own write.
				failure.Block = true
				gh.setOverride("graphql", failure)
				identifierObservePass(t, out.obs, "", r4PreparedRestartReconcile(t, stack, gh))
				select {
				case <-gh.blocked:
				case <-time.After(r4PreparedWait):
					t.Fatalf("%s the restarted pass never sent its search read", role.Name)
				}
				conn = r4PreparedOpenDeliveryLive(t, stack)
				r4PreparedAwaitSnapshot(t, stack, conn)
				gh.release("graphql")
			}
			out.stored = r4PreparedAwaitLastErrorContaining(t, stack, tag)
			var raw []byte
			if name == "last-error-notification" {
				out.transient, raw = r4PreparedAwaitFreshnessNotification(t, listen, tag)
			} else {
				out.transient, raw = r4PreparedAwaitFreshnessFrame(t, conn, tag)
			}
			decoded, err := decodeStrictJSON(raw)
			if err != nil {
				t.Fatal(err)
			}
			r4PreparedObserveRow(out.obs, "transient", name, map[string]any{"payload": decoded})
			// The payload's last_reconcile_at is the delivery_settings column the notifying trigger
			// copies (migration 0156); the failing pass, which writes last_error alone
			// (delivery/store.go RecordReconcileError), leaves it as the clean pass stored it.
			if payload, _ := decoded.(map[string]any); payload["last_reconcile_at"] != nil {
				r4PreparedRememberStoredTime(t, out.obs, stack, "table:transient["+name+"].payload.last_reconcile_at",
					"delivery_settings[singleton].last_reconcile_at", `select last_reconcile_at from delivery_settings where singleton`)
			}
		case "last-error-reads":
			const tag = "R4P17READ:"
			gh.setOverride("graphql", &r4PreparedReconcileOverride{
				Status: http.StatusOK,
				Body:   r4PreparedGraphQLErrorBody(tag + "A\rB"),
			})
			identifierObservePass(t, out.obs, "", r4PreparedRestartReconcile(t, stack, gh))
			out.stored = r4PreparedAwaitLastErrorContaining(t, stack, tag)
			r4PreparedAssertFreshnessCopies(t, stack, out.stored)
			for _, path := range []string{
				"/api/v2/settings/delivery", "/api/v2/delivery/timeline",
				"/api/v2/delivery/measures", "/api/v2/delivery/pipeline",
			} {
				win := identifierTimeWindow{Start: time.Now()}
				bracket := stack.beginClockBracket(t, http.MethodGet, path)
				answer := stack.call(t, credPersonalPerson, http.MethodGet, path, "", nil)
				clocks := bracket.end(t)
				win.End = time.Now()
				if answer.status != http.StatusOK {
					t.Fatalf("%s copies read status=%d", role.Name, answer.status)
				}
				r4PreparedObserveAnswer(out.obs, path, http.MethodGet, answer, win)
				witnessed := out.obs.Answers[path]
				witnessed.Clocks = clocks
				out.obs.Answers[path] = witnessed
				if path == "/api/v2/delivery/timeline" || path == "/api/v2/delivery/measures" {
					windows := []string{"$.window"}
					computedAt := "$.computed_at"
					if path == "/api/v2/delivery/timeline" {
						windows, computedAt = []string{"$.window", "$.measures.window"}, "$.measures.computed_at"
					}
					root, err := decodeStrictJSON(answer.body)
					if err != nil {
						t.Fatal(err)
					}
					if err := identifierDefaultWindowError(root, windows, computedAt); err != nil {
						t.Errorf("%s GET %s fails its default window's derivations: %v", role.Name, path, err)
					}
				}
			}
			r4PreparedObserveCopySnapshot(t, out.obs, stack, out.stored)
		case "cause-healthz":
			const tag = "R4P17CAUSE:"
			gh.setOverride("graphql", &r4PreparedReconcileOverride{
				Status: http.StatusOK,
				Body:   r4PreparedGraphQLErrorBody(tag + "A\rB"),
			})
			identifierObservePass(t, out.obs, "", r4PreparedRestartReconcile(t, stack, gh))
			out.stored = r4PreparedAwaitLastErrorContaining(t, stack, tag)
			r4PreparedPoll(t, role.Name+" delivery_reconcile cause holding "+tag, r4PreparedWait, func() (string, bool) {
				_, succeeded, cause, found := r4PreparedReadDeliveryCause(t, stack)
				if found && !succeeded && strings.Contains(cause, tag) {
					out.cause = cause
					return "", true
				}
				return fmt.Sprintf("found=%t succeeded=%t", found, succeeded), false
			})
			answer := stack.Process.readHealthz(t, context.Background())
			if entry, ok := answer.reads["delivery_reconcile"]; ok && entry.Cause != nil {
				out.health = *entry.Cause
			}
			if out.health != out.cause {
				t.Errorf("%s copies/cause-healthz: /healthz cause differs from github_read_attempts.cause (%s vs %s)",
					role.Name, r4PreparedShape(out.health), r4PreparedShape(out.cause))
			}
		}
		out.copies = r4PreparedPersistedCopies(t, stack, r4PreparedCopiesTags[name])
		r4PreparedObserveSources(t, out.obs, stack)
		r4PreparedEvidence(t, []string{"D29"}, fmt.Sprintf("role=%s case=%s", role.Name, name),
			"stored="+r4PreparedShape(out.stored), "transient="+r4PreparedShape(out.transient), "cause="+r4PreparedShape(out.cause))
		return out
	}

	var warning, base *observed
	if roles.Warning != nil {
		got := run(*roles.Warning)
		warning = &got
	}
	if roles.Base != nil {
		got := run(*roles.Base)
		base = &got
	}
	head := run(roles.Head)

	// Tested main's copies of these values (9e78cb99): delivery_settings.last_error and
	// github_read_attempts.cause persist; delivery_settings_changed (migration 0156) logs a
	// delivery_changes 'settings' row only for non-freshness columns, and its delivery_freshness
	// notification and the hub frame derived from it (api/delivery_live_hub_freshness.go) are
	// transient; github_read_attempts_notify sends the read's name alone. The scan holds every
	// program to that: any other column holding the value is an unclassified persisted copy.
	owners := map[string]bool{"delivery_settings.last_error": true, "github_read_attempts.cause": true}
	copiesObs := func(got *observed) *r4Observation {
		if got == nil {
			return nil
		}
		obs := got.obs
		for _, column := range slices.Sorted(maps.Keys(got.copies)) {
			r4PreparedObserveRow(obs, "persisted_copies", column, map[string]any{"rows": json.Number(strconv.Itoa(got.copies[column]))})
		}
		for _, copy := range []struct{ name, value string }{
			{"stored", got.stored}, {"transient", got.transient}, {"cause", got.cause}, {"health", got.health},
		} {
			if copy.value != "" {
				r4PreparedObserveRow(obs, "copies", "copy="+copy.name, map[string]any{"value": copy.value})
			}
		}
		return obs
	}
	for column := range head.copies {
		if !owners[column] {
			t.Errorf("copies/%s: %s on %s holds the value, a persisted copy no owner classifies", name, column, roles.Head.Name)
		}
	}
	if base != nil {
		bObs := copiesObs(base)
		var permitted []r4PermittedTransform
		if name == "last-error-reads" || name == "cause-healthz" {
			for _, value := range []struct{ rule, text string }{
				{"P10-last-error", base.stored}, {"P09-cause", base.cause},
			} {
				if r4PreparedHoldsLoneCR(value.text) {
					permitted = append(permitted, r4PreparedPermitCopies(value.rule, bObs, value.text)...)
				}
			}
		}
		r4PreparedCompareWitnessed(t, "copies/"+name, copiesObs(warning), nil, bObs, copiesObs(&head),
			r4ComparisonConfig{}, r4ComparisonConfig{Permitted: identifierUniquePermissions(permitted)})
	}

	switch name {
	case "last-error-notification", "last-error-live-frame":
		for _, side := range []struct {
			role string
			obs  *observed
		}{{"W", warning}, {"B", base}, {roles.Head.Name, &head}} {
			if side.obs == nil {
				continue
			}
			want := text.HeadRunes(side.obs.stored, r4PreparedFreshnessCut)
			if side.obs.transient != want {
				t.Errorf("%s copies/%s: transient copy is not the existing 1,000-character derivation of the stored column (%s vs %s)",
					side.role, name, r4PreparedShape(side.obs.transient), r4PreparedShape(want))
			}
			if !strings.HasSuffix(side.obs.transient, "\r") {
				t.Errorf("%s copies/%s: the fixture did not put a cut-made lone CR at the end of the transient copy (%s)",
					side.role, name, r4PreparedShape(side.obs.transient))
			}
		}
		if r4PreparedHoldsLoneCR(head.stored) {
			t.Errorf("copies/%s: stored last_error holds a lone CR (%s)", name, r4PreparedShape(head.stored))
		}
		if base != nil {
			// The window's timestamps precede the tag; the diagnostic after it has no clock data.
			const tag = "R4P17CUT:"
			r4PreparedRequireSame(t, "copies/"+name+"/stored-crlf",
				base.stored[strings.Index(base.stored, tag):], head.stored[strings.Index(head.stored, tag):])
		}
	case "last-error-reads", "cause-healthz":
		for _, value := range []struct{ name, text string }{
			{"last_error", head.stored}, {"cause", head.cause}, {"health", head.health},
		} {
			if r4PreparedHoldsLoneCR(value.text) {
				t.Errorf("copies/%s: newly stored or served %s holds a lone CR", name, value.name)
			}
		}
	}
}

// r4PreparedCopiesTags is the tag each copies case's failure text carries.
var r4PreparedCopiesTags = map[string]string{
	"last-error-notification": "R4P17CUT:", "last-error-live-frame": "R4P17CUT:",
	"last-error-reads": "R4P17READ:", "cause-healthz": "R4P17CAUSE:",
}

// r4PreparedPersistedCopies scans every text, character, JSON and array column of the program's
// database for tag and answers each column holding it, as table.column, with its row count.
func r4PreparedPersistedCopies(t *testing.T, s *r4PreparedStack, tag string) map[string]int {
	t.Helper()
	ctx := context.Background()
	rows, err := s.Pool.Query(ctx, `
		select c.table_name, c.column_name from information_schema.columns c
		join information_schema.tables tb on tb.table_schema = c.table_schema and tb.table_name = c.table_name
		where c.table_schema = 'public' and tb.table_type = 'BASE TABLE'
		  and c.data_type in ('text', 'character varying', 'character', 'json', 'jsonb', 'ARRAY')
		order by c.table_name, c.column_name`)
	if err != nil {
		t.Fatalf("%s list text columns: %v", s.Role, err)
	}
	type column struct{ table, name string }
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.table, &c.name); err != nil {
			t.Fatalf("%s scan column list: %v", s.Role, err)
		}
		columns = append(columns, c)
	}
	rows.Close()
	found := map[string]int{}
	for _, c := range columns {
		var count int
		query := fmt.Sprintf(`select count(*) from %s where strpos(%s::text, $1) > 0`, pgx.Identifier{c.table}.Sanitize(), pgx.Identifier{c.name}.Sanitize())
		if err := s.Pool.QueryRow(ctx, query, tag).Scan(&count); err != nil {
			t.Fatalf("%s scan %s.%s: %v", s.Role, c.table, c.name, err)
		}
		if count > 0 {
			found[c.table+"."+c.name] = count
		}
	}
	return found
}

func r4PreparedAwaitFreshnessNotification(t *testing.T, conn *pgx.Conn, tag string) (string, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4PreparedWait)
	defer cancel()
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("waited for a delivery_freshness notification holding %s: %v", tag, err)
		}
		var row struct {
			LastError *string `json:"last_error"`
		}
		if err := json.Unmarshal([]byte(notification.Payload), &row); err != nil {
			t.Fatalf("decode delivery_freshness payload: %v", err)
		}
		if row.LastError != nil && strings.Contains(*row.LastError, tag) {
			return *row.LastError, []byte(notification.Payload)
		}
	}
}

// r4PreparedLiveSub is the subscription r4PreparedOpenDeliveryLive makes.
const r4PreparedLiveSub = "r4p17"

// r4PreparedOpenDeliveryLive opens GET /ws/live as a signed-in tab and subscribes it to the
// delivery timeline view, so the hub sends it every freshness frame.
func r4PreparedOpenDeliveryLive(t *testing.T, s *r4PreparedStack) *gws.Conn {
	t.Helper()
	header := http.Header{
		"Cookie": {s.Creds.PersonCookie.Name + "=" + s.Creds.PersonCookie.Value},
		"Origin": {idRefCanonicalOrigin},
		"Host":   {idRefCanonicalHost},
	}
	dialer := *gws.DefaultDialer
	target := strings.Replace(s.Process.url("/ws/live"), "http://", "ws://", 1) + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	conn, response, err := dialer.Dial(target, header)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s open the live socket: %v (%s)", s.Role, err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	identifierLiveSubscribe(t, s.identifierRoleStack, conn, r4PreparedLiveSub, map[string]any{"kind": "timeline", "window": map[string]any{"preset": 7}})
	return conn
}

// r4PreparedAwaitSnapshot reads conn up to the snapshot answering r4PreparedOpenDeliveryLive's
// subscription, and answers it.
func r4PreparedAwaitSnapshot(t *testing.T, s *r4PreparedStack, conn *gws.Conn) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(r4PreparedWait))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s read the delivery snapshot: %v", s.Role, err)
		}
		var frame struct {
			Type string `json:"type"`
			Sub  string `json:"sub"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == "error" {
			t.Fatalf("%s the delivery snapshot subscription was refused", s.Role)
		}
		if frame.Type == "snapshot" && frame.Sub == r4PreparedLiveSub {
			return raw
		}
	}
}

func r4PreparedAwaitFreshnessFrame(t *testing.T, conn *gws.Conn, tag string) (string, []byte) {
	t.Helper()
	deadline := time.Now().Add(r4PreparedWait)
	_ = conn.SetReadDeadline(deadline)
	for {
		var frame struct {
			Type      string `json:"type"`
			Freshness struct {
				LastError *string `json:"last_error"`
			} `json:"freshness"`
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waited for a freshness frame holding %s: %v", tag, err)
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("decode freshness frame: %v", err)
		}
		if frame.Type == "freshness" && frame.Freshness.LastError != nil && strings.Contains(*frame.Freshness.LastError, tag) {
			return *frame.Freshness.LastError, raw
		}
	}
}

func r4PreparedObserveCopySnapshot(t *testing.T, obs *r4Observation, stack *r4PreparedStack, lastError string) {
	t.Helper()
	conn := r4PreparedOpenDeliveryLive(t, stack)
	defer conn.Close()
	raw := r4PreparedAwaitSnapshot(t, stack, conn)
	live := identifierLiveSnapshotOf(t, stack.identifierRoleStack, conn, r4PreparedLiveSub, raw)
	value, err := decodeStrictJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	r4PreparedRequireHolds(t, "copies/live-snapshot/last_error", r4PreparedFindStrings(raw, "last_error"), lastError)
	r4PreparedObserveRow(obs, "live_snapshot", "timeline", map[string]any{"frame": value})
	identifierObserveLiveFrame(t, obs, "table:live_snapshot[timeline].frame", live)
	// The snapshot's seq and changed_at are the change-log head the hub read
	// (delivery/changes.go ChangesHead): that delivery_changes row's seq and its at.
	frame, _ := value.(map[string]any)
	if seq, ok := frame["seq"].(string); ok && frame["changed_at"] != nil {
		r4PreparedRememberStoredTime(t, obs, stack, "table:live_snapshot[timeline].frame.changed_at", "delivery_changes[seq=snapshot seq].at",
			`select at from delivery_changes where seq = $1::bigint`, seq)
	}
}

// r4PreparedRememberStoredTime records that obs's value at path copies the stored timestamp query
// reads, named source, so that the comparison binds it to that column's value on each side.
func r4PreparedRememberStoredTime(t *testing.T, obs *r4Observation, stack *r4PreparedStack, path, source, query string, args ...any) {
	t.Helper()
	var at time.Time
	if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&at); err != nil {
		t.Fatalf("%s read %s: %v", stack.Role, source, err)
	}
	r4PreparedRememberSource(obs, path, r4PreparedSource{Value: at.UTC().Format(time.RFC3339Nano), Source: source, Clock: true})
}

// r4PreparedHistoryVariant is one historical attempt B's unprotected does-not-advertise diagnostic
// writes: a session whose listener title is title and which advertises aside alone, sent steer.
type r4PreparedHistoryVariant struct {
	name, sessionID, title string
	messageID, commentID   string
	idemKey                string
	storedMessageError     string
	storedCommentError     string
	storedEvents           map[int64]string
	storedCommentEvents    map[int64]string
	storedAnswer           []byte
	// resumeCommentID is a second comment whose attempt is left owed for H to resume: B's stored
	// resolve_error with no session pinned, as an attempt written before Dispatch pinned one.
	resumeCommentID     string
	storedResumeError   string
	storedResumeReceipt []string
}

type r4PreparedHistoryFixture struct {
	reader     *r4PreparedStack
	issueKey   string
	artifactID string
	variants   []*r4PreparedHistoryVariant
	// lastBEventID is the newest event B wrote, so a case tells H's events from B's.
	lastBEventID   int64
	historicalRows map[string]string
	started        time.Time
}

var (
	r4PreparedHistoryMu       sync.Mutex
	r4PreparedHistoryFixtures = map[r4PreparedHistoryKey]*r4PreparedHistoryFixture{}
	r4PreparedHistoryFailed   = map[r4PreparedHistoryKey]bool{}
)

// r4PreparedHistoryKey names one historical fixture: a harness and the program that reads it.
type r4PreparedHistoryKey struct {
	harness *identifierRefusalsHarness
	reader  string
}

// r4PreparedHistory is the historical fixture one harness shares across the historical cases for
// one reader: B, booted with NATS disabled so its outbox publishes nothing, writes each attempt
// through its own unprotected producer, stops, and reader then serves the same database with NATS,
// so its outbox publishes the events B stored and its reads serve B's stored bytes.
func r4PreparedHistory(t *testing.T, h *identifierRefusalsHarness, reader r4PreparedRole) *r4PreparedHistoryFixture {
	t.Helper()
	r4PreparedHistoryMu.Lock()
	defer r4PreparedHistoryMu.Unlock()
	key := r4PreparedHistoryKey{harness: h, reader: reader.Name}
	if fixture := r4PreparedHistoryFixtures[key]; fixture != nil {
		return fixture
	}
	if r4PreparedHistoryFailed[key] {
		t.Fatal("the historical fixture failed in an earlier case of this run")
	}
	baseSeed, _ := r4PreparedHistoricalSeedRoles(h)
	owner := h.ownerT(t)
	base := r4PreparedStartHistorical(owner, h, baseSeed, r4PreparedStackOptions{Listener: true, NoNATS: true, Label: "history-b"})
	// The processes belong to the harness's owner test, so a setup this case fails would leave them
	// running into every later case's process slots.
	ready := false
	defer func() {
		if !ready {
			r4PreparedHistoryFailed[key] = true
			base.stop(t)
		}
	}()
	fixture := &r4PreparedHistoryFixture{started: time.Now(), issueKey: r4PreparedCreateIssue(t, base, "R4 historical attempts")}
	issue := base.call(t, credPersonalPerson, http.MethodGet, "/api/v1/issues/"+url.PathEscape(fixture.issueKey), "", nil)
	var issueRead struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if issue.status != http.StatusOK || json.Unmarshal(issue.body, &issueRead) != nil || issueRead.PrimaryArtifactID == "" {
		t.Fatalf("B read the historical issue's document: status=%d", issue.status)
	}
	fixture.artifactID = issueRead.PrimaryArtifactID
	if edited := r4PreparedEditDocument(t, base, fixture.artifactID, map[string]any{
		"op": "insert", "markdown": r4PreparedHistoryDocument, "after": "end",
	}); edited.status != http.StatusOK {
		t.Fatalf("B write the historical issue's document: status=%d code=%s", edited.status, edited.code())
	}
	// These variants put the lone CR in a title. A delivery diagnostic's session-id slot has no
	// producer: every message and mention target is read by model.ParseRoute, whose session pattern
	// is ^session:([A-Za-z0-9_-]+)$ at the pre-stage build 02efb736 (model.go:4839), at W 6cece6d2
	// (model.go:4846) and at B 9e78cb99 (model.go:4903). The message route refuses any other target
	// 400 MESSAGE_INPUT (validateMessageDelivery, messages.go:834, 825 and 828), a comment refuses it
	// 400 MENTION_INPUT (checkMentionRoute, comment_create.go:138), and a mention's own resolve error
	// is ParseRoute's "invalid route %q", which writes the CR escaped (model.go:4850, 4857, 4914). So
	// historical/broadcast-id-slot covers the identifier slot through broadcast exclusions, which W
	// and B do store.
	for _, v := range []struct{ name, title string }{
		{"ordinary", "R4P17HIST ordinary"},
		{"mixed", "R4P17HMIXA\r\r\nR4P17HMIXB"},
		{"lone-cr", "R4P17HISTA\rR4P17HISTB"},
		{"crlf", "R4P17HCRLF\r\nX"},
		{"lf", "R4P17HLF\nX"},
		{"literal", `R4P17HLIT\rX`},
	} {
		variant := &r4PreparedHistoryVariant{
			name: v.name, title: v.title, sessionID: "r4p17-hist-" + v.name, idemKey: "r4p17-msg-" + v.name,
			storedEvents: map[int64]string{}, storedCommentEvents: map[int64]string{},
		}
		r4PreparedRegister(t, base, variant.sessionID, map[string]any{"title": v.title, "capabilities": []string{"aside"}})
		sent := base.call(t, credPersonalPerson, http.MethodPost, "/api/v1/agents/"+url.PathEscape(variant.sessionID)+"/messages",
			r4PreparedJSON(t, map[string]any{"body": "R4 historical message " + v.name, "delivery": "steer"}),
			http.Header{"Idempotency-Key": {variant.idemKey}})
		if sent.status/100 != 2 {
			t.Fatalf("B historical message to %s status=%d code=%s", v.name, sent.status, sent.code())
		}
		variant.messageID = r4PreparedFindID(t, sent.body)
		comment := func(body string) string {
			commented := base.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+url.PathEscape(fixture.issueKey)+"/comments",
				r4PreparedJSON(t, map[string]any{
					"body":     body,
					"anchor":   map[string]string{"artifact": fixture.artifactID, "quote": r4PreparedHistoryQuote},
					"mentions": []map[string]string{{"target": "session:" + variant.sessionID}},
					"delivery": "steer",
					"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				}), nil)
			if commented.status/100 != 2 {
				t.Fatalf("B historical comment mentioning %s status=%d code=%s", v.name, commented.status, commented.code())
			}
			return r4PreparedFindID(t, commented.body)
		}
		variant.commentID = comment("R4 historical comment " + v.name)
		variant.resumeCommentID = comment("R4 historical resumed comment " + v.name)
		fixture.variants = append(fixture.variants, variant)
	}
	ctx := context.Background()
	storedEventsOf := func(eventType, id string) map[int64]string {
		rows, err := base.Pool.Query(ctx, `select id, payload::text from events where type = $1 and payload::text like '%' || $2 || '%'`, eventType, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		stored := map[int64]string{}
		for rows.Next() {
			var eventID int64
			var payload string
			if err := rows.Scan(&eventID, &payload); err != nil {
				t.Fatal(err)
			}
			stored[eventID] = payload
		}
		return stored
	}
	for _, variant := range fixture.variants {
		r4PreparedPoll(t, "B stored historical attempts of "+variant.name, r4PreparedWait, func() (string, bool) {
			var messageError, commentError, resumeError *string
			_ = base.Pool.QueryRow(ctx, `select error from message_deliveries where message_id = $1 and attempt = 1`, variant.messageID).Scan(&messageError)
			_ = base.Pool.QueryRow(ctx, `select coalesce(resolve_error, error) from comment_deliveries where comment_id = $1 and attempt = 1`, variant.commentID).Scan(&commentError)
			_ = base.Pool.QueryRow(ctx, `select resolve_error from comment_deliveries where comment_id = $1 and attempt = 1 and state <> 'pending'`, variant.resumeCommentID).Scan(&resumeError)
			if messageError == nil || commentError == nil || resumeError == nil {
				return fmt.Sprintf("message_error=%t comment_error=%t resume_resolve_error=%t", messageError != nil, commentError != nil, resumeError != nil), false
			}
			variant.storedMessageError, variant.storedCommentError, variant.storedResumeError = *messageError, *commentError, *resumeError
			return "", true
		})
		for _, stored := range []string{variant.storedMessageError, variant.storedCommentError, variant.storedResumeError} {
			if !strings.Contains(stored, variant.title) {
				t.Fatalf("B's historical %s attempts do not carry the raw listener title (%s)", variant.name, r4PreparedShape(stored))
			}
		}
		variant.storedEvents = storedEventsOf("message.delivery", variant.messageID)
		variant.storedCommentEvents = storedEventsOf("comment.delivery", variant.commentID)
		for _, payload := range storedEventsOf("comment.delivery", variant.resumeCommentID) {
			variant.storedResumeReceipt = r4PreparedFindStrings([]byte(payload), "error")
		}
		if err := base.Pool.QueryRow(ctx, `select response from request_keys where idempotency_key = $1`, variant.idemKey).Scan(&variant.storedAnswer); err != nil {
			t.Fatalf("B kept no answer under %s: %v", variant.idemKey, err)
		}
		r4PreparedEvidence(t, []string{"D37"}, "B historical "+variant.name,
			"message_error="+r4PreparedShape(variant.storedMessageError), "comment_error="+r4PreparedShape(variant.storedCommentError),
			"resume_resolve_error="+r4PreparedShape(variant.storedResumeError),
			fmt.Sprintf("events=%d comment_events=%d answer_sha=%s", len(variant.storedEvents), len(variant.storedCommentEvents), r4PreparedDigest(string(variant.storedAnswer))))
	}
	fixture.historicalRows = r4PreparedHistoricalStorage(t, base, fixture)
	base.Process.Terminate(owner)
	base.Process.WaitExit(owner, "stop B after historical seeding")
	for _, variant := range fixture.variants {
		if _, err := base.Pool.Exec(ctx, `
			update comment_deliveries
			set state = 'pending', error = null, session_id = null, envelope_id = null, claimed_at = null,
				created_at = now() - interval '1 hour'
			where comment_id = $1 and attempt = 1`, variant.resumeCommentID); err != nil {
			t.Fatalf("leave the %s resumed attempt owed: %v", variant.name, err)
		}
	}
	if err := base.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&fixture.lastBEventID); err != nil {
		t.Fatal(err)
	}
	fixture.reader = r4PreparedStart(owner, h, reader, r4PreparedStackOptions{Peer: base, Label: "history-reader"})
	for _, variant := range fixture.variants {
		r4PreparedPoll(t, reader.Name+" settling the owed attempt of "+variant.name, r4PreparedWait, func() (string, bool) {
			var state string
			if err := base.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1 and attempt = 1`, variant.resumeCommentID).Scan(&state); err != nil {
				return err.Error(), false
			}
			return "state=" + state, state != "pending"
		})
	}
	r4PreparedHistoryFixtures[key] = fixture
	ready = true
	return fixture
}

// r4PreparedHistoryIDForms are broadcast session ids no listener holds a session for: the lone CR
// and its controls. A send leaves each out and its keyed answer names it by its raw id.
var r4PreparedHistoryIDForms = []struct{ name, id string }{
	{"lone-cr", "R4HBCIDA\rR4HBCIDB"},
	{"lf", "r4p17-hbc-id\nlf"},
	{"crlf", "r4p17-hbc-id\r\ncrlf"},
	{"literal", `r4p17-hbc-id\rliteral`},
}

func r4PreparedHistoricalBroadcastIDSlot(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	baseSeed, warningSeed := r4PreparedHistoricalSeedRoles(h)
	for _, producer := range []r4PreparedRole{warningSeed, baseSeed} {
		t.Run(producer.Name, func(t *testing.T) {
			bObs, hObs := r4PreparedNewObservation(baseSeed.Name), r4PreparedNewObservation(roles.Head.Name)
			producerObs := r4PreparedNewObservation(producer.Name)
			r2Base := r4PreparedNewObservation(baseSeed.Name)
			r2Head := r4PreparedNewObservation(roles.Head.Name)
			stack := r4PreparedStartHistorical(t, h, producer, r4PreparedStackOptions{Listener: true, Label: "history-bc-" + producer.Name})
			defer stack.stop(t)
			const live = "r4p17-hbc-live"
			r4PreparedRegister(t, stack, live, nil)
			type stored struct {
				prefix, body string
				identifier   string
				keys         map[*r4Observation]string
				broadcasts   map[*r4Observation]string
			}
			var all []stored
			for _, form := range r4PreparedHistoryIDForms {
				for _, shape := range []string{"mixed", "empty"} {
					ids := []string{form.id}
					if shape == "mixed" {
						ids = []string{live, form.id}
					}
					entry := stored{
						prefix:     form.name + "|" + shape + "|",
						body:       r4PreparedJSON(t, map[string]any{"body": "R4 historical broadcast " + form.name, "delivery": "aside", "session_ids": ids}),
						identifier: form.id,
						keys:       map[*r4Observation]string{},
						broadcasts: map[*r4Observation]string{},
					}
					for obs, side := range map[*r4Observation]string{bObs: "b", hObs: "h"} {
						key := fmt.Sprintf("r4p17-hbc-%s-%s-%s-%s", producer.Name, form.name, shape, side)
						entry.keys[obs] = key
						first := r4PreparedSendBroadcast(t, producerObs, entry.prefix+"first|"+side, stack, "v2", entry.body, key, "")
						r4PreparedRequireStoredIDSlot(t, stack, producer.Name, entry.prefix, form.name, form.id, shape, key, first)
						if id, _ := r4PreparedDecodeMember(first.body, "id").(string); id != "" {
							entry.broadcasts[obs] = id
							r4PreparedAwaitBroadcastSettled(t, stack, producer.Name+" "+entry.prefix+side, id)
						}
					}
					all = append(all, entry)
				}
			}
			replay := func(obs *r4Observation, s *r4PreparedStack) {
				for _, entry := range all {
					key := entry.keys[obs]
					before := r4PreparedKeySnapshot(t, s, key)
					s.quiesce(t, s.Role+" before historical broadcast replays "+entry.prefix)
					var beforeEffects identifierEffectSnapshot
					var listenerBefore int64
					if obs == hObs && r4PreparedHoldsLoneCR(entry.identifier) {
						beforeEffects = captureEffectSnapshot(t, context.Background(), s.Pool, s.Probes, []string{"broadcasts", "messages", "message_deliveries"})
						listenerBefore = r4PreparedListenerCalls(s, "")
					}
					for _, prefer := range []string{"", "return=representation"} {
						destination := obs
						if r4PreparedHoldsLoneCR(entry.identifier) {
							destination = r2Base
							if obs == hObs {
								destination = r2Head
							}
						}
						answer := r4PreparedSendBroadcast(t, destination, entry.prefix+"replay|prefer="+prefer, s, "v2", entry.body, key, prefer)
						if destination == r2Head {
							famKeyedAssertPreClaimRefusal(t, "historical/broadcast-id-slot/R2-preclaim/"+entry.prefix,
								http.StatusBadRequest, "BROADCAST_INPUT", "session_ids[]",
								r4NativeLoneCRTokens("session_ids[]", entry.identifier), answer, strings.Split(s.Process.Output.String(), "\n"))
						}
					}
					s.quiesce(t, s.Role+" after historical broadcast replays "+entry.prefix)
					r4PreparedObserveRequestKey(t, obs, entry.prefix+"request_keys", "historical", s, key)
					if r4PreparedKeySnapshot(t, s, key) != before {
						t.Errorf("%s historical/broadcast-id-slot %s: the stored request-key row changed during replay", s.Role, entry.prefix)
					}
					if obs == hObs && r4PreparedHoldsLoneCR(entry.identifier) {
						afterEffects := captureEffectSnapshot(t, context.Background(), s.Pool, s.Probes, []string{"broadcasts", "messages", "message_deliveries"})
						r4PreparedClaimEffects(t, entry.prefix+" R2 preclaim", beforeEffects, afterEffects, "", "", false)
						if r4PreparedListenerCalls(s, "") != listenerBefore {
							t.Errorf("historical/broadcast-id-slot/%s: R2 preclaim retry called the listener", entry.prefix)
						}
					}
				}
			}
			r4PreparedObserveSources(t, producerObs, stack)
			stack.Process.Terminate(t)
			stack.Process.WaitExit(t, "stop producer "+producer.Name)
			reader := r4PreparedStart(t, h, baseSeed, r4PreparedStackOptions{Peer: stack, Label: "history-bc-b-on-" + producer.Name})
			replay(bObs, reader)
			r4PreparedObserveSources(t, bObs, reader)
			r4PreparedObserveSources(t, r2Base, reader)
			reader.Process.Terminate(t)
			reader.Process.WaitExit(t, "stop the B reader on "+producer.Name+"'s keys")
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: stack, Label: "history-bc-h-on-" + producer.Name})
			defer head.stop(t)
			replay(hObs, head)
			r4PreparedObserveSources(t, hObs, head)
			r4PreparedObserveSources(t, r2Head, head)
			for name, answer := range r2Head.Answers {
				r4PreparedEvidence(t, []string{"D37"}, "historical/broadcast-id-slot/R2-preclaim/"+name,
					fmt.Sprintf("cause=session_ids-preclaim-rule baseline_status=%d head_status=%d baseline_body_sha=%s head_body_sha=%s",
						r2Base.Answers[name].Status, answer.Status, r4PreparedDigest(string(r2Base.Answers[name].Body)), r4PreparedDigest(string(answer.Body))))
			}

			bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
			facts := map[*r4Observation]map[string]r4PreparedBroadcastFacts{bObs: {}, hObs: {}}
			for _, entry := range all {
				if err := bToH.IDBinder.BindPair(entry.keys[bObs], entry.keys[hObs], "idempotency key"); err != nil {
					t.Fatal(err)
				}
				for obs, id := range entry.broadcasts {
					facts[obs][entry.prefix] = r4PreparedReadBroadcastFacts(t, head, id)
				}
			}
			factsOf := func(obs *r4Observation) func(string) (r4PreparedBroadcastFacts, bool) {
				return func(name string) (r4PreparedBroadcastFacts, bool) {
					parts := strings.SplitN(name, "|", 3)
					if len(parts) < 3 {
						return r4PreparedBroadcastFacts{}, false
					}
					got, ok := facts[obs][parts[0]+"|"+parts[1]+"|"]
					return got, ok
				}
			}
			if err := r4PreparedDeclareBroadcastFacts(&bToH, bObs, hObs, factsOf(bObs), factsOf(hObs)); err != nil {
				t.Errorf("historical/broadcast-id-slot/%s: stored facts: %v", producer.Name, err)
			}
			r4PreparedCompare(t, "historical/broadcast-id-slot/"+producer.Name, nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
		})
	}
}

// r4PreparedRequireStoredIDSlot checks one producer's first send and stored answer: the id is left
// out by its raw bytes, in excluded[].session_id beside a live session and in the BROADCAST_EMPTY
// sentence alone. A lone-CR id that is not stored so is no writer evidence and stops the case.
func r4PreparedRequireStoredIDSlot(t *testing.T, s *r4PreparedStack, producer, prefix, form, id, shape, key string, first httpAnswer) {
	t.Helper()
	wantStatus, wantCode := http.StatusCreated, ""
	if shape == "empty" {
		wantStatus, wantCode = http.StatusBadRequest, "BROADCAST_EMPTY"
	}
	var response []byte
	err := s.Pool.QueryRow(context.Background(), `select response from request_keys where idempotency_key = $1`, key).Scan(&response)
	var named bool
	if shape == "mixed" {
		var stored struct {
			Excluded []struct {
				SessionID string `json:"session_id"`
			} `json:"excluded"`
		}
		named = err == nil && json.Unmarshal(response, &stored) == nil && len(stored.Excluded) == 1 && stored.Excluded[0].SessionID == id
	} else {
		errorText, _ := r4PreparedDecodeMember(response, "error").(string)
		named = err == nil && strings.Contains(errorText, id)
	}
	r4PreparedEvidence(t, []string{"D37"}, fmt.Sprintf("producer=%s %s status=%d code=%s stored answer names the raw id=%t", producer, prefix, first.status, first.code(), named))
	if first.status == wantStatus && first.code() == wantCode && named {
		return
	}
	report := t.Errorf
	if form == "lone-cr" {
		report = t.Fatalf
	}
	report("%s historical/broadcast-id-slot %s: status=%d code=%s stored_names_raw_id=%t, want %d %s and the raw id stored (%s)",
		producer, prefix, first.status, first.code(), named, wantStatus, wantCode, r4PreparedShape(id))
}

// r4PreparedHistoryReadCases are the historical cases whose reads B can make on the same
// database: each runs them on a B reader and on H and compares the two completely.
var r4PreparedHistoryReadCases = map[string]bool{"deliveries": true, "asof": true, "feed": true, "live": true, "success-replay": true, "audit": true}

// r4PreparedHistoryReads makes one program's reads of the historical data for case name.
func r4PreparedHistoryReads(t *testing.T, name string, fixture *r4PreparedHistoryFixture, s *r4PreparedStack, obs *r4Observation, asOf string) {
	t.Helper()
	get := func(answerName, path string) httpAnswer {
		win := identifierTimeWindow{Start: time.Now()}
		ans := s.call(t, credPersonalPerson, http.MethodGet, path, "", nil)
		win.End = time.Now()
		r4PreparedObserveAnswer(obs, answerName, http.MethodGet, ans, win)
		return ans
	}
	sortedIDs := func(events map[int64]string) []int64 {
		ids := slices.Collect(maps.Keys(events))
		slices.Sort(ids)
		return ids
	}
	switch name {
	case "deliveries":
		get("comments", "/api/v1/issues/"+url.PathEscape(fixture.issueKey)+"/comments")
	case "live":
		conn := r4PreparedOpenEventsLive(t, s)
		want := map[int64]string{}
		for _, variant := range fixture.variants {
			for index, id := range sortedIDs(variant.storedEvents) {
				want[id] = fmt.Sprintf("live|%s|%d", variant.name, index)
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(r4PreparedWait))
		win := identifierTimeWindow{Start: time.Now()}
		for seen := 0; seen < len(want); {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("%s historical/live: read frames: %v (seen %d of %d)", s.Role, err, seen, len(want))
			}
			var frame struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(raw, &frame) != nil || frame.Type != "event" {
				continue
			}
			id, err := strconv.ParseInt(frame.ID, 10, 64)
			answerName, ok := want[id]
			if err != nil || !ok {
				continue
			}
			if _, dup := obs.Answers[answerName]; dup {
				continue
			}
			seen++
			r4PreparedObserveAnswer(obs, answerName, "WS", httpAnswer{status: http.StatusOK, body: raw}, identifierTimeWindow{Start: win.Start, End: time.Now()})
		}
		r4PreparedObserveSources(t, obs, s)
		return
	}
	for _, variant := range fixture.variants {
		prefix := name + "|" + variant.name
		switch name {
		case "deliveries":
			get(prefix+"|message", "/api/v1/messages/"+variant.messageID)
		case "asof":
			get(prefix, "/api/v1/messages/"+variant.messageID+"?as_of="+url.QueryEscape(asOf))
		case "feed":
			for index, id := range sortedIDs(variant.storedEvents) {
				get(fmt.Sprintf("%s|%d", prefix, index), "/api/v2/events?after="+strconv.FormatInt(id-1, 10)+"&limit=1")
			}
		case "success-replay":
			win := identifierTimeWindow{Start: time.Now()}
			ans := s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/agents/"+url.PathEscape(variant.sessionID)+"/messages",
				r4PreparedJSON(t, map[string]any{"body": "R4 historical message " + variant.name, "delivery": "steer"}),
				http.Header{"Idempotency-Key": {variant.idemKey}})
			win.End = time.Now()
			r4PreparedObserveAnswer(obs, prefix, http.MethodPost, ans, win)
		case "audit":
			cmd := exec.Command(s.Input.DispatchBin, "delivery-audit", "trace", "--comment", variant.commentID)
			cmd.Env = []string{"DATABASE_URL=" + s.DatabaseURL, "HOME=" + t.TempDir()}
			win := identifierTimeWindow{Start: time.Now()}
			output, err := cmd.Output()
			status := http.StatusOK
			if err != nil {
				status = http.StatusInternalServerError
			}
			r4PreparedObserveAnswer(obs, prefix, "CLI", httpAnswer{status: status, body: output}, identifierTimeWindow{Start: win.Start, End: time.Now()})
		}
	}
	r4PreparedObserveSources(t, obs, s)
}

// r4PreparedFindID is the id of a created message or comment: the answer's own id, or its
// message's or comment's.
func r4PreparedFindID(t *testing.T, body []byte) string {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("decode created answer: %v", err)
	}
	for _, key := range []string{"message", "comment"} {
		if inner, ok := top[key]; ok {
			var nested struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(inner, &nested) == nil && nested.ID != "" {
				return nested.ID
			}
		}
	}
	var id string
	if raw, ok := top["id"]; ok && json.Unmarshal(raw, &id) == nil && id != "" {
		return id
	}
	t.Fatalf("created answer names no id")
	return ""
}

// r4PreparedFindStrings collects every string value under key anywhere in a JSON document.
func r4PreparedFindStrings(raw []byte, key string) []string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var found []string
	var walk func(v any)
	walk = func(v any) {
		switch typed := v.(type) {
		case map[string]any:
			for k, inner := range typed {
				if s, ok := inner.(string); ok && k == key {
					found = append(found, s)
				}
				walk(inner)
			}
		case []any:
			for _, inner := range typed {
				walk(inner)
			}
		}
	}
	walk(doc)
	return found
}

func r4PreparedRequireHolds(t *testing.T, label string, values []string, want string) {
	t.Helper()
	for _, value := range values {
		if value == want {
			return
		}
	}
	shapes := make([]string, 0, len(values))
	for _, value := range values {
		shapes = append(shapes, r4PreparedShape(value))
	}
	t.Errorf("%s: no read value equals the stored bytes (want %s; read %s)", label, r4PreparedShape(want), strings.Join(shapes, " | "))
}

// r4PreparedHistoryPassThrough are the historical cases whose surface writes on the reader: its
// outbox's publication of B's stored events, its settlement of B's owed attempt and its anchor
// refresh of B's comment. A B reader of a fixture of its own makes the same writes, and H's must
// carry B's stored bytes as B's do.
var r4PreparedHistoryPassThrough = map[string]bool{"publication": true, "resumed-copy": true, "anchor-refresh": true}

func r4PreparedHistorical(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	baseSeed, _ := r4PreparedHistoricalSeedRoles(h)
	baseFixture := r4PreparedHistory(t, h, baseSeed)
	fixture := r4PreparedHistory(t, h, roles.Head)
	r4PreparedAssertHistoricalStorage(t, baseFixture)
	r4PreparedAssertHistoricalStorage(t, fixture)
	if r4PreparedHistoryReadCases[name] {
		bObs, hObs := r4PreparedNewObservation(baseSeed.Name), r4PreparedNewObservation(roles.Head.Name)
		bObs.Window.Start, hObs.Window.Start = baseFixture.started, fixture.started
		asOf := time.Now().UTC().Format(time.RFC3339Nano)
		r4PreparedHistoryReads(t, name, baseFixture, baseFixture.reader, bObs, asOf)
		r4PreparedHistoryReads(t, name, fixture, fixture.reader, hObs, asOf)
		r4PreparedEvidence(t, []string{"D37"}, "historical/"+name+" read on historical source and target", fmt.Sprintf("answers=%d", len(hObs.Answers)))
		r4PreparedCompare(t, "historical/"+name, nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
	}
	hObs := r4PreparedNewObservation(roles.Head.Name)
	r4PreparedAssertHistoricalStorage(t, fixture)
	hObs.Window.Start = fixture.started
	hSeqs := r4PreparedHistoryCheck(t, name, fixture, hObs)
	if r4PreparedHistoryPassThrough[name] {
		bObs := r4PreparedNewObservation(baseSeed.Name)
		bObs.Window.Start = baseFixture.started
		bSeqs := r4PreparedHistoryCheck(t, name, baseFixture, bObs)
		r4PreparedEvidence(t, []string{"D37"}, "historical/"+name+" written by a B reader and by H", fmt.Sprintf("tables=%d", len(hObs.Tables)))
		bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
		bToH.TablePermissions = r4PreparedPublishedSeqBindings(bObs, hObs, bSeqs, hSeqs, bToH.IDBinder)
		r4PreparedCompare(t, "historical/"+name+"/writes", nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
	}
	r4PreparedAssertHistoricalStorage(t, fixture)
	r4PreparedAssertHistoricalStorage(t, baseFixture)
}

func r4PreparedHistoricalStorage(t *testing.T, stack *r4PreparedStack, fixture *r4PreparedHistoryFixture) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, variant := range fixture.variants {
		var snapshot string
		if err := stack.Pool.QueryRow(context.Background(), `
			select jsonb_build_object(
				'message', (select to_jsonb(m) from messages m where m.id = $1),
				'message_deliveries', (select jsonb_agg(to_jsonb(d) order by d.attempt) from message_deliveries d where d.message_id = $1),
				'comment_deliveries', (select jsonb_agg(to_jsonb(d) order by d.attempt) from comment_deliveries d where d.comment_id = $2),
				'request_key', (select to_jsonb(k) from request_keys k where k.idempotency_key = $3),
				'message_events', (select jsonb_agg(jsonb_build_object('id', e.id, 'type', e.type, 'actor', e.actor,
					'payload', e.payload, 'notify', e.notify, 'created_at', e.created_at, 'seq', e.seq) order by e.id)
					from events e where e.type = 'message.delivery' and e.payload::text like '%' || $1::text || '%'),
				'comment_events', (select jsonb_agg(jsonb_build_object('id', e.id, 'type', e.type, 'actor', e.actor,
					'payload', e.payload, 'notify', e.notify, 'created_at', e.created_at, 'seq', e.seq) order by e.id)
					from events e where e.type = 'comment.delivery' and e.payload::text like '%' || $2::text || '%')
			)::text`, variant.messageID, variant.commentID, variant.idemKey).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		out[variant.name] = snapshot
	}
	return out
}

func r4PreparedAssertHistoricalStorage(t *testing.T, fixture *r4PreparedHistoryFixture) {
	t.Helper()
	current := r4PreparedHistoricalStorage(t, fixture.reader, fixture)
	for name, old := range fixture.historicalRows {
		if current[name] != old {
			t.Errorf("historical/%s: source rows or stored answer bytes changed (before_sha=%s after_sha=%s)",
				name, r4PreparedDigest(old), r4PreparedDigest(current[name]))
		}
	}
}

// Concurrent delivery completion assigns owner sequences independently on the two fixtures.
// Bind each published or copied value to its own stored event, never to a replacement sequence.
func r4PreparedPublishedSeqBindings(bObs, hObs *r4Observation, bSeqs, hSeqs map[string]int64, binder *identifierIDBinder) []r4TablePermission {
	var permissions []r4TablePermission
	for table, rows := range bObs.Tables {
		published := strings.HasPrefix(table, "published|")
		if !published && !strings.HasPrefix(table, "resumed-receipt|") && !strings.HasPrefix(table, "anchor-refreshed|") {
			continue
		}
		hKeys := map[string]bool{}
		for _, row := range hObs.Tables[table] {
			hKeys[row.Key] = true
		}
		for _, row := range rows {
			bID := strings.TrimPrefix(row.Key, "event_id=")
			column := "event.seq"
			if !published {
				bID = fmt.Sprint(row.Columns["id"])
				column = "seq"
			}
			permissions = append(permissions, r4TablePermission{
				RuleID:   "generated-value-binding/D37 event.seq = each reader's own stored events.seq (no H transform)",
				Location: r4TableLocation(table, row.Key, column),
				Check: func(left, right any) error {
					hID := bID
					if !hKeys[row.Key] {
						hID = binder.leftToRight[bID]
					}
					bStored, bOK := bSeqs[bID]
					hStored, hOK := hSeqs[hID]
					if !bOK || !hOK {
						return fmt.Errorf("no stored seq for event %s on B or event %q on H", bID, hID)
					}
					if fmt.Sprint(left) != strconv.FormatInt(bStored, 10) || fmt.Sprint(right) != strconv.FormatInt(hStored, 10) {
						return fmt.Errorf("published seq left=%v right=%v, stored left=%d right=%d", left, right, bStored, hStored)
					}
					return nil
				},
			})
		}
	}
	return permissions
}

// r4PreparedHistoryCheck holds fixture's reader to B's stored bytes on name's surface, and adds to
// obs what a surface that writes left: the envelopes published for each variant's comment, its
// resumed attempt and receipt, and its anchor refresh event. It answers the stored seq of each
// published event by event id.
func r4PreparedHistoryCheck(t *testing.T, name string, fixture *r4PreparedHistoryFixture, obs *r4Observation) map[string]int64 {
	seqs := map[string]int64{}
	head := fixture.reader
	if name == "anchor-refresh" {
		if edited := r4PreparedEditDocument(t, head, fixture.artifactID, map[string]any{
			"op": "replace", "find": "brown", "with": "red",
		}); edited.status != http.StatusOK {
			t.Fatalf("historical/anchor-refresh: edit document status=%d code=%s", edited.status, edited.code())
		}
	}
	for _, variant := range fixture.variants {
		label := "historical/" + name + "/" + variant.name
		switch name {
		case "deliveries":
			read := head.call(t, credPersonalPerson, http.MethodGet, "/api/v1/messages/"+variant.messageID, "", nil)
			if read.status != http.StatusOK {
				t.Fatalf("%s: message read status=%d", label, read.status)
			}
			r4PreparedRequireHolds(t, label+"/message", r4PreparedFindStrings(read.body, "error"), variant.storedMessageError)
			comments := head.call(t, credPersonalPerson, http.MethodGet, "/api/v1/issues/"+url.PathEscape(fixture.issueKey)+"/comments", "", nil)
			if comments.status != http.StatusOK {
				t.Fatalf("%s: comments read status=%d", label, comments.status)
			}
			values := append(r4PreparedFindStrings(comments.body, "resolve_error"), r4PreparedFindStrings(comments.body, "error")...)
			r4PreparedRequireHolds(t, label+"/comment", values, variant.storedCommentError)
		case "asof":
			asOf := time.Now().UTC().Format(time.RFC3339Nano)
			read := head.call(t, credPersonalPerson, http.MethodGet, "/api/v1/messages/"+variant.messageID+"?as_of="+url.QueryEscape(asOf), "", nil)
			if read.status != http.StatusOK {
				t.Fatalf("%s: as-of message read status=%d", label, read.status)
			}
			r4PreparedRequireHolds(t, label, r4PreparedFindStrings(read.body, "error"), variant.storedMessageError)
		case "feed":
			for id, payload := range variant.storedEvents {
				page := head.call(t, credPersonalPerson, http.MethodGet,
					"/api/v2/events?after="+strconv.FormatInt(id-1, 10)+"&limit=1", "", nil)
				if page.status != http.StatusOK {
					t.Fatalf("%s: event feed status=%d", label, page.status)
				}
				for _, key := range []string{"error", "title"} {
					stored := r4PreparedFindStrings([]byte(payload), key)
					for _, want := range stored {
						r4PreparedRequireHolds(t, label+"/"+key, r4PreparedFindStrings(page.body, key), want)
					}
				}
			}
		case "live":
			conn := r4PreparedOpenEventsLive(t, head)
			seen := map[int64]bool{}
			deadline := time.Now().Add(r4PreparedWait)
			_ = conn.SetReadDeadline(deadline)
			for len(seen) < len(variant.storedEvents) {
				var frame struct {
					Type  string          `json:"type"`
					ID    string          `json:"id"`
					Event json.RawMessage `json:"event"`
				}
				if err := conn.ReadJSON(&frame); err != nil {
					t.Fatalf("%s: read live event frames: %v (seen %d of %d)", label, err, len(seen), len(variant.storedEvents))
				}
				if frame.Type != "event" {
					continue
				}
				id, err := strconv.ParseInt(frame.ID, 10, 64)
				if err != nil {
					continue
				}
				payload, ok := variant.storedEvents[id]
				if !ok {
					continue
				}
				seen[id] = true
				for _, key := range []string{"error", "title"} {
					for _, want := range r4PreparedFindStrings([]byte(payload), key) {
						r4PreparedRequireHolds(t, label+"/"+key, r4PreparedFindStrings(frame.Event, key), want)
					}
				}
			}
		case "success-replay":
			replay := head.call(t, credPersonalPerson, http.MethodPost, "/api/v1/agents/"+url.PathEscape(variant.sessionID)+"/messages",
				r4PreparedJSON(t, map[string]any{"body": "R4 historical message " + variant.name, "delivery": "steer"}),
				http.Header{"Idempotency-Key": {variant.idemKey}})
			if replay.status/100 != 2 {
				t.Fatalf("%s: kept answer replay status=%d", label, replay.status)
			}
			if !bytes.Equal(replay.body, variant.storedAnswer) {
				t.Errorf("%s: replay differs from B's kept answer, including its trailing newline (replay sha=%s; kept sha=%s)", label,
					r4PreparedDigest(string(replay.body)), r4PreparedDigest(string(variant.storedAnswer)))
			}
		case "publication":
			js, err := head.Probes.NATSConn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			// An issue-less direct message has no owner topic. The comment's issue owns the
			// historical receipt that must pass through the outbox to JetStream.
			wantErrors := map[string]bool{}
			for _, payload := range variant.storedCommentEvents {
				values := append(r4PreparedFindStrings([]byte(payload), "resolve_error"), r4PreparedFindStrings([]byte(payload), "error")...)
				for _, value := range values {
					wantErrors[value] = true
				}
			}
			if len(wantErrors) == 0 {
				t.Fatalf("%s: B stored no diagnostic in a comment.delivery event", label)
			}
			r4PreparedPoll(t, label+": "+head.Role+" outbox publishing B's stored events", r4PreparedWait, func() (string, bool) {
				published := map[string]bool{}
				for _, envelope := range readStreamFrom(t, js, 0) {
					if !strings.Contains(envelope.Payload, variant.commentID) {
						continue
					}
					values := append(r4PreparedFindStrings([]byte(envelope.Payload), "resolve_error"), r4PreparedFindStrings([]byte(envelope.Payload), "error")...)
					for _, value := range values {
						published[value] = true
					}
				}
				for want := range wantErrors {
					if !published[want] {
						return fmt.Sprintf("published %d of %d stored error values", len(published), len(wantErrors)), false
					}
				}
				return "", true
			})
			table := "published|" + variant.name
			r4PreparedObservePublished(t, obs, table, head, 0, ".comment.delivery", variant.commentID)
			for _, row := range obs.Tables[table] {
				event, _ := row.Columns["event"].(map[string]any)
				id, _ := event["id"].(json.Number)
				var stored int64
				if err := head.Pool.QueryRow(context.Background(), `select seq from events where id = $1`, id.String()).Scan(&stored); err != nil {
					t.Fatalf("%s: read the stored seq of event %s: %v", label, id, err)
				}
				if published, _ := event["seq"].(json.Number); published.String() != strconv.FormatInt(stored, 10) {
					t.Errorf("%s: %s published event %s with seq %s, not its stored seq %d", label, head.Role, id, published, stored)
				}
				seqs[id.String()] = stored
			}
		case "resumed-copy":
			var state, resolveError string
			r4PreparedPoll(t, label+": "+head.Role+" settling the owed unpinned attempt", r4PreparedWait, func() (string, bool) {
				err := head.Pool.QueryRow(context.Background(), `
					select state, coalesce(resolve_error, '') from comment_deliveries
					where comment_id = $1 and attempt = 1`, variant.resumeCommentID).Scan(&state, &resolveError)
				if err != nil {
					return err.Error(), false
				}
				return "state=" + state, state != "pending"
			})
			r4PreparedRequireSame(t, label+"/attempt", variant.storedResumeError, resolveError)
			var payload []byte
			if err := head.Pool.QueryRow(context.Background(), `
				select payload::text from events
				where id > $1 and type = 'comment.delivery' and payload::text like '%' || $2 || '%'
				order by id desc limit 1`, fixture.lastBEventID, variant.resumeCommentID).Scan(&payload); err != nil {
				t.Fatalf("%s: %s stored no resumed receipt: %v", label, head.Role, err)
			}
			r4PreparedRequireSame(t, label+"/receipt", strings.Join(variant.storedResumeReceipt, "\n"),
				strings.Join(r4PreparedFindStrings(payload, "error"), "\n"))
			head.quiesce(t, label+" before stored copy observations")
			r4PreparedObserveRows(t, obs, "resumed|"+variant.name, []string{"comment_id", "target", "attempt"}, head, `
				select row_to_json(d)::text from comment_deliveries d where comment_id = $1 and attempt = 1 order by target`, variant.resumeCommentID)
			r4PreparedObserveRows(t, obs, "resumed-receipt|"+variant.name, []string{"id"}, head, `
				select row_to_json(e)::text from events e where id > $1 and type = 'comment.delivery'
					and payload::text like '%' || $2 || '%' order by id`, fixture.lastBEventID, variant.resumeCommentID)
		case "audit":
			cmd := exec.Command(head.Input.DispatchBin, "delivery-audit", "trace", "--comment", variant.commentID)
			cmd.Env = []string{"DATABASE_URL=" + head.DatabaseURL, "HOME=" + t.TempDir()}
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: delivery-audit trace: %v", label, err)
			}
			if !bytes.Contains(output, []byte(variant.storedCommentError)) {
				t.Errorf("%s: delivery-audit report does not carry the stored resolve_error bytes (%s)", label, r4PreparedShape(variant.storedCommentError))
			}
		case "anchor-refresh":
			var payload []byte
			r4PreparedPoll(t, label+": comment.anchor_refreshed event", r4PreparedWait, func() (string, bool) {
				err := head.Pool.QueryRow(context.Background(), `
					select payload::text from events
					where type = 'comment.anchor_refreshed' and payload::text like '%' || $1 || '%'
					order by id desc limit 1`, variant.commentID).Scan(&payload)
				if err != nil {
					return err.Error(), false
				}
				return "", true
			})
			values := append(r4PreparedFindStrings(payload, "resolve_error"), r4PreparedFindStrings(payload, "error")...)
			r4PreparedRequireHolds(t, label, values, variant.storedCommentError)
			head.quiesce(t, label+" before stored anchor observations")
			r4PreparedObserveRows(t, obs, "anchor-refreshed|"+variant.name, []string{"id"}, head, `
				select row_to_json(e)::text from events e where type = 'comment.anchor_refreshed'
					and payload::text like '%' || $1 || '%' order by id`, variant.commentID)
		}
	}
	for table, rows := range obs.Tables {
		if !strings.HasPrefix(table, "resumed-receipt|") && !strings.HasPrefix(table, "anchor-refreshed|") {
			continue
		}
		for _, row := range rows {
			id := fmt.Sprint(row.Columns["id"])
			var source int64
			if err := head.Pool.QueryRow(context.Background(), `select seq from events where id = $1`, id).Scan(&source); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(row.Columns["seq"]) != strconv.FormatInt(source, 10) {
				t.Error("historical copied event sequence differs from its source column")
			}
			seqs[id] = source
		}
	}
	r4PreparedObserveSources(t, obs, head)
	return seqs
}

func r4PreparedOpenEventsLive(t *testing.T, s *r4PreparedStack) *gws.Conn {
	t.Helper()
	header := http.Header{
		"Cookie": {s.Creds.PersonCookie.Name + "=" + s.Creds.PersonCookie.Value},
		"Origin": {idRefCanonicalOrigin},
		"Host":   {idRefCanonicalHost},
	}
	target := strings.Replace(s.Process.url("/ws/live"), "http://", "ws://", 1) + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	conn, response, err := gws.DefaultDialer.Dial(target, header)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s open the live socket: %v (%s)", s.Role, err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{
		"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"},
		"resume": map[string]string{"since": "0"},
	}); err != nil {
		t.Fatalf("%s subscribe the live socket to the event feed: %v", s.Role, err)
	}
	return conn
}
