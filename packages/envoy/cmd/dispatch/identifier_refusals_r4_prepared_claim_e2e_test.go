//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() {
	for _, c := range []struct{ kind, source string }{
		{"issue-claimed", "live"}, {"issue-claimed", "origin-fallback"},
		{"contended", "origin-fallback"}, {"contended", "no-title"},
		{"unreachable-listener", "live"}, {"unreachable-listener", "origin-fallback"},
	} {
		registerR4Case(r4Case{
			Name: "claim-title/" + c.kind + "/" + c.source, PRow: "P16", DRows: []string{"D25", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedClaimTitle(t, h, c.kind, c.source) },
		})
	}
	registerR4Case(r4Case{
		Name: "claim-title/historical-replay", PRow: "P16", DRows: []string{"D25", "D38"},
		Run: r4PreparedClaimHistoricalReplay,
	})
}

const r4PreparedLoneCRWords = "a value that holds a lone carriage return"

// r4PreparedUnreachableListenerPrefix starts fetchHolderLiveness's unreachable-listener 503: the
// envoy client's ErrUnavailable text for its read of the holder's registry record.
const r4PreparedUnreachableListenerPrefix = "envoy listener unavailable: GET /v1/registry/"

type r4PreparedClaimRoute struct {
	name, method, path string
	keyed              bool
}

func r4PreparedClaimRoutes(key string) []r4PreparedClaimRoute {
	escaped := url.PathEscape(key)
	return []r4PreparedClaimRoute{
		{"v1-post", http.MethodPost, "/api/v1/issues/" + escaped + "/claim", false},
		{"v2-put", http.MethodPut, "/api/v2/issues/" + escaped + "/claim", true},
		{"v1-delete", http.MethodDelete, "/api/v1/issues/" + escaped + "/claim", false},
		{"v2-delete", http.MethodDelete, "/api/v2/issues/" + escaped + "/claim", true},
	}
}

func r4PreparedCreateIssue(t *testing.T, s *r4PreparedStack, title string) string {
	t.Helper()
	s.ensureSeedProject(t, idRefProjectKey)
	ans := s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues", r4PreparedJSON(t, map[string]any{
		"project": idRefProjectKey, "title": title,
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create issue status=%d code=%s", s.Role, ans.status, ans.code())
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(ans.body, &created); err != nil || created.Key == "" {
		t.Fatalf("%s decode created issue: %v", s.Role, err)
	}
	return created.Key
}

// r4PreparedClaimedAt is the instant every seeded claim carries: ISSUE_CLAIMED's text names the
// claim's time, so B's and H's answers compare byte for byte only when both seed the same one.
var r4PreparedClaimedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func r4PreparedSetClaim(t *testing.T, s *r4PreparedStack, key string, actor map[string]any) {
	t.Helper()
	encoded := r4PreparedJSON(t, actor)
	if _, err := s.Pool.Exec(context.Background(),
		`update issues set claimed_by = $1::jsonb, claimed_at = $3 where key = $2`, encoded, key, r4PreparedClaimedAt); err != nil {
		t.Fatalf("%s seed claim: %v", s.Role, err)
	}
}

func r4PreparedClaimActor(id, originTitle string) map[string]any {
	actor := map[string]any{"kind": "session", "id": id}
	if originTitle != "" {
		actor["origin"] = map[string]string{"session_title": originTitle}
	}
	return actor
}

// r4PreparedContendedHook moves the issue's claim between holders on every registry read
// Dispatch makes, so each attempt of the claim cycle judges a holder the row no longer shows and
// the cycle ends CLAIM_CONTENDED on the real route. Each move stamps the claim with the case's
// fixed instant, so a stored claim reads the same on every program.
func r4PreparedContendedHook(t *testing.T, s *r4PreparedStack, key string, movers []map[string]any) func() {
	t.Helper()
	var mu sync.Mutex
	next := 0
	s.Hook.Set(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			return false
		}
		mu.Lock()
		actor := movers[next%len(movers)]
		next++
		mu.Unlock()
		if _, err := s.Pool.Exec(context.Background(),
			`update issues set claimed_by = $1::jsonb, claimed_at = $3 where key = $2`, r4PreparedJSON(t, actor), key, r4PreparedClaimedAt); err != nil {
			t.Errorf("move claim during held liveness read: %v", err)
		}
		return false
	})
	return func() { s.Hook.Set(nil) }
}

type r4PreparedClaimVariant struct {
	name     string
	title    string
	holderID string
	prepared bool
	idWords  bool
}

