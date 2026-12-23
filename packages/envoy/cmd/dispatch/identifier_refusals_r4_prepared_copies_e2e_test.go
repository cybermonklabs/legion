//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	expectsRaw := r4ExpectsRaw(h)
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
		stack := r4PreparedStartHeldDeliveryStack(t, h, role, gh, "copies-"+name, "1h")
		defer stack.stop(t)
		clean := r4PreparedRestartReconcile(t, stack, gh)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		var out observed
		out.obs = r4PreparedNewObservation(role.Name)
		switch name {
		case "last-error-notification", "last-error-live-frame":
			prefixLen, _, calibration := r4PreparedCalibrateGraphQL(t, stack, gh)
			const tag = "R4P17CUT:"
			failure := &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(r4PreparedCRAtCutMessage(prefixLen, tag))}
			var conn *gws.Conn
			var listen *pgx.Conn
			var passWindow *identifierR4Window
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
				pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
				passWindow = window
				identifierObservePass(t, out.obs, "", pass)
				identifierObservePassWindow(t, out.obs, "window:pass", pass, map[string]*identifierPassRecord{"": calibration})
			} else {
				// The pass is held at its search read until the live socket on its process holds
				// its snapshot, so the hub hears the pass's own write.
				failure.Block = true
				gh.setOverride("graphql", failure)
				pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
				passWindow = window
				identifierObservePass(t, out.obs, "", pass)
				identifierObservePassWindow(t, out.obs, "window:pass", pass, map[string]*identifierPassRecord{"": calibration})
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
			r4ObserveWindow(out.obs, "pass", r4PreparedEndReconcileWindow(t, stack, passWindow, name))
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
			pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
			identifierObservePass(t, out.obs, "", pass)
			identifierObservePassWindow(t, out.obs, "window:pass", pass, map[string]*identifierPassRecord{"": clean})
			out.stored = r4PreparedAwaitLastErrorContaining(t, stack, tag)
			r4ObserveWindow(out.obs, "pass", r4PreparedEndReconcileWindow(t, stack, window, name))
			r4PreparedAssertFreshnessCopies(t, stack, out.stored)
			for _, path := range []string{
				"/api/v2/settings/delivery", "/api/v2/delivery/timeline",
				"/api/v2/delivery/measures", "/api/v2/delivery/pipeline",
			} {
				win := identifierTimeWindow{Start: time.Now()}
				answer, exchange, clocks, effects := stack.windowedCallExchanged(t, credPersonalPerson, http.MethodGet, path, "", nil)
				win.End = time.Now()
				if answer.status != http.StatusOK {
					t.Fatalf("%s copies read status=%d", role.Name, answer.status)
				}
				r4PreparedObserveAnswer(out.obs, path, http.MethodGet, answer, win)
				// Each read's route takes no parameter, so its path is its pattern.
				r4PreparedObserveSent(out.obs, path, stack, identifierBuiltRequest{Method: http.MethodGet, Path: path, Credential: credPersonalPerson}, path)
				witnessed := out.obs.Answers[path]
				witnessed.Clocks = clocks
				witnessed.Exchange = exchange
				out.obs.Answers[path] = witnessed
				r4ObserveWindow(out.obs, path, effects)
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
			pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
			identifierObservePass(t, out.obs, "", pass)
			identifierObservePassWindow(t, out.obs, "window:pass", pass, map[string]*identifierPassRecord{"": clean})
			out.stored = r4PreparedAwaitLastErrorContaining(t, stack, tag)
			r4PreparedPoll(t, role.Name+" delivery_reconcile cause holding "+tag, r4PreparedWait, func() (string, bool) {
				_, succeeded, cause, found := r4PreparedReadDeliveryCause(t, stack)
				if found && !succeeded && strings.Contains(cause, tag) {
					out.cause = cause
					return "", true
				}
				return fmt.Sprintf("found=%t succeeded=%t", found, succeeded), false
			})
			r4ObserveWindow(out.obs, "pass", r4PreparedEndReconcileWindow(t, stack, window, name))
			answer := r4PreparedObserveHealthz(t, out.obs, "healthz", stack)
			var read struct {
				GitHub map[string]struct {
					Cause *string `json:"cause"`
				} `json:"github"`
			}
			if err := json.Unmarshal(answer.body, &read); err != nil {
				t.Fatalf("%s copies/cause-healthz: decode /healthz: %v", role.Name, err)
			}
			if cause := read.GitHub["delivery_reconcile"].Cause; cause != nil {
				out.health = *cause
			}
			if out.health != out.cause {
				t.Errorf("%s copies/cause-healthz: /healthz cause differs from github_read_attempts.cause (%s vs %s)",
					role.Name, r4PreparedShape(out.health), r4PreparedShape(out.cause))
			}
		}
		// The failing pass's step lines, whole once duty.Exclusive has logged the pass.
		r4PreparedPoll(t, role.Name+" the failing pass's duty line", r4PreparedWait, func() (string, bool) {
			return "no duty line", len(stack.Process.logLines("dispatch duty: leased pass", "lease=delivery-reconcile")) > 0
		})
		var stepErrors []string
		for _, line := range stack.Process.logLines("level=ERROR", "dispatch delivery: ") {
			if !strings.Contains(line, "record reconcile error") {
				stepErrors = append(stepErrors, line)
			}
		}
		if r4PreparedObserveLog(out.obs, "error-log", stepErrors) == 0 {
			t.Errorf("%s copies/%s: the failing pass logged no failed step", role.Name, name)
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

	// Tested main's copies of these values (ccd91893): delivery_settings.last_error and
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
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := base
	if left == nil {
		left = warning
	}
	leftObs := copiesObs(left)
	wObs, bObs := leftObs, (*r4Observation)(nil)
	if base != nil {
		wObs, bObs = copiesObs(warning), leftObs
	}
	var permitted []r4PermittedTransform
	if name == "last-error-reads" || name == "cause-healthz" {
		for _, value := range []struct{ rule, text string }{
			{"P10-last-error", left.stored}, {"P09-cause", left.cause},
		} {
			if r4PreparedHoldsLoneCR(value.text) {
				permitted = append(permitted, r4PreparedPermitCopies(value.rule, leftObs, value.text)...)
			}
		}
	}
	bToH := r4ComparisonConfig{Permitted: identifierUniquePermissions(permitted)}
	r4PreparedPermitContributionLines(&bToH, leftObs, head.obs, "error-log")
	r4PreparedCompareWitnessedFor(t, h, "copies/"+name, wObs, nil, bObs, copiesObs(&head), r4ComparisonConfig{}, bToH)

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
		// The window's timestamps precede the tag; the diagnostic after it has no clock data.
		const tag = "R4P17CUT:"
		r4PreparedRequireSame(t, "copies/"+name+"/stored-crlf",
			left.stored[strings.Index(left.stored, tag):], head.stored[strings.Index(head.stored, tag):])
	case "last-error-reads", "cause-healthz":
		tag := r4PreparedCopiesTags[name]
		for _, value := range []struct{ name, rule, b, text string }{
			{"last_error", "P10-last-error", left.stored, head.stored}, {"cause", "P09-cause", left.cause, head.cause}, {"health", "P09-cause", left.health, head.health},
		} {
			if !expectsRaw {
				if r4PreparedHoldsLoneCR(value.text) {
					t.Errorf("copies/%s: newly stored or served %s holds a lone CR", name, value.name)
				}
				continue
			}
			if value.b == "" && value.text == "" {
				continue
			}
			// Each side's text prints its own pass's window before the tag, and nothing a clock
			// writes after it.
			_, bTail, _ := strings.Cut(value.b, tag)
			_, hTail, _ := strings.Cut(value.text, tag)
			r4RequireRaw(t, "copies/"+name+"/"+value.name, value.rule, bTail, hTail)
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
	// sent, commented and resumeCommented are the windows of B's requests that wrote the
	// message, the comment and the resumed comment.
	sent, commented, resumeCommented identifierTimeWindow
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
	// readerStarted is when the reader's process began to start; each write it makes to the
	// fixture's rows, its outbox's publications among them, comes after it.
	readerStarted time.Time
	// writes are the stored times the fixture watched its own operations write.
	writes []r4PreparedHistoryWrite
	// token is the id of the agent_tokens row of the credential B's seeding requests were made
	// with (r4PreparedHistoryTokenSource).
	token string
	// seedStamps is, by number, the doc_update_row each version B's seeding wrote of the document
	// stores (r4PreparedSeedStamps).
	seedStamps map[string]string
}

// r4PreparedHistoryWrite is a stored time one watched operation of the historical fixture wrote:
// the row of table selectors pick, its column, and the operation, window and value of the write.
// The row's source is named when a case binds it, as its database's rows name it then.
type r4PreparedHistoryWrite struct {
	table     string
	selectors map[string]any
	column    string
	write     r4PreparedWrite
}

// r4PreparedHistoryTables are the tables whose rows name the rows a historical write lies in
// (r4PreparedSourceCatalog.identity).
var r4PreparedHistoryTables = []string{"issues", "artifacts", "comments", "messages", "message_deliveries", "comment_deliveries", "events"}

// r4PreparedHistoryTokenSource names, as each fixture's database holds it, the agent_tokens row
// whose token_hash is the hash of the personal-person credential B's seeding stack minted, which
// every seeding request was made with.
const r4PreparedHistoryTokenSource = "agent_tokens[token_hash=sha256(personal-person credential of the historical seeding stack)].id"

// r4PreparedSeqRule binds a copied event seq to each program's own stored events.seq of the event
// it copies: the two fixtures assign owner sequences in the order their own concurrent writes
// commit.
const r4PreparedSeqRule = "generated-value-binding/D37 event.seq = each reader's own stored events.seq (no H transform)"

// watch records that operation, over window, wrote each of columns of the row of table selectors
// pick in catalog, with the value the row holds there.
func (f *r4PreparedHistoryFixture) watch(t *testing.T, catalog r4PreparedSourceCatalog, operation string, window identifierTimeWindow, table string, selectors map[string]any, columns ...string) {
	t.Helper()
	row := catalog.find(table, selectors)
	if row == nil {
		t.Fatalf("the historical fixture's %s left no %s row it can name", operation, table)
	}
	for _, column := range columns {
		value, ok := row[column].(string)
		if !ok {
			t.Fatalf("the historical fixture's %s left %s.%s empty", operation, table, column)
		}
		f.writes = append(f.writes, r4PreparedHistoryWrite{table: table, selectors: selectors, column: column,
			write: r4PreparedWrite{Operation: operation, Window: window, Value: value}})
	}
}

// r4PreparedHistoryRememberWrites gives obs each write fixture watched, under the source its row
// has in fixture's database now.
func r4PreparedHistoryRememberWrites(t *testing.T, obs *r4Observation, fixture *r4PreparedHistoryFixture) {
	t.Helper()
	catalog := r4PreparedArchCatalog(t, fixture.reader, r4PreparedHistoryTables...)
	for _, watched := range fixture.writes {
		source := catalog.identity(watched.table, catalog.find(watched.table, watched.selectors))
		if source == "" {
			t.Errorf("%s: the %s row %s wrote has no source identity", obs.Role, watched.table, watched.write.Operation)
			continue
		}
		r4PreparedRememberWrite(t, obs, source+"."+watched.column, watched.write)
	}
}

// r4PreparedHistoryRememberPublished gives obs, as a write of fixture's reader's outbox over the
// window from the reader's start until now, the published_at of every event fixture's database
// holds published: B stored every event with NATS off, so no other process published one. A
// caller has seen the outbox settle first.
func r4PreparedHistoryRememberPublished(t *testing.T, obs *r4Observation, fixture *r4PreparedHistoryFixture) {
	t.Helper()
	window := identifierTimeWindow{Start: fixture.readerStarted, End: time.Now()}
	catalog := r4PreparedArchCatalog(t, fixture.reader, r4PreparedHistoryTables...)
	for _, event := range catalog["events"] {
		at, published := event["published_at"].(string)
		if source := catalog.identity("events", event); published && source != "" {
			r4PreparedRememberWrite(t, obs, source+".published_at", r4PreparedWrite{Operation: fixture.reader.Role + "'s outbox", Window: window, Value: at})
		}
	}
}

// r4PreparedHistoryRememberTokens gives every token_id member of obs that holds fixture's token
// that token's row as its source. Any other value takes no source, so it compares as it stands.
func r4PreparedHistoryRememberTokens(obs *r4Observation, fixture *r4PreparedHistoryFixture) {
	var walk func(path, key string, value any)
	walk = func(path, key string, value any) {
		switch node := value.(type) {
		case map[string]any:
			for member, child := range node {
				walk(path+"."+member, member, child)
			}
		case []any:
			for index, child := range node {
				walk(fmt.Sprintf("%s[%d]", path, index), key, child)
			}
		case string:
			if key == "token_id" && node == fixture.token {
				r4PreparedRememberSource(obs, path, r4PreparedSource{Value: node, Source: r4PreparedHistoryTokenSource})
			}
		}
	}
	for name, answer := range obs.Answers {
		if decoded, err := decodeStrictJSON(answer.Body); err == nil {
			walk("answer:"+name+":$", "", decoded)
		}
	}
	for table, rows := range obs.Tables {
		for _, row := range rows {
			walk(fmt.Sprintf("table:%s[%s]", table, row.Key), "", row.Columns)
		}
	}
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
	tokenHash := sha256.Sum256([]byte(base.Creds.PersonalPersonToken))
	if err := base.Pool.QueryRow(context.Background(), `select id::text from agent_tokens where token_hash = $1`, tokenHash[:]).Scan(&fixture.token); err != nil {
		t.Fatalf("B's seeding credential has no agent_tokens row: %v", err)
	}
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
	// is ^session:([A-Za-z0-9_-]+)$ (model/model.go:4839 at 02efb736, the pre-stage build, :4846 at
	// W 6cece6d2, :5221 at B ccd91893). The message route refuses any other target 400 MESSAGE_INPUT
	// (validateMessageDelivery, messages.go:834 at 02efb736, :825 at W, :836 at B), a comment refuses it
	// 400 MENTION_INPUT (checkMentionRoute, comment_create.go:138), and a mention's own resolve error
	// is ParseRoute's "invalid route %q", which writes the CR escaped (model/model.go:4850 at 02efb736,
	// :4857 at W, :5232 at B). So historical/broadcast-id-slot covers the identifier slot through
	// broadcast exclusions, which W and B do store.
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
		// B's stored diagnostics hold the lone-CR title raw, so each enforcement build's stop scans
		// its whole stderr for it, as historical/publication scans its outbox lines.
		h.Rig.protectTokens(r4NativeLoneCRTokens("title", v.title)...)
		r4PreparedRegister(t, base, variant.sessionID, map[string]any{"title": v.title, "capabilities": []string{"aside"}})
		variant.sent.Start = time.Now()
		sent := base.call(t, credPersonalPerson, http.MethodPost, "/api/v1/agents/"+url.PathEscape(variant.sessionID)+"/messages",
			r4PreparedJSON(t, map[string]any{"body": "R4 historical message " + v.name, "delivery": "steer"}),
			http.Header{"Idempotency-Key": {variant.idemKey}})
		variant.sent.End = time.Now()
		if sent.status/100 != 2 {
			t.Fatalf("B historical message to %s status=%d code=%s", v.name, sent.status, sent.code())
		}
		variant.messageID = r4PreparedFindID(t, sent.body)
		comment := func(body string) (string, identifierTimeWindow) {
			window := identifierTimeWindow{Start: time.Now()}
			commented := base.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+url.PathEscape(fixture.issueKey)+"/comments",
				r4PreparedJSON(t, map[string]any{
					"body":     body,
					"anchor":   map[string]string{"artifact": fixture.artifactID, "quote": r4PreparedHistoryQuote},
					"mentions": []map[string]string{{"target": "session:" + variant.sessionID}},
					"delivery": "steer",
					"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				}), nil)
			window.End = time.Now()
			if commented.status/100 != 2 {
				t.Fatalf("B historical comment mentioning %s status=%d code=%s", v.name, commented.status, commented.code())
			}
			return r4PreparedFindID(t, commented.body), window
		}
		variant.commentID, variant.commented = comment("R4 historical comment " + v.name)
		variant.resumeCommentID, variant.resumeCommented = comment("R4 historical resumed comment " + v.name)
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
	eventIDsWhere := func(where string, args ...any) []int64 {
		rows, err := base.Pool.Query(ctx, `select e.id from events e `+where+` order by e.id`, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}
	event := func(id int64) map[string]any {
		return map[string]any{"id": json.Number(strconv.FormatInt(id, 10))}
	}
	attemptOne := json.Number("1")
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
		resumeReceipts := storedEventsOf("comment.delivery", variant.resumeCommentID)
		for _, payload := range resumeReceipts {
			variant.storedResumeReceipt = r4PreparedFindStrings([]byte(payload), "error")
		}
		catalog := r4PreparedArchCatalog(t, base, r4PreparedHistoryTables...)
		// Every value the catalog holds was written before the catalog was read.
		settled := time.Now()
		sending := identifierTimeWindow{Start: variant.sent.Start, End: settled}
		fixture.watch(t, catalog, "B's send of the "+variant.name+" message", variant.sent, "messages", map[string]any{"id": variant.messageID}, "created_at")
		fixture.watch(t, catalog, "B's send of the "+variant.name+" message", sending, "message_deliveries",
			map[string]any{"message_id": variant.messageID, "attempt": attemptOne}, "created_at")
		for id := range variant.storedEvents {
			fixture.watch(t, catalog, "B's send of the "+variant.name+" message", sending, "events", event(id), "created_at")
		}
		for _, posted := range []struct {
			id       string
			window   identifierTimeWindow
			receipts map[int64]string
		}{{variant.commentID, variant.commented, variant.storedCommentEvents}, {variant.resumeCommentID, variant.resumeCommented, resumeReceipts}} {
			operation := "B's post of a " + variant.name + " comment"
			delivering := identifierTimeWindow{Start: posted.window.Start, End: settled}
			fixture.watch(t, catalog, operation, posted.window, "comments", map[string]any{"id": posted.id}, "created_at")
			fixture.watch(t, catalog, operation, delivering, "comment_deliveries",
				map[string]any{"comment_id": posted.id, "target": "session:" + variant.sessionID, "attempt": attemptOne}, "created_at")
			for id := range posted.receipts {
				fixture.watch(t, catalog, operation, delivering, "events", event(id), "created_at")
			}
			// The events of the comment's own transaction share its comment.created event's owner
			// and created_at (events.Broker.Append), which is how delivery-audit's trace finds them.
			for _, id := range eventIDsWhere(`join events c on c.created_at = e.created_at and c.issue_key = e.issue_key
				where c.type = 'comment.created' and c.payload->>'id' = $1`, posted.id) {
				fixture.watch(t, catalog, operation, posted.window, "events", event(id), "created_at")
			}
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
	fixture.seedStamps = r4PreparedSeedStamps(t, base, fixture.artifactID)
	owedSince := map[*r4PreparedHistoryVariant]time.Time{}
	for _, variant := range fixture.variants {
		// The attempt is dated an hour back by a time the fixture names itself, so the value its
		// update stores is that exact time.
		owedSince[variant] = time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		if _, err := base.Pool.Exec(ctx, `
			update comment_deliveries
			set state = 'pending', error = null, session_id = null, envelope_id = null, claimed_at = null,
				created_at = $2
			where comment_id = $1 and attempt = 1`, variant.resumeCommentID, owedSince[variant]); err != nil {
			t.Fatalf("leave the %s resumed attempt owed: %v", variant.name, err)
		}
	}
	catalog := r4PreparedArchCatalog(t, base, r4PreparedHistoryTables...)
	for _, variant := range fixture.variants {
		fixture.watch(t, catalog, "the fixture's update leaving the "+variant.name+" attempt owed since the time it names",
			identifierTimeWindow{Start: owedSince[variant], End: owedSince[variant]}, "comment_deliveries",
			map[string]any{"comment_id": variant.resumeCommentID, "target": "session:" + variant.sessionID, "attempt": attemptOne}, "created_at")
	}
	if err := base.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&fixture.lastBEventID); err != nil {
		t.Fatal(err)
	}
	fixture.readerStarted = time.Now()
	// The reader's maintenance sweep resumes the attempts B left owed (api.RunMaintenanceSweep), so
	// it runs each minute, a deployment's interval, not once a day as on a quiet stack.
	fixture.reader = r4PreparedStart(owner, h, reader, r4PreparedStackOptions{Peer: base, Label: "history-reader",
		Env: map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1m"}})
	// The note comes first, so the queue's fold of the document runs while the reader settles the
	// owed attempts (r4PreparedFoldWhole).
	noted := time.Now()
	if err := fixture.reader.noteCompaction(ctx, fixture.artifactID); err != nil {
		t.Fatalf("%s: %v", reader.Name, err)
	}
	receipts := map[*r4PreparedHistoryVariant][]int64{}
	for _, variant := range fixture.variants {
		r4PreparedPoll(t, reader.Name+" settling the owed attempt of "+variant.name, r4PreparedWait, func() (string, bool) {
			var state string
			if err := base.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1 and attempt = 1`, variant.resumeCommentID).Scan(&state); err != nil {
				return err.Error(), false
			}
			return "state=" + state, state != "pending"
		})
		receipts[variant] = eventIDsWhere(`where e.id > $1 and e.type = 'comment.delivery' and e.payload::text like '%' || $2 || '%'`, fixture.lastBEventID, variant.resumeCommentID)
	}
	// The settlement claims the owed attempt and appends its receipt in the statement that settles
	// it, so both come between the reader's start and the read of them.
	catalog = r4PreparedArchCatalog(t, base, r4PreparedHistoryTables...)
	settling := identifierTimeWindow{Start: fixture.readerStarted, End: time.Now()}
	for _, variant := range fixture.variants {
		operation := reader.Name + "'s settlement of the owed " + variant.name + " attempt"
		fixture.watch(t, catalog, operation, settling, "comment_deliveries",
			map[string]any{"comment_id": variant.resumeCommentID, "target": "session:" + variant.sessionID, "attempt": attemptOne}, "claimed_at")
		for _, id := range receipts[variant] {
			fixture.watch(t, catalog, operation, settling, "events", event(id), "created_at")
		}
	}
	r4PreparedFoldWhole(t, fixture.reader, fixture.artifactID, noted)
	r4PreparedHistoryFixtures[key] = fixture
	ready = true
	return fixture
}

// r4PreparedSeedStamps is, by number, the doc_update_row each version B's seeding wrote of
// artifactID stores, read once B has stopped and before any reader starts. Each is then still the
// xmin of the doc_updates row standing at its version's head_version (RenderStampValues,
// docs/render_stamp.go:39-48 at B ccd91893 and H), and a stamp that is not fails the fixture by
// name. A compaction folds and deletes doc_updates rows and writes no version row
// (writeCompaction, docs/compaction.go:246-306), so the stamps stay what the seed stored.
func r4PreparedSeedStamps(t *testing.T, s *r4PreparedStack, artifactID string) map[string]string {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `
		select v.number::text, v.doc_update_row,
			(select u.xmin::text from doc_updates u where u.artifact_id = v.artifact_id and u.version = v.head_version)
		from artifact_versions v where v.artifact_id = $1 order by v.number`, artifactID)
	if err != nil {
		t.Fatalf("read the render stamps B's seeding wrote of %s: %v", artifactID, err)
	}
	defer rows.Close()
	stamps := map[string]string{}
	for rows.Next() {
		var number string
		var stored, head *string
		if err := rows.Scan(&number, &stored, &head); err != nil {
			t.Fatalf("scan a render stamp B's seeding wrote of %s: %v", artifactID, err)
		}
		if stored == nil || head == nil || *stored != *head {
			t.Fatalf("B's seeded version %s of %s stores doc_update_row %v, not the xmin %v of the doc_updates row at its head", number, artifactID, r4PreparedNullable(stored), r4PreparedNullable(head))
		}
		stamps[number] = *stored
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the render stamps B's seeding wrote of %s: %v", artifactID, err)
	}
	if len(stamps) == 0 {
		t.Fatalf("B's seeding wrote no version of %s", artifactID)
	}
	return stamps
}

// r4PreparedNullable is a nullable text as a failure names it.
func r4PreparedNullable(v *string) string {
	if v == nil {
		return "null"
	}
	return *v
}

// r4PreparedFoldWhole waits until s's compaction queue has folded the historical document
// artifactID whole: doc_updates holds one row of it at or below its head and doc_compaction_owed
// no longer names it. s noted the document at noted (noteCompaction), and every seeded row
// predates s's registration, since B stopped before s started, so the queue's first check,
// compactTail after the note (compactionQueue.note, docs/compaction_queue.go:46 and :302-308 at B
// ccd91893 and H), finds every row older than the tail. With 16 rows after the first that check
// finds the document due (checkCompaction, compaction_queue.go:22 and :107), folds every row into
// the newest (the tail rule, compaction.go:40-51) and takes the document off the list
// (writeCompaction, :302-306). s writes no row of the document before a case does, so no eviction
// folds it, and the stack holds the sweep's lease (identifierCompactionSweepLease), so no other
// compaction comes between. So both readers' anchor-refresh windows open on the same stored state,
// whatever the age of either fixture's rows by then (r4PreparedAwaitFold).
func r4PreparedFoldWhole(t *testing.T, s *r4PreparedStack, artifactID string, noted time.Time) {
	t.Helper()
	err := r4PreparedAwaitFold(identifierRealDrainClock(t), noted, func() (r4PreparedFoldReading, error) {
		var reading r4PreparedFoldReading
		reading.unfoldable = identifierUnfoldableRooms(s.Process.Output.Lines(identifierUnfoldableMessage))[artifactID]
		err := s.Pool.QueryRow(context.Background(), `
			select (select count(*) from doc_updates u where u.artifact_id = $1 and u.version <= coalesce(
					(select c.ceiling from doc_checkpoints c where c.artifact_id = $1),
					(select max(m.version) from doc_updates m where m.artifact_id = $1), 0)),
				exists (select 1 from doc_compaction_owed where artifact_id = $1)`, artifactID).Scan(&reading.rows, &reading.owed)
		return reading, err
	})
	if err != nil {
		t.Fatalf("%s fold of the historical document %s: %v", s.Role, artifactID, err)
	}
}

// r4PreparedFoldReading is one reading of the historical document for r4PreparedAwaitFold: its
// doc_updates rows at or below its head, whether doc_compaction_owed names it, and when the reader
// last logged that its rows do not fold (identifierUnfoldableMessage), zero where it never did.
type r4PreparedFoldReading struct {
	rows       int
	owed       bool
	unfoldable time.Time
}

// r4PreparedAwaitFold reads the document (read), asking again by clock, until it is folded whole:
// one row at or below its head and no doc_compaction_owed entry. It answers the failure, naming
// the last reading, of a read that failed, of a reading that names the room unfoldable, or of the
// first reading past noted plus identifierCompactTail plus identifierCompactionGrace, the queue's
// retry backoff cap (compaction_queue.go:46 at B ccd91893 and H).
func r4PreparedAwaitFold(clock identifierDrainClock, noted time.Time, read func() (r4PreparedFoldReading, error)) error {
	bound := noted.Add(identifierCompactTail + identifierCompactionGrace)
	var failed error
	clock.until("the historical document folded whole, or "+identifierCompactionMoment(bound)+" to pass", func() bool {
		reading, err := read()
		switch {
		case err != nil:
			failed = fmt.Errorf("read the document's rows: %w", err)
		case !reading.unfoldable.IsZero():
			failed = fmt.Errorf("the reader logged at %s that the document's rows do not fold, so its compaction leaves them as stored", identifierCompactionMoment(reading.unfoldable))
		case reading.rows == 1 && !reading.owed:
			return true
		case clock.now().After(bound):
			failed = fmt.Errorf("not folded whole by %s, the note plus compactTail plus the %s grace: doc_updates rows at or below the head=%d, doc_compaction_owed names it=%t",
				identifierCompactionMoment(bound), identifierCompactionGrace, reading.rows, reading.owed)
		default:
			return false
		}
		return true
	})
	return failed
}

// TestIdentifierR4PreparedFoldWaitEndsOnTheWholeFold holds the historical fixture's fold wait
// (r4PreparedAwaitFold): it ends once the document holds one row and no owed entry, and fails,
// named, where the owed entry or the unfolded rows stand past the note plus compactTail plus the
// grace, or where the reader logged the room unfoldable.
func TestIdentifierR4PreparedFoldWaitEndsOnTheWholeFold(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		readings []r4PreparedFoldReading
		fails    string
	}{
		"folded-at-the-queue-check":    {readings: []r4PreparedFoldReading{{rows: 26, owed: true}, {rows: 26, owed: true}, {rows: 1}}},
		"rows-unfolded-past-bound":     {readings: []r4PreparedFoldReading{{rows: 26, owed: true}}, fails: "not folded whole by"},
		"owed-entry-left-past-bound":   {readings: []r4PreparedFoldReading{{rows: 1, owed: true}}, fails: "doc_compaction_owed names it=true"},
		"a-partial-fold-past-bound":    {readings: []r4PreparedFoldReading{{rows: 3, owed: true}}, fails: "doc_updates rows at or below the head=3"},
		"logged-unfoldable-at-once":    {readings: []r4PreparedFoldReading{{rows: 26, owed: true, unfoldable: identifierCompactionTestStart}}, fails: "do not fold"},
		"one-row-with-no-owed-at-once": {readings: []r4PreparedFoldReading{{rows: 1}}},
	} {
		now, clock := identifierCompactionTestClock(identifierCompactionTestStart, 10*time.Second)
		reads := 0
		err := r4PreparedAwaitFold(clock, identifierCompactionTestStart, func() (r4PreparedFoldReading, error) {
			reading := c.readings[min(reads, len(c.readings)-1)]
			reads++
			return reading, nil
		})
		switch {
		case c.fails == "" && err != nil:
			t.Errorf("%s: the wait must end on the whole fold: %v", name, err)
		case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)):
			t.Errorf("%s: the wait must fail naming %q, got %v", name, c.fails, err)
		case c.fails == "not folded whole by" && !now.After(identifierCompactionTestStart.Add(identifierCompactTail+identifierCompactionGrace)):
			t.Errorf("%s: the wait failed at %s, before its bound", name, now)
		}
	}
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
	expectsRaw := r4ExpectsRaw(h)
	baseSeed, warningSeed := r4PreparedHistoricalSeedRoles(h)
	for _, form := range r4PreparedHistoryIDForms {
		h.Rig.protectTokens(r4NativeLoneCRTokens("session_ids[]", form.id)...)
	}
	for _, producer := range []r4PreparedRole{warningSeed, baseSeed} {
		t.Run(producer.Name, func(t *testing.T) {
			if producer.Name == warningSeed.Name && roles.Warning == nil {
				t.Skip("the rehearsal runs no W, so no W producer's keys are compared")
			}
			bObs, hObs := r4PreparedNewObservation(baseSeed.Name), r4PreparedNewObservation(roles.Head.Name)
			producerObs := r4PreparedNewObservation(producer.Name)
			r2Base := r4PreparedNewObservation(baseSeed.Name)
			r2Head := r4PreparedNewObservation(roles.Head.Name)
			stack := r4PreparedStartHistorical(t, h, producer, r4PreparedStackOptions{Listener: true, Label: "history-bc-" + producer.Name})
			defer stack.stop(t)
			const live = "r4p17-hbc-live"
			r4PreparedRegister(t, stack, live, nil)
			if producer.Name == baseSeed.Name && r4PreparedBaseRefusesSessionGrammar(h) {
				// B stores none of these broadcasts, so no reader has a row of B's to read.
				r4PreparedRefusedHistoricalBroadcasts(t, stack, producerObs, live)
				return
			}
			type stored struct {
				prefix, body string
				identifier   string
				keys         map[*r4Observation]string
				broadcasts   map[*r4Observation]string
				// requests are the windows of the first sends, and settled each runs on until its
				// broadcast's attempts were seen settled.
				requests, settled map[*r4Observation]identifierTimeWindow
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
						requests:   map[*r4Observation]identifierTimeWindow{},
						settled:    map[*r4Observation]identifierTimeWindow{},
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
						entry.requests[obs] = producerObs.Answers[entry.prefix+"first|"+side].Window
						entry.settled[obs] = identifierTimeWindow{Start: entry.requests[obs].Start, End: time.Now()}
					}
					all = append(all, entry)
				}
			}
			replay := func(obs *r4Observation, s *r4PreparedStack) {
				for _, entry := range all {
					key := entry.keys[obs]
					// The head refuses a lone-CR id before its claim (R2), so those replays stay out of
					// the comparison; the rehearsal refuses none, so it compares them all.
					split := !expectsRaw && r4PreparedHoldsLoneCR(entry.identifier)
					before := r4PreparedKeySnapshot(t, s, key)
					s.openWindow(t, s.Role+" before historical broadcast replays "+entry.prefix)
					var beforeEffects identifierEffectSnapshot
					var listenerBefore int64
					if obs == hObs && split {
						beforeEffects = captureEffectSnapshot(t, context.Background(), s.Pool, s.Probes, []string{"broadcasts", "messages", "message_deliveries"})
						listenerBefore = r4PreparedListenerCalls(s, "")
					}
					for _, prefer := range []string{"", "return=representation"} {
						destination := obs
						if split {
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
						if destination != obs {
							continue
						}
						if err := r4PreparedEchoedKey(answer, key); err != nil {
							t.Errorf("%s historical/broadcast-id-slot %sreplay|prefer=%s: %v", s.Role, entry.prefix, prefer, err)
						}
					}
					s.quiesce(t, s.Role+" after historical broadcast replays "+entry.prefix)
					r4PreparedObserveRequestKey(t, obs, entry.prefix+"request_keys", "historical", s, key)
					if r4PreparedKeySnapshot(t, s, key) != before {
						t.Errorf("%s historical/broadcast-id-slot %s: the stored request-key row changed during replay", s.Role, entry.prefix)
					}
					if obs == hObs && split {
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
			// Each replaying process serves this producer's keys alone, so every line it writes is
			// of its replays.
			lines := r4PreparedBroadcastLines()
			reader := r4PreparedStart(t, h, baseSeed, r4PreparedStackOptions{Peer: stack, Label: "history-bc-b-on-" + producer.Name})
			replay(bObs, reader)
			reader.Process.Terminate(t)
			reader.Process.WaitExit(t, "stop the B reader on "+producer.Name+"'s keys")
			r4PreparedObserveLines(t, bObs, reader, 0, lines)
			r4PreparedObserveSources(t, bObs, reader)
			r4PreparedObserveSources(t, r2Base, reader)
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: stack, Label: "history-bc-h-on-" + producer.Name})
			defer head.stop(t)
			replay(hObs, head)
			r4PreparedObserveLines(t, hObs, head, 0, lines)
			r4PreparedObserveSources(t, hObs, head)
			r4PreparedObserveSources(t, r2Head, head)
			for name, answer := range r2Head.Answers {
				r4PreparedEvidence(t, []string{"D37"}, "historical/broadcast-id-slot/R2-preclaim/"+name,
					fmt.Sprintf("cause=session_ids-preclaim-rule baseline_status=%d head_status=%d baseline_body_sha=%s head_body_sha=%s",
						r2Base.Answers[name].Status, answer.Status, r4PreparedDigest(string(r2Base.Answers[name].Body)), r4PreparedDigest(string(answer.Body))))
			}

			bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
			for _, entry := range all {
				name := fmt.Sprintf("historical broadcast %s %s", producer.Name, entry.prefix)
				for obs, s := range map[*r4Observation]*r4PreparedStack{bObs: reader, hObs: head} {
					r4PreparedHistoryBroadcastSources(t, obs, s, name, entry.prefix, entry.keys[obs], entry.broadcasts[obs], entry.requests[obs], entry.settled[obs])
				}
				// Every answer to a keyed request carries its key back in its Idempotency-Key header
				// (api/request_keys.go:562 at B, :569 at H), each side's replays were held to the key the case sent
				// on that side (r4PreparedEchoedKey), and only that pair stands for one another.
				if err := bToH.IDBinder.BindPair(entry.keys[bObs], entry.keys[hObs], name+" request_keys.idempotency_key"); err != nil {
					t.Fatal(err)
				}
			}
			r4PreparedCompareFor(t, h, "historical/broadcast-id-slot/"+producer.Name, nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
		})
	}
}

// r4PreparedHistoryBroadcastSources gives obs's replay answers and stored request-key row of the
// entry prefix names the rows of s's database its first send under key wrote: the request key,
// the broadcast, its messages and their attempts, and the events the write appended. The B and H
// keys of one entry wrote two broadcasts of one body into one database, which no column but the
// key tells apart, so name, the producer and entry that sent it, names each row on both sides.
// request is the first send's window and settled runs on until its attempts were seen settled.
func r4PreparedHistoryBroadcastSources(t *testing.T, obs *r4Observation, s *r4PreparedStack, name, prefix, key, broadcastID string, request, settled identifierTimeWindow) {
	t.Helper()
	catalog := r4PreparedArchCatalog(t, s, "broadcasts", "messages", "message_deliveries", "request_keys", "events")
	ids := map[string]r4PreparedSource{key: {Value: key, Source: name + " request_keys.idempotency_key"}}
	times := map[string]r4PreparedSource{}
	clock := func(resource string, row map[string]any, column, source string, window identifierTimeWindow) {
		value, ok := row[column].(string)
		if !ok {
			return
		}
		times[resource] = r4PreparedSource{Value: value, Source: source + "." + column, Clock: true}
		r4PreparedRememberWrite(t, obs, source+"."+column, r4PreparedWrite{Operation: "the first send under " + key, Window: window, Value: value})
	}
	clock("request", catalog.find("request_keys", map[string]any{"idempotency_key": key}), "committed_at", name+" request_keys", request)
	events := map[string]r4PreparedSource{}
	if broadcastID != "" {
		owners := map[string]string{broadcastID: name + " broadcasts"}
		ids[broadcastID] = r4PreparedSource{Value: broadcastID, Source: owners[broadcastID] + ".id"}
		clock("broadcast:"+broadcastID, catalog.find("broadcasts", map[string]any{"id": broadcastID}), "created_at", owners[broadcastID], request)
		for _, message := range catalog["messages"] {
			id, _ := message["id"].(string)
			if message["broadcast_id"] != broadcastID {
				continue
			}
			owners[id] = fmt.Sprintf("%s messages[target=%v]", name, message["target"])
			ids[id] = r4PreparedSource{Value: id, Source: owners[id] + ".id"}
			clock("message:"+id, message, "created_at", owners[id], request)
			for _, delivery := range catalog["message_deliveries"] {
				if delivery["message_id"] != id {
					continue
				}
				attempt := fmt.Sprintf("%s/attempt=%v", owners[id], delivery["attempt"])
				clock(fmt.Sprintf("delivery:%s/%v", id, delivery["attempt"]), delivery, "created_at", attempt, settled)
				if envelope, ok := delivery["envelope_id"].(string); ok {
					ids[envelope] = r4PreparedSource{Value: envelope, Source: attempt + ".envelope_id"}
				}
			}
		}
		// An event is named by the row its payload is about, its type and attempt, and how many
		// such events of that row came before it.
		type appendedEvent struct {
			id    int64
			row   map[string]any
			owner string
		}
		var appended []appendedEvent
		for _, event := range catalog["events"] {
			payload, _ := event["payload"].(map[string]any)
			for _, member := range []string{"message_id", "id", "broadcast_id"} {
				if ref, _ := payload[member].(string); owners[ref] != "" {
					id, _ := strconv.ParseInt(fmt.Sprint(event["id"]), 10, 64)
					appended = append(appended, appendedEvent{id: id, row: event, owner: owners[ref]})
					break
				}
			}
		}
		slices.SortFunc(appended, func(a, b appendedEvent) int { return cmp.Compare(a.id, b.id) })
		before := map[string]int{}
		for _, event := range appended {
			payload, _ := event.row["payload"].(map[string]any)
			kind := fmt.Sprintf("%s events[type=%v,attempt=%v]", event.owner, event.row["type"], payload["attempt"])
			events[fmt.Sprint(event.row["id"])] = r4PreparedSource{Value: event.row["id"], Source: fmt.Sprintf("%s#%d.id", kind, before[kind])}
			before[kind]++
		}
	}
	resource := func(node map[string]any) string {
		id, _ := node["id"].(string)
		if _, message := times["message:"+id]; id != "" && message {
			return "message:" + id
		}
		if id != "" && id == broadcastID {
			return "broadcast:" + id
		}
		if messageID, _ := node["message_id"].(string); messageID != "" {
			return fmt.Sprintf("delivery:%s/%v", messageID, node["attempt"])
		}
		return ""
	}
	var walk func(path, key string, value any)
	walk = func(path, key string, value any) {
		switch node := value.(type) {
		case map[string]any:
			created, bound := times[resource(node)]
			for member, child := range node {
				if member == "created_at" && bound {
					r4PreparedArchRememberSource(t, obs, path+".created_at", created)
					continue
				}
				walk(path+"."+member, member, child)
			}
		case []any:
			for index, child := range node {
				walk(fmt.Sprintf("%s[%d]", path, index), key, child)
			}
		case string:
			if source, ok := ids[node]; ok {
				r4PreparedArchRememberSource(t, obs, path, source)
			}
		case json.Number:
			if source, ok := events[node.String()]; ok && key == "event_ids" {
				r4PreparedArchRememberSource(t, obs, path, source)
			}
		}
	}
	for answer, observed := range obs.Answers {
		if decoded, err := decodeStrictJSON(observed.Body); err == nil && strings.HasPrefix(answer, prefix) {
			walk("answer:"+answer+":$", "", decoded)
		}
	}
	for _, row := range obs.Tables[prefix+"request_keys"] {
		root := fmt.Sprintf("table:%srequest_keys[%s]", prefix, row.Key)
		for column, value := range row.Columns {
			if source, ok := times["request"]; ok && column == "committed_at" {
				r4PreparedArchRememberSource(t, obs, root+".committed_at", source)
				continue
			}
			walk(root+"."+column, column, value)
		}
	}
}

// r4PreparedEchoedKey answers why answer does not name back, byte for byte, the key its keyed
// request sent: every answer the keyed layer judges carries the request's key in its
// Idempotency-Key header (api/request_keys.go:546 at W, :562 at B, :569 at H), a replay included.
func r4PreparedEchoedKey(answer httpAnswer, key string) error {
	if echoed := answer.header.Values(contracts.IdempotencyKeyHeader); len(echoed) != 1 || echoed[0] != key {
		return fmt.Errorf("the answer names Idempotency-Key %q, not the %q its request sent", echoed, key)
	}
	return nil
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

// r4PreparedBaseRefusesSessionGrammar reports whether the inventory gives B's main its own refusal
// of a broadcast's interior session id (control.base), the grammar refusal of 1d29d6fc8e (#10868):
// such a B refuses each historical id form, since each holds a byte outside a session route's
// grammar once trimmed, and can produce no historical broadcast row of one.
func r4PreparedBaseRefusesSessionGrammar(h *identifierRefusalsHarness) bool {
	entry, ok := h.ByID["r15-post-api-v2-broadcasts-session-ids"]
	if !ok {
		return false
	}
	spec, err := classifyIdentifierForm(entry, h.ByID, "interior")
	return err == nil && spec.Base != nil
}

// r4PreparedRefusedHistoricalBroadcasts holds a producer whose build refuses each historical id
// form (r4PreparedBaseRefusesSessionGrammar) to that refusal: for each form and shape, its first
// keyed send answers B's exact BROADCAST_INPUT refusal of the trimmed id (wtobWB33Refusal), stores
// that answer under its key with committed_at null, the status and body its wire answer carried,
// and, between a window's opening snapshot and its closing one, stores nothing else
// (r4PreparedRefusedSendProblems).
func r4PreparedRefusedHistoricalBroadcasts(t *testing.T, stack *r4PreparedStack, obs *r4Observation, live string) {
	t.Helper()
	tables := []string{"broadcasts", "messages", "message_deliveries"}
	for _, form := range r4PreparedHistoryIDForms {
		for _, shape := range []string{"mixed", "empty"} {
			ids := []string{form.id}
			if shape == "mixed" {
				ids = []string{live, form.id}
			}
			prefix := form.name + "|" + shape + "|"
			key := fmt.Sprintf("r4p17-hbc-%s-%s-%s-refused", stack.Role, form.name, shape)
			body := r4PreparedJSON(t, map[string]any{"body": "R4 historical broadcast " + form.name, "delivery": "aside", "session_ids": ids})
			stack.openWindow(t, stack.Role+" before refused historical broadcast "+prefix)
			before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, tables)
			listener := r4PreparedListenerCalls(stack, "")
			answer := r4PreparedSendBroadcast(t, obs, prefix+"first|refused", stack, "v2", body, key, "")
			stack.quiesce(t, stack.Role+" after refused historical broadcast "+prefix)
			after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, tables)
			var kept r4PreparedStoredAnswer
			if err := stack.Pool.QueryRow(context.Background(), `select status, response, committed_at is not null from request_keys where idempotency_key = $1`, key).
				Scan(&kept.status, &kept.body, &kept.committed); err != nil {
				t.Errorf("%s historical/broadcast-id-slot %s: read the key's stored answer: %v", stack.Role, prefix, err)
				continue
			}
			for _, problem := range r4PreparedRefusedSendProblems(before, after, key, r4PreparedListenerCalls(stack, "")-listener, answer, kept, wtobWB33Refusal(strings.TrimSpace(form.id))) {
				t.Errorf("%s historical/broadcast-id-slot %s: %s", stack.Role, prefix, problem)
			}
		}
	}
}

// r4PreparedStoredAnswer is a request_keys row's stored answer: its status, its response body and
// whether committed_at is set, which a transaction of the request that wrote something sets
// (store/migrations/0137_request_keys.up.sql:23-26).
type r4PreparedStoredAnswer struct {
	status    *int
	body      []byte
	committed bool
}

// r4PreparedRefusedSendProblems names how a refused keyed send differs from a refusal that stores
// nothing but its key's answer: an answer other than 400 with want's bytes, a stored answer whose
// status or body is not the wire answer's, a key row with committed_at set, any row the window
// added, changed or deleted but one request_keys row of key with committed_at null, a moved
// notification stream head, and a listener call.
func r4PreparedRefusedSendProblems(before, after identifierEffectSnapshot, key string, listenerCalls int64, answer httpAnswer, kept r4PreparedStoredAnswer, want []byte) []string {
	var out []string
	if answer.status != http.StatusBadRequest || !bytes.Equal(answer.body, want) {
		out = append(out, fmt.Sprintf("answered %d with %d bytes, want 400 with B's %d-byte BROADCAST_INPUT refusal", answer.status, len(answer.body), len(want)))
	}
	if kept.status == nil || *kept.status != answer.status || !bytes.Equal(kept.body, answer.body) {
		out = append(out, fmt.Sprintf("the key's stored answer (%d bytes) is not the %d-byte answer it sent with status %d", len(kept.body), len(answer.body), answer.status))
	}
	if kept.committed {
		out = append(out, "the key's row has committed_at set")
	}
	text := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return string(raw)
		}
		return s
	}
	keyRows := 0
	for _, table := range sortedMapKeys(before.Rows, after.Rows) {
		old, next := before.Rows[table].Rows, after.Rows[table].Rows
		for _, rowKey := range sortedMapKeys(old, next) {
			o, had := old[rowKey]
			n, has := next[rowKey]
			switch {
			case !had && has && table == "request_keys" && text(n["idempotency_key"]) == key && bytes.Equal(n["committed_at"], []byte("null")):
				keyRows++
			case had && has && maps.EqualFunc(o, n, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }):
			case !had:
				out = append(out, fmt.Sprintf("table %s: the refusal added a row", table))
			case !has:
				out = append(out, fmt.Sprintf("table %s: the refusal deleted a row", table))
			default:
				out = append(out, fmt.Sprintf("table %s: the refusal changed a row", table))
			}
		}
	}
	if keyRows != 1 {
		out = append(out, fmt.Sprintf("the refusal stored %d request_keys rows of its key with committed_at null, want 1", keyRows))
	}
	if moved := after.Probes["nats_stream_head"] - before.Probes["nats_stream_head"]; moved != 0 {
		out = append(out, fmt.Sprintf("the notification stream head moved by %d", moved))
	}
	if listenerCalls != 0 {
		out = append(out, fmt.Sprintf("the refusal made %d listener calls", listenerCalls))
	}
	return out
}

// TestR4PreparedRefusedHistoricalBroadcastStoresOnlyItsKey holds a refusing producer's check to a
// refusal that stores only its key's answer: such a send passes, and a send that answers otherwise,
// stores an answer other than its wire answer, stores a broadcast, a message or an event, stores no
// key row or one with committed_at set though it holds the 400, moves the stream head or calls the
// listener each fails, named.
func TestR4PreparedRefusedHistoricalBroadcastStoresOnlyItsKey(t *testing.T) {
	t.Parallel()
	const key = "r4p17-hbc-B-lone-cr-mixed-refused"
	refusal := wtobWB33Refusal("R4HBCIDA\rR4HBCIDB")
	keyRow := func(status, committed string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"idempotency_key": json.RawMessage(`"` + key + `"`), "status": json.RawMessage(status), "committed_at": json.RawMessage(committed)}
	}
	snapshot := func(head int64, rows map[string]map[string]map[string]json.RawMessage) identifierEffectSnapshot {
		out := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}, Probes: map[string]int64{"nats_stream_head": head}}
		for _, table := range []string{"broadcasts", "messages", "message_deliveries", "events", "request_keys"} {
			out.Rows[table] = identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
			maps.Copy(out.Rows[table].Rows, rows[table])
		}
		return out
	}
	before := snapshot(4, nil)
	stored := func(extra map[string]map[string]map[string]json.RawMessage) identifierEffectSnapshot {
		rows := map[string]map[string]map[string]json.RawMessage{"request_keys": {"idempotency_key=" + key: keyRow("400", "null")}}
		maps.Copy(rows, extra)
		return snapshot(4, rows)
	}
	refused := httpAnswer{status: http.StatusBadRequest, body: refusal}
	kept := func(status int, body []byte, committed bool) r4PreparedStoredAnswer {
		return r4PreparedStoredAnswer{status: &status, body: body, committed: committed}
	}
	keptRefusal := kept(http.StatusBadRequest, refusal, false)
	if problems := r4PreparedRefusedSendProblems(before, stored(nil), key, 0, refused, keptRefusal, refusal); len(problems) != 0 {
		t.Fatalf("a refusal that stores only its key's 400 must pass: %q", problems)
	}
	row := map[string]map[string]json.RawMessage{"id=1": {"id": json.RawMessage(`"b-1"`)}}
	committedRow := snapshot(4, map[string]map[string]map[string]json.RawMessage{"request_keys": {"idempotency_key=" + key: keyRow("400", `"2026-12-21T00:00:00Z"`)}})
	for name, tc := range map[string]struct {
		after    identifierEffectSnapshot
		listener int64
		answer   httpAnswer
		kept     r4PreparedStoredAnswer
		want     string
	}{
		"a producer that stores a broadcast":           {stored(map[string]map[string]map[string]json.RawMessage{"broadcasts": row}), 0, refused, keptRefusal, "table broadcasts: the refusal added a row"},
		"a producer that stores a message":             {stored(map[string]map[string]map[string]json.RawMessage{"messages": row}), 0, refused, keptRefusal, "table messages: the refusal added a row"},
		"a producer that appends an event":             {stored(map[string]map[string]map[string]json.RawMessage{"events": row}), 0, refused, keptRefusal, "table events: the refusal added a row"},
		"a producer that answers 201":                  {stored(nil), 0, httpAnswer{status: http.StatusCreated, body: []byte(`{"id":"b-1"}`)}, keptRefusal, "answered 201"},
		"another refusal text":                         {stored(nil), 0, httpAnswer{status: http.StatusBadRequest, body: wtobWB33Refusal("R4HBCIDA")}, keptRefusal, "answered 400"},
		"a stored body other than the wire answer's":   {stored(nil), 0, refused, kept(http.StatusBadRequest, wtobWB33Refusal("R4HBCIDA"), false), "the key's stored answer"},
		"a stored status other than the wire answer's": {stored(nil), 0, refused, kept(http.StatusCreated, refusal, false), "the key's stored answer"},
		"a committed key row holding the 400":          {committedRow, 0, refused, kept(http.StatusBadRequest, refusal, true), "the key's row has committed_at set"},
		"no key row":                                   {snapshot(4, nil), 0, refused, keptRefusal, "stored 0 request_keys rows"},
		"a moved stream head":                          {func() identifierEffectSnapshot { s := stored(nil); s.Probes["nats_stream_head"] = 5; return s }(), 0, refused, keptRefusal, "stream head moved by 1"},
		"a listener call":                              {stored(nil), 1, refused, keptRefusal, "made 1 listener calls"},
	} {
		problems := strings.Join(r4PreparedRefusedSendProblems(before, tc.after, key, tc.listener, tc.answer, tc.kept, refusal), "; ")
		if !strings.Contains(problems, tc.want) {
			t.Errorf("%s: problems %q, want one naming %q", name, problems, tc.want)
		}
	}
}

// r4PreparedHistoryReadCases are the historical cases whose reads B can make on the same
// database: each runs them on a B reader and on H and compares the two completely.
var r4PreparedHistoryReadCases = map[string]bool{"deliveries": true, "asof": true, "feed": true, "live": true, "success-replay": true, "audit": true}

// r4PreparedHistoryRead is what one program's historical reads bind beyond their values' sources:
// the stored seq each audit transaction_events seq copies, by answer and path, and the ETag the
// comment list's route derives for the list it read, by answer.
type r4PreparedHistoryRead struct {
	seqs  map[string]map[string]string
	etags map[string]string
}

// r4PreparedHistoryReads makes one program's reads of the historical data for case name and gives
// obs the rows their values copy.
func r4PreparedHistoryReads(t *testing.T, name string, fixture *r4PreparedHistoryFixture, s *r4PreparedStack, obs *r4Observation, asOf string) r4PreparedHistoryRead {
	t.Helper()
	r4PreparedHistoryRememberWrites(t, obs, fixture)
	// The reader serves every historical case, so its lines of this case are those after here.
	since := len(s.Process.Output.String())
	read := r4PreparedHistoryRead{seqs: map[string]map[string]string{}, etags: map[string]string{}}
	get := func(answerName, path string) httpAnswer {
		win := identifierTimeWindow{Start: time.Now()}
		ans, effects := s.windowedCall(t, credPersonalPerson, http.MethodGet, path, "", nil)
		win.End = time.Now()
		r4PreparedObserveAnswer(obs, answerName, http.MethodGet, ans, win)
		r4ObserveWindow(obs, answerName, effects)
		return ans
	}
	sortedIDs := func(events map[int64]string) []int64 {
		ids := slices.Collect(maps.Keys(events))
		slices.Sort(ids)
		return ids
	}
	switch name {
	case "deliveries":
		// The route's ETag stands on the list's basis as it read it, which the read itself moves
		// nothing of; a basis that moved during the read is no input to bind. Each reader's tag is
		// its own build's (r4PreparedCommentListDerivationOf).
		derivation := r4PreparedCommentListDerivationOf(t, s.Input.SourceTree)
		basis := r4PreparedReadCommentListBasis(t, s, fixture.issueKey, derivation)
		get("comments", "/api/v1/issues/"+url.PathEscape(fixture.issueKey)+"/comments")
		if after := r4PreparedReadCommentListBasis(t, s, fixture.issueKey, derivation); after != basis {
			t.Errorf("%s historical/deliveries: the comment list's basis moved during its read (%+v, then %+v)", s.Role, basis, after)
		} else {
			read.etags["comments"] = r4PreparedCommentListETag(fixture.issueKey, basis, s.Health.Commit, derivation)
		}
	case "live":
		window := beginR4Window(t, s.Pool, s.Role+" historical live")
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
		r4ObserveWindow(obs, "live", window.end(t))
		catalog := r4PreparedArchCatalog(t, s, r4PreparedHistoryTables...)
		for id, answerName := range want {
			event := catalog.find("events", map[string]any{"id": json.Number(strconv.FormatInt(id, 10))})
			source := catalog.identity("events", event)
			if event == nil || source == "" {
				t.Errorf("%s historical/live: event %d has no source identity", s.Role, id)
				continue
			}
			// A frame names its event by the event's id, written as a string.
			r4PreparedArchRememberSource(t, obs, "answer:"+answerName+":$.id", r4PreparedSource{Value: strconv.FormatInt(id, 10), Source: source + ".id"})
		}
	case "audit":
		// The reader's outbox publishes B's stored events once it starts, and the audit reads their
		// published_at.
		s.quiesce(t, s.Role+" before the historical audit")
		r4PreparedHistoryRememberPublished(t, obs, fixture)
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
			path := "/api/v1/agents/" + url.PathEscape(variant.sessionID) + "/messages"
			body := r4PreparedJSON(t, map[string]any{"body": "R4 historical message " + variant.name, "delivery": "steer"})
			header := http.Header{"Idempotency-Key": {variant.idemKey}}
			win := identifierTimeWindow{Start: time.Now()}
			ans, effects := s.windowedCall(t, credPersonalPerson, http.MethodPost, path, body, header)
			win.End = time.Now()
			r4PreparedObserveAnswer(obs, prefix, http.MethodPost, ans, win)
			r4PreparedObserveSent(obs, prefix, s, identifierBuiltRequest{Method: http.MethodPost, Path: path, Body: body, Headers: header, Credential: credPersonalPerson}, "/api/v1/agents/{session_id}/messages")
			r4ObserveWindow(obs, prefix, effects)
		case "audit":
			cmd := exec.Command(s.Input.DispatchBin, "delivery-audit", "trace", "--comment", variant.commentID)
			cmd.Env = []string{"DATABASE_URL=" + s.DatabaseURL, "HOME=" + t.TempDir()}
			win := identifierTimeWindow{Start: time.Now()}
			window := beginR4Window(t, s.Pool, s.Role+" historical audit")
			output, err := cmd.Output()
			effects := window.end(t)
			win.End = time.Now()
			status := http.StatusOK
			if err != nil {
				status = http.StatusInternalServerError
			}
			r4PreparedEvidence(t, []string{"D37"}, "historical/audit "+s.Role+" "+variant.name, "csv="+r4PreparedShape(string(output)))
			results, parsed := r4PreparedAuditResults(output)
			if !parsed {
				t.Errorf("%s historical/audit %s: delivery-audit wrote no CSV of results (%s)", s.Role, variant.name, r4PreparedShape(string(output)))
				r4PreparedObserveAnswer(obs, prefix, "CLI", httpAnswer{status: status, body: output}, win)
				r4ObserveWindow(obs, prefix, effects)
				continue
			}
			body, err := json.Marshal(map[string]any{"results": results})
			if err != nil {
				t.Fatal(err)
			}
			r4PreparedObserveAnswer(obs, prefix, "CLI", httpAnswer{status: status, body: body}, win)
			r4ObserveWindow(obs, prefix, effects)
			read.seqs[prefix] = r4PreparedHistoryAuditSources(t, obs, prefix, s, variant, results)
		}
	}
	r4PreparedObserveWrittenLines(obs, s, since, r4PreparedHistoryReadLines())
	r4PreparedObserveSources(t, obs, s)
	r4PreparedHistoryRememberTokens(obs, fixture)
	return read
}

// r4PreparedHistoryReadLines are the lines a reader logs on the routes the historical reads take:
// a keyed replay's and a handler fault's (r4PreparedRouteLines), and a comment read's whose anchor
// finds no block (api/anchors.go).
func r4PreparedHistoryReadLines() map[string]string {
	lines := maps.Clone(r4PreparedRouteLines)
	lines["anchor-position"] = "dispatch: answer a comment or ask read without its anchor's block position"
	return lines
}

// r4PreparedHistoryOutboxLines are the lines a reader's outbox logs about one event it publishes
// (outbox/batch.go, outbox/publisher.go). The batch line its publishing loop writes (outbox/lease.go
// "dispatch outbox: sent batch") is no covered producer's: R4's list names the outbox's holder
// diagnostic and log paths, its expiry-notice and fallback-copy refusals and its destination
// refusals, and its historical publication snapshots, so that line stays in H's leak scan
// (r4PreparedHistorical) and out of the comparison.
var r4PreparedHistoryOutboxLines = map[string]string{
	"outbox-stand-in":         "dispatch outbox: a stand-in went out with the payload left out",
	"outbox-stand-in-refused": "dispatch outbox: the stand-in was refused too",
	"outbox-refused":          "dispatch outbox: destination refused",
	"outbox-released":         "dispatch outbox: event released",
	"outbox-role-wait":        "dispatch outbox: event waits for its role's holder",
	"outbox-dead-letter":      "dispatch outbox: event reached dead-letter threshold",
}

// r4PreparedHistorySweepLines are the lines a reader's delivery sweep logs as it resumes and
// settles the attempts B left owed (api/delivery_sweep.go, api/comment_delivery.go).
var r4PreparedHistorySweepLines = map[string]string{
	"sweep-resume":           "dispatch: resume deliveries a process left owed",
	"sweep-resume-failed":    "dispatch: resume an owed delivery",
	"sweep-unsendable":       "dispatch: settle an owed delivery nothing can send",
	"sweep-unsendable-count": "dispatch: settled owed deliveries nothing can send",
	"sweep-superseded":       "dispatch: settle a comment mention attempt a later attempt superseded",
	"sweep-superseded-count": "dispatch: settled comment mention attempts a later attempt superseded",
	"mention-order-unread":   "dispatch: read whether a comment mention's recipient must take an earlier event first; the send waits",
	"mention-superseded":     "dispatch: settle the attempts a comment mention's send superseded",
}

// r4PreparedCommentListBasis is what api's readCommentListBasis (api/comment_queries.go:204) reads
// for an issue's comment list: the list's watermark, the transaction that last raised it, the start
// of the database server and its storage (api/comment_list_rows.go:124-141), the issue's last_seq
// and its created_at.
type r4PreparedCommentListBasis struct {
	watermark, lastSeq, createdMicros int64
	raisedBy                          uint32
	epoch                             int64
	storage                           string
}

// r4PreparedCommentListStorageSQL is api's commentListStorageSQL (api/comment_list_rows.go:131-141), which a
// test of another package cannot name, less the check that each table is logged and in its file node.
const r4PreparedCommentListStorageSQL = `coalesce((
	select case when count(*) = 11 then md5(string_agg(part, ',' order by part)) end
	from (
		select concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) as part
		from unnest(array['comments', 'comment_mentions', 'comment_deliveries', 'comment_watermarks', 'comment_list_marks']) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)
		union all
		select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values ('comments', 'comments_watermark'), ('comment_mentions', 'comment_mentions_watermark'),
		             ('comment_deliveries', 'comment_deliveries_watermark'), ('comment_watermarks', 'comment_watermarks_guard'),
		             ('comment_list_marks', 'comment_list_marks_guard')) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid
		union all
		select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from pg_proc p where p.oid = to_regprocedure('comment_list_mark(text, uuid, uuid)')
	) as storage
), '')`

// r4PreparedReadCommentListBasis reads issueKey's comment list basis on s as the build of derivation
// reads its own. An older build's list stands on its watermark, last_seq and created_at alone, so
// only a build whose tag writes the list's storage needs that storage read.
func r4PreparedReadCommentListBasis(t *testing.T, s *r4PreparedStack, issueKey string, derivation r4PreparedCommentListDerivation) r4PreparedCommentListBasis {
	t.Helper()
	var basis r4PreparedCommentListBasis
	var created time.Time
	if err := s.Pool.QueryRow(context.Background(), `
		select coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
		       floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint, `+r4PreparedCommentListStorageSQL+`,
		       coalesce(i.last_seq, 0), i.created_at
		from issues i
		left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		where i.key = $1`, issueKey).Scan(&basis.watermark, &basis.raisedBy, &basis.epoch, &basis.storage, &basis.lastSeq, &created); err != nil {
		t.Fatalf("%s read the comment list's basis: %v", s.Role, err)
	}
	// An empty storage is a list the server keeps under a random stamp (commentListStamp.settle),
	// whose tag no reading can derive.
	if derivation.raisedBy && basis.storage == "" {
		t.Fatalf("%s comment list storage of %s reads empty: a comment table, trigger or function is missing or disabled", s.Role, issueKey)
	}
	basis.createdMicros = created.UnixMicro()
	return basis
}

// The lines of an issue's whole comment list tag, each copied from the build that writes it.
const (
	// r4PreparedCommentListLinesOld is commentListETag's lines at W 6cece6d2
	// (api/comment_queries.go:203) and at the historical base seed b5d25026 (:205).
	r4PreparedCommentListLinesOld = "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nlast_seq=%d\n"
	// r4PreparedCommentListLinesRaised is commentListETag's lines at B ccd91893 and H
	// (api/comment_queries.go:248), which name the transaction that last raised the list and its
	// storage.
	r4PreparedCommentListLinesRaised = "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n"
	// r4PreparedListETagLines is listETag's closing lines, the same at W, the historical base seed,
	// B and H (api/list_answers.go:292 at the first two, :304 at the others).
	r4PreparedListETagLines = "trees=%t\nparser=%d\nbuild=%q\n"
)

// r4PreparedCommentListDerivation is how one build derives an issue's whole comment list tag: its
// display parser version (pmdoc.DisplayTreeVersion, which its listETag writes through
// pmdoc.DisplayTreeVersionNow) and whether its commentListETag writes the raise and storage lines.
type r4PreparedCommentListDerivation struct {
	parser   int
	raisedBy bool
}

var (
	r4PreparedCommentListDerivations sync.Map
	r4PreparedDisplayTreeVersionRe   = regexp.MustCompile(`(?m)^const DisplayTreeVersion = ([0-9]+)$`)
)

// r4PreparedCommentListDerivationOf is the derivation of the build whose own source is src
// (r4PreparedCommentListDerivationIn); a tree it cannot read, or one that is not its build's,
// fails t.
func r4PreparedCommentListDerivationOf(t *testing.T, src identifierSourceTree) r4PreparedCommentListDerivation {
	t.Helper()
	key := src.Dir + "\x00" + src.TreeID
	if known, ok := r4PreparedCommentListDerivations.Load(key); ok {
		return known.(r4PreparedCommentListDerivation)
	}
	derivation, err := r4PreparedCommentListDerivationIn(src)
	if err != nil {
		t.Fatal(err)
	}
	r4PreparedCommentListDerivations.Store(key, derivation)
	return derivation
}

// r4PreparedCommentListDerivationIn reads a build's derivation from its own source tree, src, not
// from the constant this test was compiled with: its parser version, and which of the two copied
// line formats its commentListETag writes. A source that holds neither format, or a listETag that
// does not close with r4PreparedListETagLines, is a build whose tag this test cannot derive.
func r4PreparedCommentListDerivationIn(src identifierSourceTree) (r4PreparedCommentListDerivation, error) {
	source := func(path string) (string, error) {
		data, err := src.readFile("packages/envoy/internal/dispatch/" + path)
		if err != nil {
			return "", fmt.Errorf("read the source of the build at %s: %w", src.Dir, err)
		}
		return string(data), nil
	}
	version, err := source("pmdoc/display_tree_version.go")
	if err != nil {
		return r4PreparedCommentListDerivation{}, err
	}
	match := r4PreparedDisplayTreeVersionRe.FindStringSubmatch(version)
	if match == nil {
		return r4PreparedCommentListDerivation{}, fmt.Errorf("the build at %s: pmdoc/display_tree_version.go declares no DisplayTreeVersion constant", src.Dir)
	}
	parser, err := strconv.Atoi(match[1])
	if err != nil {
		return r4PreparedCommentListDerivation{}, fmt.Errorf("the build at %s: DisplayTreeVersion %q: %v", src.Dir, match[1], err)
	}
	queries, err := source("api/comment_queries.go")
	if err != nil {
		return r4PreparedCommentListDerivation{}, err
	}
	old, raised := strings.Contains(queries, strconv.Quote(r4PreparedCommentListLinesOld)), strings.Contains(queries, strconv.Quote(r4PreparedCommentListLinesRaised))
	if old == raised {
		return r4PreparedCommentListDerivation{}, fmt.Errorf("the build at %s: commentListETag writes neither copied line format, or both (old=%t raised=%t)", src.Dir, old, raised)
	}
	answers, err := source("api/list_answers.go")
	if err != nil {
		return r4PreparedCommentListDerivation{}, err
	}
	if !strings.Contains(answers, strconv.Quote(r4PreparedListETagLines)) {
		return r4PreparedCommentListDerivation{}, fmt.Errorf("the build at %s: listETag does not close with the copied lines", src.Dir)
	}
	return r4PreparedCommentListDerivation{parser: parser, raisedBy: raised}, nil
}

// r4PreparedCommentListETag is the ETag a build of derivation answers an issue's whole comment list
// under when it is read with no display trees and no page: its commentListETag's lines over basis,
// closed by its listETag's with its display parser version and the build commit of the process that
// answered. Each input comes from the answering side alone, so a tag that side's function did not
// produce from it fails the comparison.
func r4PreparedCommentListETag(issueKey string, basis r4PreparedCommentListBasis, commit string, derivation r4PreparedCommentListDerivation) string {
	hash := sha256.New()
	if derivation.raisedBy {
		_, _ = fmt.Fprintf(hash, r4PreparedCommentListLinesRaised,
			issueKey, basis.createdMicros, "", "", basis.watermark, basis.raisedBy, basis.epoch, basis.storage, basis.lastSeq)
	} else {
		_, _ = fmt.Fprintf(hash, r4PreparedCommentListLinesOld, issueKey, basis.createdMicros, "", "", basis.watermark, basis.lastSeq)
	}
	_, _ = fmt.Fprintf(hash, r4PreparedListETagLines, false, derivation.parser, commit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

// r4PreparedAuditResult is one result delivery-audit writes: its header line and its rows.
type r4PreparedAuditResult struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// r4PreparedAuditResults reads delivery-audit's output, each result's header line and then its
// rows in the CSV deliveryaudit's writeRecord writes, into its results. It answers false where
// writing the fields it read back in that CSV does not give the output's exact bytes, so the
// results hold every byte of the output.
func r4PreparedAuditResults(output []byte) ([]r4PreparedAuditResult, bool) {
	var records [][]string
	var record []string
	var field []byte
	quoted := false
	for index := 0; index < len(output); index++ {
		c := output[index]
		switch {
		case quoted && c == '"' && index+1 < len(output) && output[index+1] == '"':
			field = append(field, '"')
			index++
		case quoted && c == '"':
			quoted = false
		case quoted:
			field = append(field, c)
		case c == '"':
			quoted = true
		case c == ',':
			record, field = append(record, string(field)), nil
		case c == '\n':
			records, record, field = append(records, append(record, string(field))), nil, nil
		default:
			field = append(field, c)
		}
	}
	if quoted || len(field) != 0 || record != nil {
		return nil, false
	}
	results := []r4PreparedAuditResult{}
	for _, fields := range records {
		switch {
		case fields[0] == "section":
			results = append(results, r4PreparedAuditResult{Columns: fields, Rows: [][]string{}})
		case len(results) == 0 || len(fields) != len(results[len(results)-1].Columns):
			return nil, false
		default:
			results[len(results)-1].Rows = append(results[len(results)-1].Rows, fields)
		}
	}
	var written bytes.Buffer
	for _, result := range results {
		for _, fields := range append([][]string{result.Columns}, result.Rows...) {
			for index, value := range fields {
				if index > 0 {
					written.WriteByte(',')
				}
				if strings.ContainsAny(value, ",\"\r\n") || value == `\.` {
					value = `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
				}
				written.WriteString(value)
			}
			written.WriteByte('\n')
		}
	}
	return results, bytes.Equal(written.Bytes(), output)
}

// r4PreparedHistoryAuditSources gives obs, for audit answer name, the row of s's database each
// value of results that a row generated copies, as trace.sql reads it: a transaction_events row's
// event, a comment_deliveries row's attempt, issue_state's as_of from the comment.created event
// (its published_at, else its created_at) and a thread row's comment. It answers the stored seq
// each transaction_events seq copies, by path.
func r4PreparedHistoryAuditSources(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, variant *r4PreparedHistoryVariant, results []r4PreparedAuditResult) map[string]string {
	t.Helper()
	catalog := r4PreparedArchCatalog(t, s, r4PreparedHistoryTables...)
	var created []map[string]any
	for _, event := range catalog["events"] {
		if payload, _ := event["payload"].(map[string]any); event["type"] == "comment.created" && payload["id"] == variant.commentID {
			created = append(created, event)
		}
	}
	bind := func(path, table string, row map[string]any, column string) {
		source := catalog.identity(table, row)
		if row == nil || source == "" || row[column] == nil {
			t.Errorf("%s %s: %s names no %s row the catalog names", obs.Role, name, path, table)
			return
		}
		bound := r4PreparedSource{Value: row[column], Source: source + "." + column, Clock: true}
		if column == "id" {
			bound = r4PreparedSource{Value: fmt.Sprint(row[column]), Source: source + ".id"}
		}
		r4PreparedArchRememberSource(t, obs, "answer:"+name+":"+path, bound)
	}
	seqs := map[string]string{}
	for r, result := range results {
		at := func(row int, column string) (string, string) {
			index := slices.Index(result.Columns, column)
			if index < 0 {
				t.Fatalf("%s %s: result %d has no column %s", obs.Role, name, r, column)
			}
			return fmt.Sprintf("$.results[%d].rows[%d][%d]", r, row, index), result.Rows[row][index]
		}
		for row, fields := range result.Rows {
			switch fields[0] {
			case "transaction_events":
				path, id := at(row, "event_id")
				event := catalog.find("events", map[string]any{"id": json.Number(id)})
				bind(path, "events", event, "id")
				if path, _ := at(row, "seq"); event != nil {
					seqs[path] = fmt.Sprint(event["seq"])
				}
				path, _ = at(row, "created_at")
				bind(path, "events", event, "created_at")
				if path, published := at(row, "published_at"); published != "" {
					bind(path, "events", event, "published_at")
				}
			case "comment_deliveries":
				_, target := at(row, "target")
				_, attempt := at(row, "attempt")
				path, _ := at(row, "created_at")
				bind(path, "comment_deliveries", catalog.find("comment_deliveries", map[string]any{"comment_id": variant.commentID, "target": target, "attempt": json.Number(attempt)}), "created_at")
			case "issue_state":
				path, _ := at(row, "as_of")
				if len(created) != 1 {
					t.Errorf("%s %s: %d comment.created events of the comment", obs.Role, name, len(created))
					continue
				}
				column := "created_at"
				if created[0]["published_at"] != nil {
					column = "published_at"
				}
				bind(path, "events", created[0], column)
			case "thread":
				path, id := at(row, "id")
				comment := catalog.find("comments", map[string]any{"id": id})
				bind(path, "comments", comment, "id")
				path, _ = at(row, "created_at")
				bind(path, "comments", comment, "created_at")
			}
		}
	}
	return seqs
}

// r4PreparedHistoryReadBindings holds each audit seq that copies an event's stored seq to each
// program's own stored seq of the event its row names (r4PreparedSeqRule), and each comment list's
// ETag to the one its route derives from that program's own list basis (r4PreparedCommentListETag).
func r4PreparedHistoryReadBindings(b, h r4PreparedHistoryRead) r4ComparisonConfig {
	cfg := r4ComparisonConfig{AnswerConfigs: map[string]identifierComparisonConfig{}}
	for name, paths := range b.seqs {
		answer := cfg.AnswerConfigs[name]
		for path, bStored := range paths {
			hStored, ok := h.seqs[name][path]
			answer.R4Permissions = append(answer.R4Permissions, identifierR4Permission{RuleID: r4PreparedSeqRule, Path: path, Check: func(left, right any) error {
				if !ok || left != bStored || right != hStored {
					return fmt.Errorf("seq left=%v right=%v, stored left=%s right=%s (right stored=%t)", left, right, bStored, hStored, ok)
				}
				return nil
			}})
		}
		cfg.AnswerConfigs[name] = answer
	}
	for name, bTag := range b.etags {
		answer := cfg.AnswerConfigs[name]
		hTag := h.etags[name]
		answer.DeriveETag = func(identifierObservedAnswer, identifierObservedAnswer) (string, string, string) {
			return bTag, hTag, "api commentListETag over each program's own list basis, display parser version and build commit"
		}
		cfg.AnswerConfigs[name] = answer
	}
	return cfg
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
		bRead := r4PreparedHistoryReads(t, name, baseFixture, baseFixture.reader, bObs, asOf)
		hRead := r4PreparedHistoryReads(t, name, fixture, fixture.reader, hObs, asOf)
		r4PreparedEvidence(t, []string{"D37"}, "historical/"+name+" read on historical source and target", fmt.Sprintf("answers=%d", len(hObs.Answers)))
		r4PreparedCompareFor(t, h, "historical/"+name, nil, nil, bObs, hObs, r4ComparisonConfig{}, r4PreparedHistoryReadBindings(bRead, hRead))
	}
	hObs := r4PreparedNewObservation(roles.Head.Name)
	r4PreparedAssertHistoricalStorage(t, fixture)
	hObs.Window.Start = fixture.started
	hSeqs, hRefresh := r4PreparedHistoryCheck(t, name, fixture, hObs)
	if r4PreparedHistoryPassThrough[name] {
		bObs := r4PreparedNewObservation(baseSeed.Name)
		bObs.Window.Start = baseFixture.started
		bSeqs, bRefresh := r4PreparedHistoryCheck(t, name, baseFixture, bObs)
		r4PreparedEvidence(t, []string{"D37"}, "historical/"+name+" written by a B reader and by H", fmt.Sprintf("tables=%d", len(hObs.Tables)))
		bToH := r4ComparisonConfig{TablePermissions: r4PreparedPublishedSeqBindings(bObs, hObs, bSeqs, hSeqs)}
		if name == "anchor-refresh" {
			r4PreparedRefreshBindings(&bToH, bRefresh, hRefresh)
		}
		r4PreparedCompareFor(t, h, "historical/"+name+"/writes", nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
	}
	if name == "publication" {
		var tokens []identifierSideTokenPair
		for _, variant := range fixture.variants {
			tokens = append(tokens, r4NativeLoneCRTokens("title", variant.title)...)
		}
		r4NativeAssertNoLeakOnH(t, "historical/publication/outbox-batch", nil, nil,
			fixture.reader.Process.logLines(`msg="dispatch outbox: sent batch"`), tokens, nil)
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

// r4PreparedStoredSequences is what a reader's database holds, by event id, of the owner sequences
// the written rows copy: each event's seq, its outbox record's owed_seq (nil where no record wrote
// one), its owner and that owner's last_seq when the row was read, and its published_at (zero
// while unpublished).
type r4PreparedStoredSequences struct {
	seq       map[string]int64
	owed      map[string]*int64
	owner     map[string]string
	ownerLast map[string]int64
	published map[string]time.Time
}

// r4PreparedOwedSeqRule binds an event's owed_seq to each program's own stored record of it. The
// outbox writes there its owner's last_seq as the batch that recorded the event read it
// (outbox/batch_read.go:43 at W, :45 at B and H, pendingEvent.ownerSeq; written by recordBatch,
// outbox/publisher.go:1064 at W, :1085 at B, :1086 at H),
// so it lies between the event's own seq and the owner's last_seq, and two fixtures whose batches
// record in other orders hold other values.
const r4PreparedOwedSeqRule = "generated-value-binding/D37 events.owed_seq = each reader's own stored outbox record of its owner's last_seq (no H transform)"

// r4PreparedOwedOrder holds one program's published events to the order its outbox records them
// in. The statement that publishes an event writes its published_at as now() and its owed_seq as
// the owner's last_seq its batch read (outbox/publisher.go:1048 and :1064 at W, :1069 and :1085 at
// B, :1070 and :1086 at H); an owner is recorded before its next events are read
// (outbox/publisher.go:294 at W, :313 at B, :314 at H); and an owner's last_seq only grows,
// each append taking one past it (events/broker.go:127). So over one owner's published events in
// published_at order, owed_seq never falls, and two events published at one instant, by one
// statement, hold one owed_seq.
func r4PreparedOwedOrder(stored r4PreparedStoredSequences) error {
	byOwner := map[string][]string{}
	for id, owed := range stored.owed {
		if owed != nil && !stored.published[id].IsZero() {
			byOwner[stored.owner[id]] = append(byOwner[stored.owner[id]], id)
		}
	}
	for owner, ids := range byOwner {
		slices.SortFunc(ids, func(a, b string) int { return stored.published[a].Compare(stored.published[b]) })
		for index := 1; index < len(ids); index++ {
			before, after := ids[index-1], ids[index]
			tied := stored.published[after].Equal(stored.published[before])
			if *stored.owed[after] < *stored.owed[before] || tied && *stored.owed[after] != *stored.owed[before] {
				return fmt.Errorf("owner %s's event %s published at %s holds owed_seq %d against event %s's owed_seq %d published at %s",
					owner, after, stored.published[after].Format(time.RFC3339Nano), *stored.owed[after],
					before, *stored.owed[before], stored.published[before].Format(time.RFC3339Nano))
			}
		}
	}
	return nil
}

// Concurrent delivery completion assigns owner sequences independently on the two fixtures, so
// each published or copied seq, and each copied owed_seq, binds to its own row's stored event,
// never to a replacement sequence. A table's rows pair by their key, which names what each row is
// on both sides.
func r4PreparedPublishedSeqBindings(bObs, hObs *r4Observation, b, h r4PreparedStoredSequences) []r4TablePermission {
	bOrder, hOrder := r4PreparedOwedOrder(b), r4PreparedOwedOrder(h)
	eventOf := func(columns map[string]any, published bool) string {
		if published {
			event, _ := columns["event"].(map[string]any)
			return fmt.Sprint(event["id"])
		}
		return fmt.Sprint(columns["id"])
	}
	var permissions []r4TablePermission
	for table, rows := range bObs.Tables {
		published := strings.HasPrefix(table, "published|")
		if !published && !strings.HasPrefix(table, "resumed-receipt|") && !strings.HasPrefix(table, "anchor-refreshed|") {
			continue
		}
		column := "seq"
		if published {
			column = "event.seq"
		}
		hRows := map[string]map[string]any{}
		for _, row := range hObs.Tables[table] {
			hRows[row.Key] = row.Columns
		}
		for _, row := range rows {
			bID, hID := eventOf(row.Columns, published), eventOf(hRows[row.Key], published)
			permissions = append(permissions, r4TablePermission{
				RuleID:   r4PreparedSeqRule,
				Location: r4TableLocation(table, row.Key, column),
				Check: func(left, right any) error {
					bStored, bOK := b.seq[bID]
					hStored, hOK := h.seq[hID]
					if !bOK || !hOK {
						return fmt.Errorf("no stored seq for event %s on B or event %s on H", bID, hID)
					}
					if fmt.Sprint(left) != strconv.FormatInt(bStored, 10) || fmt.Sprint(right) != strconv.FormatInt(hStored, 10) {
						return fmt.Errorf("published seq left=%v right=%v, stored left=%d right=%d", left, right, bStored, hStored)
					}
					return nil
				},
			})
			if published {
				continue
			}
			permissions = append(permissions, r4TablePermission{
				RuleID:      r4PreparedOwedSeqRule,
				Location:    r4TableLocation(table, row.Key, "owed_seq"),
				AllowAbsent: true,
				Check: func(left, right any) error {
					for _, side := range []struct {
						name   string
						value  any
						stored r4PreparedStoredSequences
						id     string
						order  error
					}{{"B", left, b, bID, bOrder}, {"H", right, h, hID, hOrder}} {
						if side.order != nil {
							return fmt.Errorf("%s: %w", side.name, side.order)
						}
						owed := side.stored.owed[side.id]
						if owed == nil || fmt.Sprint(side.value) != strconv.FormatInt(*owed, 10) {
							return fmt.Errorf("%s owed_seq %v of event %s is not its stored record", side.name, side.value, side.id)
						}
						if *owed < side.stored.seq[side.id] || *owed > side.stored.ownerLast[side.id] {
							return fmt.Errorf("%s owed_seq %d of event %s lies outside its seq %d and its owner's last_seq %d",
								side.name, *owed, side.id, side.stored.seq[side.id], side.stored.ownerLast[side.id])
						}
					}
					return nil
				},
			})
		}
	}
	return permissions
}

// r4PreparedRefreshWindow names historical/anchor-refresh's window of its reader's edit
// (r4ObserveWindow), whose rows r4PreparedRefreshBindings binds.
const r4PreparedRefreshWindow = "anchor-refresh-edit"

// r4PreparedDocumentTokenRule binds a version row's document_token to its own side's stored tree
// (r4PreparedDocumentTokenCheck).
const r4PreparedDocumentTokenRule = "generated-value-binding/D37 artifact_versions.document_token = token of each reader's own stored tree, the two trees equal under bound ids (no H transform)"

// r4PreparedRefreshSources is what one reader's database held that its anchor refresh window's
// rows copy or derive from (r4PreparedHistoryCheck).
type r4PreparedRefreshSources struct {
	// times is, by the catalog identity of its column, the created_at of each of the fixture's
	// comments and of each of their delivery attempts as the window found it
	// (r4PreparedRefreshTimes).
	times map[string]time.Time
	// tree is the document the window's version row was written from (r4PreparedReadStoredTree).
	tree r4PreparedStoredTree
	// versions is, by its number, each version of the document read whole after the edit
	// (r4PreparedObserveVersions).
	versions map[string]r4PreparedVersionStamp
	// seeded is, by number, the doc_update_row each version the fixture's seed wrote stores
	// (r4PreparedHistoryFixture.seedStamps).
	seeded map[string]string
}

// r4PreparedVersionStamp is one version row read whole: its key on its observation's table, and
// the xmin of the doc_updates row standing at its head_version as the statement that read the row
// found it ("" where none stands), which the row's doc_update_row holds when that row is the one
// its write found there.
type r4PreparedVersionStamp struct {
	key   string
	stamp string
}

// r4PreparedStoredTree is one side's document as the version row its window wrote stamped it: the
// row's key in the window and its number, and the token encoding (pmdoc EncodeTokenJSON) of the
// tree the side's stored history holds where that row was written, or err, why the history holds
// no such tree.
type r4PreparedStoredTree struct {
	row     string
	number  string
	encoded []byte
	err     error
}

// r4PreparedRefreshTimes reads, on fixture's reader's database, the created_at of each of the
// fixture's comments and of each of their delivery attempts (r4PreparedRefreshTimesOf).
func r4PreparedRefreshTimes(t *testing.T, fixture *r4PreparedHistoryFixture) map[string]time.Time {
	t.Helper()
	var comments []string
	for _, variant := range fixture.variants {
		comments = append(comments, variant.commentID, variant.resumeCommentID)
	}
	times, err := r4PreparedRefreshTimesOf(r4PreparedArchCatalog(t, fixture.reader, r4PreparedHistoryTables...), comments)
	if err != nil {
		t.Fatalf("%s: %v", fixture.reader.Role, err)
	}
	return times
}

// r4PreparedRefreshTimesOf is the created_at of each comment of comments and of each of its
// delivery attempts as catalog holds them, by the catalog identity of the column
// (r4PreparedSourceCatalog.identity), which names the same row in each fixture. A refresh event
// carries its comment as stored (docs/anchor_refresh.go:303 at W 6cece6d2, :308 at B ccd91893 and
// H): the comment's created_at and each attempt's (:429 and :537 at W, :434 and :542 at B and H),
// a resumed attempt's the fixture's backdated value.
func r4PreparedRefreshTimesOf(catalog r4PreparedSourceCatalog, comments []string) (map[string]time.Time, error) {
	times := map[string]time.Time{}
	keep := func(table string, row map[string]any) error {
		source := catalog.identity(table, row)
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["created_at"]))
		if source == "" || err != nil {
			return fmt.Errorf("a %s row of a historical comment has no source identity or no created_at (%v)", table, err)
		}
		times[source+".created_at"] = at
		return nil
	}
	for _, id := range comments {
		if err := keep("comments", catalog.find("comments", map[string]any{"id": id})); err != nil {
			return nil, err
		}
		for _, attempt := range catalog["comment_deliveries"] {
			if attempt["comment_id"] != any(id) {
				continue
			}
			if err := keep("comment_deliveries", attempt); err != nil {
				return nil, err
			}
		}
	}
	return times, nil
}

// r4PreparedReadStoredTree reads, on s's database, the token encoding of artifactID's stored tree
// where the one version row with a token that delta's window wrote of it was written. That row's
// document_token is the token of the tree its markdown was rendered from (renderStampOf,
// docs/render_stamp.go:53 at W 6cece6d2, :54 at B ccd91893 and H; versionInsert, docs/mutation.go:3408 at
// W, :3756 at B, :3757 at H), and its head_version and doc_update_row are the head that write left
// and the transaction that wrote the doc_updates row standing there. Every writer of doc_updates
// moves the head or rewrites the row standing there (DocumentStamp, docs/read_cache.go:41 at B and
// H), so a stamp that is that pair before and after the load names that tree. H's docs and pmdoc
// read B's store as B does: their reading code and the store's migrations are the same at B and H.
func r4PreparedReadStoredTree(t *testing.T, s *r4PreparedStack, artifactID string, delta *identifierRequestEffectDelta) r4PreparedStoredTree {
	t.Helper()
	var tree r4PreparedStoredTree
	var version map[string]any
	for _, row := range delta.Tables["artifact_versions"] {
		after, _ := row.Columns["after"].(map[string]any)
		if after["artifact_id"] != any(artifactID) || after["document_token"] == nil {
			continue
		}
		if version != nil {
			tree.err = fmt.Errorf("the window wrote versions %s and %s of the document with a token", tree.row, row.Key)
			return tree
		}
		version, tree.row, tree.number = after, row.Key, fmt.Sprint(after["number"])
	}
	if version == nil {
		tree.err = fmt.Errorf("the window wrote no version of the document with a token")
		return tree
	}
	ctx := context.Background()
	database, err := store.Open(ctx, s.DatabaseURL)
	if err != nil {
		t.Fatalf("%s open the store to read the document's stored tree: %v", s.Role, err)
	}
	defer database.Pool.Close()
	history := docs.NewPgVersioned(database)
	before, err := history.DocumentStamp(ctx, artifactID)
	if err != nil {
		t.Fatalf("%s read the document's stamp: %v", s.Role, err)
	}
	stored, err := docs.StoredTreeForTest(ctx, database, artifactID)
	if err != nil {
		t.Fatalf("%s read the document's stored tree: %v", s.Role, err)
	}
	after, err := history.DocumentStamp(ctx, artifactID)
	if err != nil {
		t.Fatalf("%s read the document's stamp: %v", s.Role, err)
	}
	head, row := fmt.Sprint(version["head_version"]), fmt.Sprint(version["doc_update_row"])
	if before != after || strconv.FormatInt(before.Version, 10) != head || before.Row != row {
		tree.err = fmt.Errorf("the document's stored history stood at head %d row %s and then at head %d row %s, not where version %s was written, head %s row %s",
			before.Version, before.Row, after.Version, after.Row, tree.row, head, row)
		return tree
	}
	if tree.encoded, err = stored.TokenJSON(); err != nil {
		tree.err = fmt.Errorf("encode the document's stored tree: %w", err)
	}
	return tree
}

// r4PreparedDocumentToken is the document token of a token encoding: "sha256:" and the lowercase
// hex of its SHA-256, as docs' unexported tokenHash writes the hash nodeToken takes of pmdoc's
// encoding (docs/edits.go:874-900 at W 6cece6d2, :930-956 at B ccd91893 and H).
func r4PreparedDocumentToken(encoded []byte) string {
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// r4PreparedDocumentTokenCheck holds a version row's document_token on each side to the token of
// that side's own stored tree, whether or not the two tokens are equal, and the two trees to one
// tree once binder writes each id the left's holds as the right's. The token hashes each inline
// mark with its attributes (pmdoc/token.go:17-19 and mark, :153, the same at W, B and H), and a
// comment's anchor mark carries the comment's id, which each fixture drew itself, so no binding
// reaches into the hash: the trees it hashes are compared instead.
func r4PreparedDocumentTokenCheck(l, r r4PreparedStoredTree, binder *identifierIDBinder) func(left, right any) error {
	return func(left, right any) error {
		for _, side := range []struct {
			name   string
			stored any
			tree   r4PreparedStoredTree
		}{{"B", left, l}, {"H", right, r}} {
			if side.tree.err != nil {
				return fmt.Errorf("%s: %w", side.name, side.tree.err)
			}
			if want := r4PreparedDocumentToken(side.tree.encoded); side.stored != any(want) {
				return fmt.Errorf("%s document_token %v is not %s, the token of its own stored tree", side.name, side.stored, want)
			}
		}
		lTree, lErr := decodeStrictJSON(l.encoded)
		rTree, rErr := decodeStrictJSON(r.encoded)
		if lErr != nil || rErr != nil {
			return fmt.Errorf("decode the stored trees' token encodings: B %v, H %v", lErr, rErr)
		}
		if !r4PreparedSameTokenTree(lTree, rTree, binder) {
			return fmt.Errorf("B's stored tree is not H's once each id the binder pairs is written as H's")
		}
		return nil
	}
}

// r4PreparedSameTokenTree reports whether l, a value of the left side's token encoding, is r once
// each string binder pairs is written as its pair: each member and element in its place, but a
// node's marks, which the encoding orders by their own bytes (pmdoc/token.go:128-151) and so by the
// ids they carry, as one multiset. A string binder pairs on neither side must be equal, and one it
// pairs on the right side alone is no left string's.
func r4PreparedSameTokenTree(l, r any, binder *identifierIDBinder) bool {
	switch lv := l.(type) {
	case map[string]any:
		rv, ok := r.(map[string]any)
		if !ok || len(lv) != len(rv) {
			return false
		}
		_, node := lv["type"]
		for key, child := range lv {
			other, has := rv[key]
			if !has {
				return false
			}
			if node && key == "marks" {
				if !r4PreparedSameMarks(child, other, binder) {
					return false
				}
				continue
			}
			if !r4PreparedSameTokenTree(child, other, binder) {
				return false
			}
		}
		return true
	case []any:
		rv, ok := r.([]any)
		if !ok || len(lv) != len(rv) {
			return false
		}
		for i := range lv {
			if !r4PreparedSameTokenTree(lv[i], rv[i], binder) {
				return false
			}
		}
		return true
	case string:
		rs, ok := r.(string)
		if !ok {
			return false
		}
		if mapped, bound := binder.leftToRight[lv]; bound {
			return mapped == rs
		}
		_, taken := binder.rightToLeft[rs]
		return !taken && lv == rs
	default:
		return l == r
	}
}

// r4PreparedSameMarks reports whether two nodes' marks are one multiset under binder
// (r4PreparedSameTokenTree): each left mark is a right mark no other left mark took.
func r4PreparedSameMarks(l, r any, binder *identifierIDBinder) bool {
	lv, lok := l.([]any)
	rv, rok := r.([]any)
	if !lok || !rok || len(lv) != len(rv) {
		return false
	}
	taken := make([]bool, len(rv))
marks:
	for _, mark := range lv {
		for i, other := range rv {
			if !taken[i] && r4PreparedSameTokenTree(mark, other, binder) {
				taken[i] = true
				continue marks
			}
		}
		return false
	}
	return true
}

// r4PreparedRefreshBindings adds to cfg, which compares a B reader's anchor refresh with H's, the
// bindings of the edit window's rows and calls to what each reader's database held
// (r4PreparedRefreshSources). Each time a refresh event copies from a comment or a delivery
// attempt binds as the two sides' values of one catalog identity, both exact, wherever the
// window's rows and the JSON texts of its calls carry that pair (identifierEffectContext.timeBinding,
// which looks the pair up before any window): a value one second off its own side's source, or
// another of its own side's rows', binds through no source. The document_token of the version row
// B's window wrote binds to each side's own stored tree (r4PreparedDocumentTokenCheck), in the
// window and in the versions read whole after it. In that read, the doc_update_row of each version
// the window wrote binds to its own side's stamp, read by the same statement
// (identifierRenderStampOwn): a transaction id of each side's own database, not a serial. The
// doc_update_row of each version B's seeding wrote binds to the value its own side's seed stored
// (r4PreparedSeedStamps): the fixture folded the rows those stamps name (r4PreparedFoldWhole),
// and a compaction writes no version row.
func r4PreparedRefreshBindings(cfg *r4ComparisonConfig, b, h r4PreparedRefreshSources) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	name := "window:" + r4PreparedRefreshWindow
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	answer := cfg.AnswerConfigs[name]
	answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
	if answer.TimestampPaths == nil {
		answer.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	for source, bt := range b.times {
		if ht, ok := h.times[source]; ok {
			answer.TimestampPaths["source:"+source] = identifierTimestampBinding{SourceColumn: source, LeftExpected: bt, RightExpected: ht, Preexisting: true}
		}
	}
	cfg.AnswerConfigs[name] = answer
	if b.tree.row != "" {
		cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
			RuleID:   r4PreparedDocumentTokenRule,
			Location: r4PreparedWindowLocation(name, "artifact_versions", b.tree.row, "after.document_token"),
			Check:    r4PreparedDocumentTokenCheck(b.tree, h.tree, cfg.IDBinder),
		})
		if version, ok := b.versions[b.tree.number]; ok {
			cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
				RuleID:   r4PreparedDocumentTokenRule,
				Location: r4TableLocation(r4PreparedVersionsTable, version.key, "document_token"),
				Check:    r4PreparedDocumentTokenCheck(b.tree, h.tree, cfg.IDBinder),
			})
		}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	for number, left := range b.versions {
		right := h.versions[number]
		lSeed, lSeeded := b.seeded[number]
		rSeed, rSeeded := h.seeded[number]
		cfg.TableTimestamps[fmt.Sprintf("table:%s[%s].doc_update_row", r4PreparedVersionsTable, left.key)] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
			lImage, rImage := map[string]any{"doc_update_row": l}, map[string]any{"doc_update_row": r}
			switch {
			case lSeeded != rSeeded:
				res.differ(path+" is a version one side's seed wrote and the other's did not", identifierGeneratedFact("render-stamp", path, "version seeded on one side alone", l, r))
			case lSeeded:
				if l == lSeed && r == rSeed {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "render-stamp", Source: "each side's own seed's stored doc_update_row, read before its reader started"})
					return
				}
				res.differ(path+" is not the doc_update_row its own side's seed stored", identifierGeneratedFact("render-stamp", path, "doc_update_row is not its own side's seeded stamp", l, r))
			case identifierRenderStampOwn(lImage, left.stamp) && identifierRenderStampOwn(rImage, right.stamp):
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "render-stamp", Source: "xmin of each side's own head doc_updates row, read by the same statement"})
			default:
				res.differ(path+" is not the xmin of its own side's head doc_updates row", identifierGeneratedFact("render-stamp", path, "doc_update_row is not its own side's head doc_updates row", l, r))
			}
		}}
	}
}