func r4PreparedClaimVariants(kind, source string) []r4PreparedClaimVariant {
	all := []r4PreparedClaimVariant{
		{name: "lone-cr", title: "R4CLTITLEA\rR4CLTITLEB", holderID: "r4p-claim-holder-a", prepared: true},
		{name: "ordinary", title: "R4CLPLAIN title", holderID: "r4p-claim-holder-b"},
		{name: "lf", title: "R4CLLF\ntitle", holderID: "r4p-claim-holder-c"},
		{name: "crlf", title: "R4CLCRLF\r\ntitle", holderID: "r4p-claim-holder-d"},
		{name: "mixed", title: "R4CLMIX\r\r\ntitle", holderID: "r4p-claim-holder-e", prepared: true},
		{name: "literal", title: `R4CLLIT\rtitle`, holderID: "r4p-claim-holder-f"},
		{name: "holder-id", title: "R4CLIDTITLE", holderID: "R4CLHOLDERA\rR4CLHOLDERB", idWords: true},
	}
	var out []r4PreparedClaimVariant
	for _, v := range all {
		switch {
		case source == "no-title":
			// A contended answer with no origin title names the holder alone, so only the holder
			// controls apply.
			if v.name == "ordinary" || v.idWords {
				v.title = ""
				out = append(out, v)
			}
		case v.idWords && kind == "issue-claimed":
		default:
			out = append(out, v)
		}
	}
	return out
}

// r4PreparedClaimPermitted is what H may change in B's observation of one variant: where the
// formatter shows a title from a source that can hold a lone CR, that title with its lone CRs as
// LF; where it shows the holder, the lone-CR holder ID as the whole-identifier words, in the
// claim text (claimHolder) or, for the unreachable listener, in the client's path-escaped GET
// target (P04). Each holds in the first answer, its replays and its stored answer.
func r4PreparedClaimPermitted(t *testing.T, kind, source string, v r4PreparedClaimVariant, base *r4Observation, bToH *r4ComparisonConfig) {
	t.Helper()
	titleReaches := kind == "issue-claimed" || (kind == "contended" && source == "origin-fallback")
	for name := range base.Answers {
		if !strings.HasPrefix(name, v.name+"|") {
			continue
		}
		switch {
		case v.prepared && titleReaches:
			bToH.Permitted = append(bToH.Permitted, r4PermittedTransform{
				RuleID: "P16-title", Location: r4JSONLocation(name, "$.error"), Kind: r4TransformLoneCRToLF, Slot: v.title,
			})
		case v.idWords && kind == "contended":
			bToH.Permitted = append(bToH.Permitted, r4PermittedTransform{
				RuleID: "P16-holder-id", Location: r4JSONLocation(name, "$.error"), Kind: r4TransformWholeIdentifier, Slot: r4PreparedClaimRowHolder(t, base, r4PreparedClaimRoutePrefix(name)),
			})
		case v.idWords && kind == "unreachable-listener":
			answerCfg := bToH.AnswerConfigs[name]
			answerCfg.R4Permissions = append(answerCfg.R4Permissions, r4NativePathEscapedSlotPerm("P04-client-target", "$.error", v.holderID, r4LoneCRWords))
			bToH.AnswerConfigs[name] = answerCfg
		}
	}
	for table, rows := range base.Tables {
		if !strings.HasPrefix(table, v.name+"|") || !strings.HasSuffix(table, "request_keys") {
			continue
		}
		for _, row := range rows {
			response, _ := row.Columns["response"].(map[string]any)
			stored, _ := response["error"].(string)
			switch {
			case v.prepared && titleReaches:
				bToH.Permitted = append(bToH.Permitted, r4PermittedTransform{
					RuleID: "P16-title-stored", Location: r4TableLocation(table, row.Key, "response.error"), Kind: r4TransformLoneCRToLF, Slot: v.title,
				})
			case v.idWords && kind == "contended" && stored != "":
				bToH.Permitted = append(bToH.Permitted, r4PermittedTransform{
					RuleID: "P16-holder-id-stored", Location: r4TableLocation(table, row.Key, "response.error"), Kind: r4TransformWholeIdentifier, Slot: r4PreparedClaimRowHolder(t, base, strings.TrimSuffix(table, "|request_keys")),
				})
			}
		}
	}
}

// r4PreparedClaimRoutePrefix is the variant and route an answer name begins with.
func r4PreparedClaimRoutePrefix(name string) string {
	parts := strings.SplitN(name, "|", 3)
	if len(parts) < 2 {
		return name
	}
	return parts[0] + "|" + parts[1]
}

// r4PreparedClaimRowHolder is the holder id the issue's stored claim row named right after the
// route's first answer: the fact a contended refusal's text names, read from the database rather
// than from the answer under comparison.
func r4PreparedClaimRowHolder(t *testing.T, obs *r4Observation, routePrefix string) string {
	t.Helper()
	rows := obs.Tables[routePrefix+"|claim_row"]
	if len(rows) != 1 {
		t.Fatalf("%s: %d stored claim rows read after the answer, want 1", routePrefix, len(rows))
	}
	claimedBy, _ := rows[0].Columns["claimed_by"].(map[string]any)
	id, _ := claimedBy["id"].(string)
	if id == "" {
		t.Fatalf("%s: the stored claim row names no holder", routePrefix)
	}
	return id
}

// r4PreparedStoredHolder reads the holder id issueKey's claim row names now.
func r4PreparedStoredHolder(t *testing.T, s *r4PreparedStack, issueKey string) string {
	t.Helper()
	var id string
	if err := s.Pool.QueryRow(context.Background(), `select coalesce(claimed_by->>'id', '') from issues where key = $1`, issueKey).Scan(&id); err != nil || id == "" {
		t.Fatalf("%s read stored claim holder: id_empty=%t err=%v", s.Role, id == "", err)
	}
	return id
}

func r4PreparedClaimTitle(t *testing.T, h *identifierRefusalsHarness, kind, source string) {
	roles := r4PreparedRolesOf(h)
	variants := r4PreparedClaimVariants(kind, source)
	wantStatus, wantCode := http.StatusConflict, "ISSUE_CLAIMED"
	switch kind {
	case "contended":
		wantCode = "CLAIM_CONTENDED"
	case "unreachable-listener":
		wantStatus, wantCode = http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"
	}

	run := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: kind != "unreachable-listener", Label: "claim-" + kind + "-" + source})
		defer stack.stop(t)
		for _, variant := range variants {
			issueKey := r4PreparedCreateIssue(t, stack, "R4 claim title "+variant.name)
			claimant := "r4p-claim-claimant-" + variant.name
			originTitle := ""
			if source == "origin-fallback" {
				originTitle = variant.title
			}
			if kind != "unreachable-listener" && !variant.idWords {
				liveTitle := variant.title
				if source != "live" {
					liveTitle = ""
				}
				r4PreparedRegister(t, stack, variant.holderID, map[string]any{"title": liveTitle})
			}
			r4PreparedSetClaim(t, stack, issueKey, r4PreparedClaimActor(variant.holderID, originTitle))
			var release func()
			if kind == "contended" {
				// Each read moves the claim off the holder the attempt just judged (sameHolder
				// compares actors), so the first mover is not the seeded holder. A contended answer
				// names the row's holder with its origin title only, or none.
				movers := []map[string]any{
					r4PreparedClaimActor(variant.holderID+"-moved", originTitle),
					r4PreparedClaimActor(variant.holderID, originTitle),
				}
				release = r4PreparedContendedHook(t, stack, issueKey, movers)
			}
			for _, route := range r4PreparedClaimRoutes(issueKey) {
				prefix := variant.name + "|" + route.name
				header := http.Header{}
				idemKey := ""
				if route.keyed {
					idemKey = fmt.Sprintf("r4p-claim-%s-%s-%s-%s", kind, source, variant.name, route.name)
					header.Set("Idempotency-Key", idemKey)
				}
				body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": claimant}})
				stack.quiesce(t, role.Name+" before "+prefix)
				before := captureR4Probes(t, stack.Probes)
				win := identifierTimeWindow{Start: time.Now()}
				ans := stack.call(t, credSharedAgent, route.method, route.path, body, header)
				win.End = time.Now()
				r4PreparedObserveAnswer(obs, prefix, route.method, ans, win)
				if ans.status != wantStatus || ans.code() != wantCode {
					t.Fatalf("%s %s %s %s: status=%d code=%s, want %d %s", role.Name, kind, variant.name, route.name, ans.status, ans.code(), wantStatus, wantCode)
				}
				r4PreparedObserveRows(t, obs, prefix+"|claim_row", []string{"key"}, stack, `
					select row_to_json(r)::text from (select key, claimed_by from issues where key = $1) r`, issueKey)
				// The stack starts no listener, and an unset ENVOY_URL defaults to this machine's
				// (cmd/dispatch boot_config_features.go), so deps.Envoy is never nil in a process and
				// the 503 is fetchHolderLiveness's ErrUnavailable branch (issue_claim.go): the envoy
				// client's own error for its read of the holder's registry record.
				if errorText, _ := r4PreparedDecodeMember(ans.body, "error").(string); kind == "unreachable-listener" && !strings.HasPrefix(errorText, r4PreparedUnreachableListenerPrefix) {
					t.Fatalf("%s unreachable-listener %s %s: the 503 is not fetchHolderLiveness's unreachable-listener answer (%s)", role.Name, variant.name, route.name, r4PreparedShape(errorText))
				}
				if route.keyed && wantStatus < 500 {
					for _, prefer := range []string{"", r4NativePreferRecip} {
						replayHeader := http.Header{"Idempotency-Key": {idemKey}}
						if prefer != "" {
							replayHeader.Set("Prefer", prefer)
						}
						win := identifierTimeWindow{Start: time.Now()}
						replay := stack.call(t, credSharedAgent, route.method, route.path, body, replayHeader)
						win.End = time.Now()
						r4PreparedObserveAnswer(obs, prefix+"|replay prefer="+prefer, route.method, replay, win)
					}
				}
				stack.quiesce(t, role.Name+" after "+prefix)
				for probe, delta := range r4ProbeDelta(before, captureR4Probes(t, stack.Probes)) {
					obs.Probes[prefix+" "+probe] = delta
				}
				if route.keyed {
					r4PreparedObserveRequestKey(t, obs, prefix+"|request_keys", "idempotency_key="+idemKey, stack, idemKey)
				}
				r4PreparedEvidence(t, []string{"D25", "D38"}, fmt.Sprintf("role=%s kind=%s source=%s variant=%s route=%s status=%d", role.Name, kind, source, variant.name, route.name, ans.status),
					"answer_sha="+r4PreparedDigest(string(ans.body)))
			}
			if release != nil {
				release()
			}
			r4PreparedObserveRows(t, obs, variant.name+"|issues", []string{"title"}, stack, `
				select row_to_json(r)::text from (select title, claimed_by, claimed_at from issues where key = $1) r`, issueKey)
		}
		return obs
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs = run(*roles.Base)
	}
	hObs := run(roles.Head)
	if bObs == nil {
		for name, answer := range hObs.Answers {
			if errorText, _ := r4PreparedDecodeMember(answer.Body, "error").(string); r4PreparedHoldsLoneCR(errorText) {
				t.Errorf("claim-title/%s/%s %s: P claim text holds a raw lone CR", kind, source, name)
			}
		}
		return
	}
	bToH := r4ComparisonConfig{AnswerConfigs: map[string]identifierComparisonConfig{}}
	for _, variant := range variants {
		r4PreparedClaimPermitted(t, kind, source, variant, bObs, &bToH)
	}
	r4PreparedCompare(t, fmt.Sprintf("claim-title/%s/%s", kind, source), wObs, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
}