// TestIdentifierR4PreparedRefreshStampsBindToTheirOwnSide holds anchor-refresh's doc_update_row
// bindings (r4PreparedRefreshBindings): a version each side's seed wrote, whose head row the
// fixture's fold deleted, binds to the value its own side's seed stored and to nothing else, the
// other side's seeded value among it; the version the window wrote binds to the xmin of its own
// side's head row; and a version one side alone seeded differs.
func TestIdentifierR4PreparedRefreshStampsBindToTheirOwnSide(t *testing.T) {
	t.Parallel()
	b := r4PreparedRefreshSources{
		versions: map[string]r4PreparedVersionStamp{"1": {key: "artifact_id=a-b,number=1"}, "3": {key: "artifact_id=a-b,number=3", stamp: "9100"}},
		seeded:   map[string]string{"1": "800"},
	}
	h := r4PreparedRefreshSources{
		versions: map[string]r4PreparedVersionStamp{"1": {key: "artifact_id=a-h,number=1"}, "3": {key: "artifact_id=a-h,number=3", stamp: "9700"}},
		seeded:   map[string]string{"1": "820"},
	}
	judge := func(b, h r4PreparedRefreshSources, number string, l, r any) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4PreparedRefreshBindings(&cfg, b, h)
		path := fmt.Sprintf("table:%s[%s].doc_update_row", r4PreparedVersionsTable, b.versions[number].key)
		var res identifierComparisonResult
		cfg.TableTimestamps[path].Derived(path, l, r, nil, &res)
		return res
	}
	for name, c := range map[string]struct {
		number string
		l, r   any
		equal  bool
	}{
		"seeded-each-its-own":           {"1", "800", "820", true},
		"seeded-off-its-own-seed":       {"1", "801", "820", false},
		"seeded-the-other-sides-value":  {"1", "800", "800", false},
		"window-written-each-its-xmin":  {"3", "9100", "9700", true},
		"window-written-off-its-xmin":   {"3", "9100", "9701", false},
		"window-written-a-seeded-value": {"3", "800", "820", false},
	} {
		if res := judge(b, h, c.number, c.l, c.r); (len(res.Differences) == 0) != c.equal {
			t.Errorf("%s: equal=%t, want %t: %v", name, len(res.Differences) == 0, c.equal, res.Differences)
		}
	}
	oneSided := h
	oneSided.seeded = map[string]string{}
	if res := judge(b, oneSided, "1", "800", ""); len(res.Differences) == 0 {
		t.Error("a version one side alone seeded must differ")
	}
}