// r4PreparedHistoricalClaim is one CLAIM_CONTENDED answer a producer stores: the holder id and
// origin title the contended row names, and whether either holds a lone CR.
type r4PreparedHistoricalClaim struct {
	name, holderID, title string
	loneCR                bool
}

var r4PreparedHistoricalClaims = []r4PreparedHistoricalClaim{
	{"lone-cr", "R4HCLHOLDERA\rR4HCLHOLDERB", "R4HCLTITLEA\rR4HCLTITLEB", true},
	{"crlf", "R4HCLCRLFA\r\nR4HCLCRLFB", "R4HCLCRLF\r\ntitle", false},
	{"lf", "R4HCLLFA\nR4HCLLFB", "R4HCLLF\ntitle", false},
	{"literal", `R4HCLLITA\rR4HCLLITB`, `R4HCLLIT\rtitle`, false},
}

// r4PreparedClaimHistoricalReplay has W and then B store, for each historical claim, two keyed
// CLAIM_CONTENDED answers on the real route. The producer replays one of them itself and stops;
// H replays the other against the same database under both Prefer settings. The producer's own
// replay is the baseline: H changes only a lone-CR holder ID, to the whole-identifier words, and
// keeps the historical title and every other byte, status, header and stored column.
func r4PreparedClaimHistoricalReplay(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	if roles.Base == nil || roles.Warning == nil {
		t.Fatal("historical claim replay needs W and B producers (complete mode)")
	}
	for _, producer := range []r4PreparedRole{*roles.Warning, *roles.Base} {
		t.Run(producer.Name, func(t *testing.T) {
			stack := r4PreparedStart(t, h, producer, r4PreparedStackOptions{Listener: true, Label: "claim-history"})
			pObs := r4PreparedNewObservation(producer.Name)
			hObs := r4PreparedNewObservation(roles.Head.Name)
			type stored struct {
				route         r4PreparedClaimRoute
				body          string
				ownKey, hKey  string
				claim         r4PreparedHistoricalClaim
				storedAnswers []byte
				// holder is the id the claim row named when the producer stored its answers.
				holder string
			}
			var all []stored
			for _, claim := range r4PreparedHistoricalClaims {
				issueKey := r4PreparedCreateIssue(t, stack, "R4 historical claim "+claim.name)
				r4PreparedSetClaim(t, stack, issueKey, r4PreparedClaimActor(claim.holderID, claim.title))
				release := r4PreparedContendedHook(t, stack, issueKey, []map[string]any{
					r4PreparedClaimActor(claim.holderID+"2", claim.title),
					r4PreparedClaimActor(claim.holderID, claim.title),
				})
				route := r4PreparedClaimRoutes(issueKey)[1]
				body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "r4p-claim-history-claimant"}})
				entry := stored{route: route, body: body, claim: claim,
					ownKey: "r4p-claim-history-" + producer.Name + "-" + claim.name + "-own",
					hKey:   "r4p-claim-history-" + producer.Name + "-" + claim.name + "-h"}
				for _, key := range []string{entry.ownKey, entry.hKey} {
					ans := stack.call(t, credSharedAgent, route.method, route.path, body, http.Header{"Idempotency-Key": {key}})
					if ans.code() != "CLAIM_CONTENDED" {
						t.Fatalf("%s did not store CLAIM_CONTENDED for %s (code=%s)", producer.Name, claim.name, ans.code())
					}
					entry.storedAnswers = ans.body
					holder := r4PreparedStoredHolder(t, stack, issueKey)
					if entry.holder != "" && holder != entry.holder {
						t.Fatalf("%s %s: the two stored answers were made against different claim holders", producer.Name, claim.name)
					}
					entry.holder = holder
				}
				release()
				if errorText, _ := r4PreparedDecodeMember(entry.storedAnswers, "error").(string); claim.loneCR != r4PreparedHoldsLoneCR(errorText) {
					t.Fatalf("%s stored %s claim text whose lone CR is %t, want %t", producer.Name, claim.name, r4PreparedHoldsLoneCR(errorText), claim.loneCR)
				}
				all = append(all, entry)
			}
			replay := func(obs *r4Observation, s *r4PreparedStack, entry stored, key string) {
				for _, prefer := range []string{"", r4NativePreferRecip} {
					header := http.Header{"Idempotency-Key": {key}}
					if prefer != "" {
						header.Set("Prefer", prefer)
					}
					win := identifierTimeWindow{Start: time.Now()}
					ans := s.call(t, credSharedAgent, entry.route.method, entry.route.path, entry.body, header)
					win.End = time.Now()
					r4PreparedObserveAnswer(obs, entry.claim.name+"|replay prefer="+prefer, entry.route.method, ans, win)
				}
				r4PreparedObserveRequestKey(t, obs, entry.claim.name+"|request_keys", "historical", s, key)
			}
			for _, entry := range all {
				replay(pObs, stack, entry, entry.ownKey)
			}
			stack.Process.Terminate(t)
			stack.Process.WaitExit(t, "stop producer "+producer.Name)
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: stack, Label: "claim-history-on-" + producer.Name})
			for _, entry := range all {
				replay(hObs, head, entry, entry.hKey)
			}
			bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
			for _, entry := range all {
				if err := bToH.IDBinder.BindPair(entry.ownKey, entry.hKey, "idempotency key"); err != nil {
					t.Fatal(err)
				}
			}
			for _, entry := range all {
				if !entry.claim.loneCR {
					continue
				}
				for name := range pObs.Answers {
					if strings.HasPrefix(name, entry.claim.name+"|") {
						bToH.Permitted = append(bToH.Permitted, r4PermittedTransform{
							RuleID: "P16-holder-id-replay", Location: r4JSONLocation(name, "$.error"), Kind: r4TransformWholeIdentifier, Slot: entry.holder,
						})
					}
				}
			}
			r4PreparedCompare(t, "claim-title/historical-replay/"+producer.Name, nil, nil, pObs, hObs, r4ComparisonConfig{}, bToH)
		})
	}
}