// r4PreparedVersionsTable is the table name anchor-refresh's versions read goes under.
const r4PreparedVersionsTable = "versions|artifact_versions"

// r4PreparedObserveVersions adds every artifact_versions row of artifactID on s's database to obs
// as r4PreparedVersionsTable, whole and keyed by artifact_id and number, and answers each by its
// number with its key and the xmin of the doc_updates row standing at its head_version, which the
// same statement reads beside it, as a window reads a version row's stamp (captureSchemaRows).
func r4PreparedObserveVersions(t *testing.T, obs *r4Observation, s *r4PreparedStack, artifactID string) map[string]r4PreparedVersionStamp {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `
		select row_to_json(v)::text,
			(select u.xmin::text from doc_updates u where u.artifact_id = v.artifact_id and u.version = v.head_version)
		from artifact_versions v where artifact_id = $1 order by number`, artifactID)
	if err != nil {
		t.Fatalf("%s read %s: %v", s.Role, r4PreparedVersionsTable, err)
	}
	defer rows.Close()
	versions := map[string]r4PreparedVersionStamp{}
	for rows.Next() {
		var raw string
		var stamp *string
		if err := rows.Scan(&raw, &stamp); err != nil {
			t.Fatalf("%s scan %s: %v", s.Role, r4PreparedVersionsTable, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		if err != nil {
			t.Fatalf("%s decode %s row: %v", s.Role, r4PreparedVersionsTable, err)
		}
		columns := decoded.(map[string]any)
		number := fmt.Sprint(columns["number"])
		version := r4PreparedVersionStamp{key: fmt.Sprintf("artifact_id=%v,number=%s", columns["artifact_id"], number)}
		if stamp != nil {
			version.stamp = *stamp
		}
		r4PreparedObserveRow(obs, r4PreparedVersionsTable, version.key, columns)
		versions[number] = version
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s rows %s: %v", s.Role, r4PreparedVersionsTable, err)
	}
	r4PreparedObserveSources(t, obs, s)
	return versions
}

// r4PreparedHistoryCheck holds fixture's reader to B's stored bytes on name's surface, and adds to
// obs what a surface that writes left: the envelopes published for each variant's comment, its
// resumed attempt and receipt, and its anchor refresh events. It answers the stored sequences of
// each published or copied event by event id and, for anchor-refresh, what the reader's database
// held that the edit window's rows copy or derive from.
func r4PreparedHistoryCheck(t *testing.T, name string, fixture *r4PreparedHistoryFixture, obs *r4Observation) (r4PreparedStoredSequences, r4PreparedRefreshSources) {
	sequences := r4PreparedStoredSequences{seq: map[string]int64{}, owed: map[string]*int64{}, owner: map[string]string{},
		ownerLast: map[string]int64{}, published: map[string]time.Time{}}
	var refreshed r4PreparedRefreshSources
	head := fixture.reader
	refresh := identifierTimeWindow{Start: time.Now()}
	since := len(head.Process.Output.String())
	if name == "anchor-refresh" {
		refreshed.times = r4PreparedRefreshTimes(t, fixture)
		window := beginR4Window(t, head.Pool, head.Role+" anchor refresh edit")
		edited := r4PreparedEditDocument(t, head, fixture.artifactID, map[string]any{
			"op": "replace", "find": "brown", "with": "red",
		})
		delta := window.end(t)
		r4ObserveWindow(obs, r4PreparedRefreshWindow, delta)
		if edited.status != http.StatusOK {
			t.Fatalf("historical/anchor-refresh: edit document status=%d code=%s", edited.status, edited.code())
		}
		refreshed.tree = r4PreparedReadStoredTree(t, head, fixture.artifactID, delta)
		// The issue's coverage inputs carry the id of its spec's latest version row
		// (search_coverage_issue_inputs, store/migrations/20261124011834_search_coverage_counts.up.sql:200,
		// issueSource, embedqueue/coverage.go:190, the same at B ccd91893 and H), which each fixture
		// drew itself, so each version row's id binds by the document and number it is. Each row is
		// read whole: the versions the fixture's seeding wrote are in no window, and the reader's
		// start and sweeps can rewrite them.
		refreshed.versions = r4PreparedObserveVersions(t, obs, head, fixture.artifactID)
		refreshed.seeded = fixture.seedStamps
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
			// The outbox sends an issue's event to its owner's topic and to that topic's
			// project-keyed form (outbox eventDestinations), so an envelope is its event at one
			// subject.
			table := "published|" + variant.name
			envelopes := r4PreparedNewObservation(obs.Role)
			r4PreparedObservePublished(t, envelopes, table, head, 0, ".comment.delivery", variant.commentID)
			for _, row := range envelopes.Tables[table] {
				r4PreparedObserveRow(obs, table, fmt.Sprintf("subject=%v", row.Columns["subject"]), row.Columns)
			}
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
				sequences.seq[id.String()] = stored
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
			r4PreparedObserveRows(t, obs, "resumed|"+variant.name, []string{"target", "attempt"}, head, `
				select row_to_json(d)::text from comment_deliveries d where comment_id = $1 and attempt = 1 order by target`, variant.resumeCommentID)
			r4PreparedObserveRows(t, obs, "resumed-receipt|"+variant.name, []string{"type"}, head, `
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
			rows := r4PreparedObserveRows(t, obs, "anchor-refreshed|"+variant.name, []string{"type"}, head, `
				select row_to_json(e)::text from events e where type = 'comment.anchor_refreshed'
					and payload::text like '%' || $1 || '%' order by id`, variant.commentID)
			catalog := r4PreparedArchCatalog(t, head, r4PreparedHistoryTables...)
			refresh.End = time.Now()
			for _, row := range rows {
				event := catalog.find("events", map[string]any{"id": row["id"]})
				if source := catalog.identity("events", event); event != nil && source != "" {
					r4PreparedRememberWrite(t, obs, source+".created_at", r4PreparedWrite{Operation: head.Role + "'s anchor refresh", Window: refresh, Value: fmt.Sprint(event["created_at"])})
				}
			}
		}
	}
	for table, rows := range obs.Tables {
		if !strings.HasPrefix(table, "resumed-receipt|") && !strings.HasPrefix(table, "anchor-refreshed|") {
			continue
		}
		for _, row := range rows {
			id := fmt.Sprint(row.Columns["id"])
			var source, ownerLast int64
			var owed *int64
			var owner string
			var published *time.Time
			if err := head.Pool.QueryRow(context.Background(), `
				select e.seq, e.owed_seq, i.key, i.last_seq, e.published_at
				from events e join issues i on i.key = e.issue_key
				where e.id = $1`, id).Scan(&source, &owed, &owner, &ownerLast, &published); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(row.Columns["seq"]) != strconv.FormatInt(source, 10) {
				t.Error("historical copied event sequence differs from its source column")
			}
			sequences.seq[id], sequences.owed[id], sequences.owner[id], sequences.ownerLast[id] = source, owed, owner, ownerLast
			if published != nil {
				sequences.published[id] = *published
			}
		}
	}
	// The reader publishes B's stored events and resumes B's owed attempts as it starts, so those
	// lines are read from its start; the refresh's from the case's edit on.
	switch name {
	case "publication":
		r4PreparedObserveWrittenLines(obs, head, 0, r4PreparedHistoryOutboxLines)
	case "resumed-copy":
		r4PreparedObserveWrittenLines(obs, head, 0, r4PreparedHistorySweepLines)
	case "anchor-refresh":
		lines := maps.Clone(r4PreparedHistoryOutboxLines)
		lines["handler-fault"] = r4PreparedRouteLines["handler-fault"]
		r4PreparedObserveWrittenLines(obs, head, since, lines)
	}
	r4PreparedObserveSources(t, obs, head)
	r4PreparedHistoryRememberWrites(t, obs, fixture)
	if name == "anchor-refresh" || name == "resumed-copy" {
		r4PreparedHistoryRememberPublished(t, obs, fixture)
	}
	r4PreparedHistoryRememberTokens(obs, fixture)
	return sequences, refreshed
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

// TestPreparedRefreshBindingsHoldVersionsToTheirOwnStamps holds the versions anchor-refresh reads
// whole to their render stamps (r4PreparedRefreshBindings): versions whose doc_update_row is each
// its own side's stamp compare equal, and an H doc_update_row that is B's stamp, or no side's,
// differs at that column.
func TestPreparedRefreshBindingsHoldVersionsToTheirOwnStamps(t *testing.T) {
	const key = "artifact_id=a1,number=1"
	observe := func(role, row string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		r4PreparedObserveRow(obs, r4PreparedVersionsTable, key, map[string]any{"artifact_id": "a1", "number": json.Number("1"), "doc_update_row": row})
		return obs
	}
	b := observe("B", "100")
	bSources := r4PreparedRefreshSources{versions: map[string]r4PreparedVersionStamp{"1": {key: key, stamp: "100"}}}
	hSources := r4PreparedRefreshSources{versions: map[string]r4PreparedVersionStamp{"1": {key: key, stamp: "200"}}}
	compare := func(h *r4Observation) identifierComparisonResult {
		cfg := r4Control(r4ComparisonConfig{})
		r4PreparedRefreshBindings(&cfg, bSources, hSources)
		return compareR4BToH(*b, *h, cfg)
	}
	if res := compare(observe("H", "200")); !res.Equal {
		t.Fatalf("versions holding their own stamps compared unequal: %v", res.Differences)
	}
	for name, row := range map[string]string{"b's-stamp": "100", "no-side's-stamp": "201"} {
		if res := compare(observe("H", row)); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "doc_update_row") }) {
			t.Errorf("%s: no difference at doc_update_row: %v", name, res.Differences)
		}
	}
}
