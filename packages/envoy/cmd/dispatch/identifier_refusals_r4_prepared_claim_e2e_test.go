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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	for _, c := range []struct{ kind, source string }{
		{"issue-claimed", "live"}, {"issue-claimed", "origin-fallback"}, {"issue-claimed", "no-title"},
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
	// pattern is the route Dispatch mounts the path under, which a keyed write's request_digest
	// covers (identifierRequestDigest).
	pattern string
}

func r4PreparedClaimRoutes(key string) []r4PreparedClaimRoute {
	escaped := url.PathEscape(key)
	const v1, v2 = "/api/v1/issues/{key}/claim", "/api/v2/issues/{key}/claim"
	return []r4PreparedClaimRoute{
		{"v1-post", http.MethodPost, "/api/v1/issues/" + escaped + "/claim", false, v1},
		{"v2-put", http.MethodPut, "/api/v2/issues/" + escaped + "/claim", true, v2},
		{"v1-delete", http.MethodDelete, "/api/v1/issues/" + escaped + "/claim", false, v1},
		{"v2-delete", http.MethodDelete, "/api/v2/issues/" + escaped + "/claim", true, v2},
		{"v1-post-keyed", http.MethodPost, "/api/v1/issues/" + escaped + "/claim", true, v1},
	}
}

// r4PreparedClaimReplayMark joins a keyed claim answer's name and a replay's Prefer value in the
// replay's answer name.
const r4PreparedClaimReplayMark = "|replay prefer="

// r4PreparedSendClaim sends one claim request on route as the shared agent and adds its answer,
// with the request it sent for it and its window, to obs as name.
func r4PreparedSendClaim(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, route r4PreparedClaimRoute, body string, header http.Header) httpAnswer {
	t.Helper()
	win := identifierTimeWindow{Start: time.Now()}
	ans, effects := s.windowedCall(t, credSharedAgent, route.method, route.path, body, header)
	win.End = time.Now()
	r4PreparedObserveClaim(obs, name, s, route, body, header, ans, win)
	r4ObserveWindow(obs, name, effects)
	return ans
}

// r4PreparedObserveClaim adds ans, the answer to a claim request the shared agent sent on route, to
// obs as name with that request: the compatibility list chooses a keyed answer's entries by the
// request's key, preference and credential.
func r4PreparedObserveClaim(obs *r4Observation, name string, s *r4PreparedStack, route r4PreparedClaimRoute, body string, header http.Header, ans httpAnswer, win identifierTimeWindow) {
	r4PreparedObserveAnswer(obs, name, route.method, ans, win)
	r4PreparedObserveSent(obs, name, s, identifierBuiltRequest{Method: route.method, Path: route.path, Body: body, Headers: header, Credential: credSharedAgent}, route.pattern)
}

func r4PreparedCreateIssue(t *testing.T, s *r4PreparedStack, title string) string {
	t.Helper()
	key, _, _, _ := r4PreparedCreateIssueAnswered(t, s, title)
	return key
}

// r4PreparedCreateIssueAnswered creates an issue titled title in s's seed project as the personal
// person, and answers its key, the create's answer, the request sent for it and the window it ran
// over. A status other than 201 fails t by name.
func r4PreparedCreateIssueAnswered(t *testing.T, s *r4PreparedStack, title string) (string, httpAnswer, identifierBuiltRequest, identifierTimeWindow) {
	t.Helper()
	s.ensureSeedProject(t, idRefProjectKey)
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Credential: credPersonalPerson, Body: r4PreparedJSON(t, map[string]any{
		"project": idRefProjectKey, "title": title,
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})}
	win := identifierTimeWindow{Start: time.Now()}
	ans := s.call(t, req.Credential, req.Method, req.Path, req.Body, nil)
	win.End = time.Now()
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create issue status=%d code=%s", s.Role, ans.status, ans.code())
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(ans.body, &created); err != nil || created.Key == "" {
		t.Fatalf("%s decode created issue: %v", s.Role, err)
	}
	return created.Key, ans, req, win
}

// A donor claim was written by its native producer before this process booted. Copying it only
// during the liveness read makes the locked decision stale without manufacturing legacy state.
func r4PreparedContendedHook(t *testing.T, s *r4PreparedStack, key string, donors []string) func() {
	t.Helper()
	var mu sync.Mutex
	next := 0
	s.Hook.Set(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			return false
		}
		mu.Lock()
		donor := donors[next%len(donors)]
		next++
		mu.Unlock()
		if result, err := s.Pool.Exec(context.Background(), `
			update issues target set claimed_by = donor.claimed_by, claimed_at = donor.claimed_at
			from issues donor where target.key = $1 and donor.key = $2`,
			key, donor); err != nil || result.RowsAffected() != 1 {
			t.Errorf("move source-written claim during liveness read: rows=%d err=%v", result.RowsAffected(), err)
		}
		return false
	})
	return func() { s.Hook.Set(nil) }
}

func r4PreparedHistoricalSeedRoles(h *identifierRefusalsHarness) (r4PreparedRole, r4PreparedRole) {
	base, warning := h.Inputs.HistoricalBaseSeed, h.Inputs.HistoricalWarningSeed
	return r4PreparedRole{Name: base.Role, Input: base}, r4PreparedRole{Name: warning.Role, Input: warning}
}

func r4PreparedStartHistorical(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, opts r4PreparedStackOptions) *r4PreparedStack {
	t.Helper()
	opts.DatabaseURL = storetest.Empty(t)
	return r4PreparedStart(t, h, role, opts)
}

type r4PreparedClaimVariant struct {
	name        string
	title       string
	holderID    string
	prepared    bool
	idWords     bool
	hasOrigin   bool
	originTitle string
	liveTitle   string
}

func r4PreparedClaimVariants(kind, source string) []r4PreparedClaimVariant {
	all := []r4PreparedClaimVariant{
		{name: "lone-cr", title: "R4CLTITLEA\rR4CLTITLEB", holderID: "r4p-claim-holder-a", prepared: true},
		{name: "ordinary", title: "R4CLPLAIN title", holderID: "r4p-claim-holder-b"},
		{name: "lf", title: "R4CLLF\ntitle", holderID: "r4p-claim-holder-c"},
		{name: "crlf", title: "R4CLCRLF\r\ntitle", holderID: "r4p-claim-holder-d"},
		{name: "mixed", title: "R4CLMIX\r\r\ntitle", holderID: "r4p-claim-holder-e", prepared: true},
		{name: "literal", title: `R4CLLIT\rtitle`, holderID: "r4p-claim-holder-f"},
		{name: "trim-ordinary", title: "R4CLTRIM title", liveTitle: " \t R4CLTRIM title \n ", holderID: "r4p-claim-holder-trim"},
		{name: "trim-lone-cr", title: "R4CLTRIMA\rR4CLTRIMB", liveTitle: " \tR4CLTRIMA\rR4CLTRIMB\n ", holderID: "r4p-claim-holder-trim-cr", prepared: true},
		{name: "holder-id", title: "R4CLIDTITLE", holderID: "R4CLHOLDERA\rR4CLHOLDERB", idWords: true},
	}
	if source == "no-title" {
		variants := []r4PreparedClaimVariant{
			{name: "absent-origin", holderID: "r4p-claim-no-origin"},
			{name: "empty-origin", holderID: "r4p-claim-empty-origin", hasOrigin: true},
			{name: "whitespace-origin", holderID: "r4p-claim-space-origin", hasOrigin: true, originTitle: " \t\n ", liveTitle: " \t\n "},
			{name: "cr-only-origin", holderID: "r4p-claim-cr-origin", hasOrigin: true, originTitle: " \r ", liveTitle: " \t\n "},
			{name: "holder-id", holderID: "R4CLHOLDERA\rR4CLHOLDERB", idWords: true},
		}
		if kind == "issue-claimed" {
			return variants[:len(variants)-1]
		}
		return variants
	}
	var out []r4PreparedClaimVariant
	for _, v := range all {
		if v.idWords && kind == "issue-claimed" {
			continue
		}
		if source == "origin-fallback" {
			v.hasOrigin = true
			v.originTitle = v.title
			if strings.HasPrefix(v.name, "trim-") {
				v.originTitle = v.liveTitle
				v.liveTitle = " \t\n "
			} else {
				v.liveTitle = ""
			}
		} else {
			v.hasOrigin, v.originTitle = true, "R4CL unselected origin"
			if v.liveTitle == "" {
				v.liveTitle = v.title
			}
		}
		out = append(out, v)
	}
	return out
}

func r4PreparedSeedClaims(t *testing.T, h *identifierRefusalsHarness, suite string, variants []r4PreparedClaimVariant, moving bool) (string, []r4APIHostSeededClaim) {
	t.Helper()
	dbURL := storetest.Empty(t)
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var seeds []r4APIHostVariant
	for _, v := range variants {
		seed := r4APIHostVariant{
			name: v.name, holderID: v.holderID, hasOrigin: v.hasOrigin, originTitle: v.originTitle,
			preFirstStageOrigin: strings.Contains(v.originTitle, "\r"), expectHolderWords: v.idWords,
		}
		seeds = append(seeds, seed)
		if moving {
			donor := seed
			donor.name += "-donor"
			seeds = append(seeds, donor)
			seed.name += "-moved"
			seed.holderID += "-moved"
			seeds = append(seeds, seed)
		}
	}
	seeded := make([]r4APIHostSeededClaim, len(seeds))
	preStage := startR4PreStageSeederProcess(t, h.Inputs.PreStageSeed, h.Rig, dbURL)
	r4APIHostEnsureSeedProject(t, preStage)
	r4APIHostSeedSubset(t, preStage, pool, true, false, suite, seeds, seeded)
	assertR4APIHostSeededClaimsPreserved(t, suite+" pre-stage writes", pool, seeded)
	preStage.stop(t)
	warning := h.Inputs.HistoricalWarningSeed
	native := r4PreparedStart(t, h, r4PreparedRole{Name: warning.Role, Input: warning}, r4PreparedStackOptions{
		DatabaseURL: dbURL, Listener: true, Label: "claim-provenance-seeder",
	})
	defer native.stop(t)
	writer := &r4APIHostProcess{
		role:       native.Role,
		commit:     warning.DispatchCommit,
		label:      fmt.Sprintf("normal cmd/dispatch warning-stage fixture writer at %s; not a compared role or serving proof", warning.DispatchCommit),
		proc:       native.Process.Process,
		port:       native.Process.port,
		binarySHA:  native.BinarySHA,
		frontDoor:  native.FrontDoor,
		directHTTP: native.DirectHTTP,
		rig:        h.Rig,
	}
	assertR4APIHostSeededClaimsPreserved(t, suite+" W upgrade", pool, seeded)
	r4APIHostSeedSubset(t, writer, pool, false, true, suite, seeds, seeded)
	assertR4APIHostSeededClaimsPreserved(t, suite+" W writes", pool, seeded)
	native.stop(t)
	for _, seed := range seeded {
		if seed.issueKey == "" {
			t.Fatal("native claim provenance cohort is incomplete")
		}
	}
	return dbURL, seeded
}

// r4PreparedScanClaim scans the head's logs for a lone-CR holder and, where scanAnswer is set, its
// answer, whose claim text names such a holder in words. The rehearsal's claim text names the raw
// holder as B's does, and is held to B's sentence instead (r4PreparedRequireClaimAnswer).
func r4PreparedScanClaim(t *testing.T, label string, stack *r4PreparedStack, answer httpAnswer, holder string, scanAnswer bool) {
	t.Helper()
	if !r4PreparedHoldsLoneCR(holder) {
		return
	}
	tokens := r4NativeLoneCRTokens("claim.actor.id", holder)
	if scanAnswer {
		var exceptions []identifierStructuredException
		if answer.status == http.StatusConflict {
			exceptions = []identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(holder)}}
		}
		r4NativeAssertNoLeakOnH(t, label, answer.body, answer.header, nil, tokens, exceptions)
	}
	r4NativeAssertNoLeakOnH(t, label+"/logs", nil, nil, strings.Split(stack.Process.Output.String(), "\n"), tokens, nil)
}

// r4PreparedClaimPermitted is what H may change in B's observation of one variant: where the
// formatter shows a title from a source that can hold a lone CR, that title with its lone CRs as
// LF; where it shows the holder, the lone-CR holder ID as the whole-identifier words, in the
// claim text (claimHolder) or, for the unreachable listener, in the client's path-escaped GET
// target (P04). Each holds in the first answer, its replays and its stored answer, the stored
// answer's copy in the row the first answer's window wrote among them; head is H's observation.
// An issue-claimed refusal also names the stored claim's time, each side's own, which the window
// copy's permission puts in place of B's (r4PreparedClaimedAtTransform); the answers and the case's
// own rows bind it as a source clock (r4PreparedSourceCatalog.diagnostic).
func r4PreparedClaimPermitted(t *testing.T, kind, source string, v r4PreparedClaimVariant, base, head *r4Observation, bToH *r4ComparisonConfig) {
	t.Helper()
	titleReaches := kind == "issue-claimed" || (kind == "contended" && source == "origin-fallback")
	for name := range base.Answers {
		if !strings.HasPrefix(name, v.name+"|") || name == v.name+"|listener" {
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
			storedError, _ := response["error"].(string)
			var stored r4PermittedTransform
			switch {
			case v.prepared && titleReaches:
				stored = r4PermittedTransform{
					RuleID: "P16-title-stored", Location: r4TableLocation(table, row.Key, "response.error"), Kind: r4TransformLoneCRToLF, Slot: v.title,
				}
			case v.idWords && kind == "contended" && storedError != "":
				stored = r4PermittedTransform{
					RuleID: "P16-holder-id-stored", Location: r4TableLocation(table, row.Key, "response.error"), Kind: r4TransformWholeIdentifier, Slot: r4PreparedClaimRowHolder(t, base, strings.TrimSuffix(table, "|request_keys")),
				}
			default:
				continue
			}
			bToH.Permitted = append(bToH.Permitted, stored)
			route := strings.TrimSuffix(table, "|request_keys")
			transform := r4FixedTransform(stored)
			if kind == "issue-claimed" {
				transform = r4PreparedClaimedAtTransform(transform, r4PreparedClaimRowTime(t, base, route), r4PreparedClaimRowTime(t, head, route))
			}
			r4PermitStoredErrors(bToH, *base, *head, route, stored.RuleID, transform)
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

// r4PreparedClaimRowTable is the name a route's read of the claimed issue's row goes under after
// the route's prefix. It ends with the table it reads, so the row's values take their sources from
// that issues row (r4PreparedSourceCatalog.observeTables), its times among them.
const r4PreparedClaimRowTable = "|claim_row|issues"

// r4PreparedClaimRowHolder is the holder id the issue's stored claim row named right after the
// route's first answer: the fact a contended refusal's text names, read from the database rather
// than from the answer under comparison.
func r4PreparedClaimRowHolder(t *testing.T, obs *r4Observation, routePrefix string) string {
	t.Helper()
	rows := obs.Tables[routePrefix+r4PreparedClaimRowTable]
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

// r4PreparedClaimedAt is how an issue-claimed refusal names the stored claim's time
// (api/issue_claim.go claimConflict.Error, the same at B and H).
func r4PreparedClaimedAt(at time.Time) string {
	return " claimed this issue at " + at.UTC().Format(time.RFC3339)
}

// r4PreparedClaimRowTime is the claimed_at the issue's stored claim row held right after the
// route's first answer, the time an issue-claimed refusal names (r4PreparedClaimedAt).
func r4PreparedClaimRowTime(t *testing.T, obs *r4Observation, routePrefix string) time.Time {
	t.Helper()
	rows := obs.Tables[routePrefix+r4PreparedClaimRowTable]
	if len(rows) != 1 {
		t.Fatalf("%s: %d stored claim rows read after the answer, want 1", routePrefix, len(rows))
	}
	raw, _ := rows[0].Columns["claimed_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("%s: the stored claim row holds no claim time: %v", routePrefix, err)
	}
	return at
}

// r4PreparedClaimedAtTransform is transform of B's issue-claimed refusal with the claim time it
// names, bAt, B's own stored claimed_at, given as hAt, H's: each side's refusal names its own
// stored claim's time, which no identifier change moves.
func r4PreparedClaimedAtTransform(transform func(bVal string) (string, error), bAt, hAt time.Time) func(bVal string) (string, error) {
	from, to := r4PreparedClaimedAt(bAt), r4PreparedClaimedAt(hAt)
	return func(bVal string) (string, error) {
		want, err := transform(bVal)
		if err != nil {
			return "", err
		}
		if strings.Count(want, from) != 1 {
			return "", fmt.Errorf("B's refusal does not name B's stored claim time once")
		}
		return strings.Replace(want, from, to, 1), nil
	}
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

// r4PreparedIssueClaimSource answers the source of issueKey's claimed_at as s stores it now.
func r4PreparedIssueClaimSource(t *testing.T, s *r4PreparedStack, issueKey string) r4PreparedSource {
	t.Helper()
	var raw string
	if err := s.Pool.QueryRow(context.Background(), `
		select row_to_json(r)::text from (select key, claimed_by, claimed_at from issues where key = $1) r`, issueKey).Scan(&raw); err != nil {
		t.Fatalf("%s read %s's claim row: %v", s.Role, issueKey, err)
	}
	value, err := decodeStrictJSON([]byte(raw))
	if err != nil {
		t.Fatalf("%s decode %s's claim row: %v", s.Role, issueKey, err)
	}
	row := value.(map[string]any)
	source, ok := r4PreparedSourceCatalog{"issues": {row}}.scalar("claimed_at", row["claimed_at"], r4PreparedResource{"issues", row})
	if !ok {
		t.Fatalf("%s: %s holds no claim time to pin", s.Role, issueKey)
	}
	return source
}

func r4PreparedClaimTitle(t *testing.T, h *identifierRefusalsHarness, kind, source string) {
	roles := r4PreparedRolesOf(h)
	raw := r4ExpectsRaw(h)
	variants := r4PreparedClaimVariants(kind, source)
	wantStatus, wantCode := http.StatusConflict, "ISSUE_CLAIMED"
	switch kind {
	case "contended":
		wantCode = "CLAIM_CONTENDED"
	case "unreachable-listener":
		wantStatus, wantCode = http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"
	}

	run := func(role r4PreparedRole) *r4Observation {
		dbURL, seeded := r4PreparedSeedClaims(t, h, "native-"+kind+"-"+source, variants, kind == "contended")
		obs := r4PreparedNewObservation(role.Name)
		stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{DatabaseURL: dbURL, Listener: kind != "unreachable-listener", Label: "claim-" + kind + "-" + source})
		defer stack.stop(t)
		assertR4APIHostSeededClaimsPreserved(t, role.Name+" native upgrade", stack.Pool, seeded)
		for index, variant := range variants {
			seedIndex := index
			if kind == "contended" {
				seedIndex *= 3
			}
			issueKey := seeded[seedIndex].issueKey
			claimant := "r4p-claim-claimant-" + variant.name
			if kind != "unreachable-listener" && !variant.idWords {
				r4PreparedRegister(t, stack, variant.holderID, map[string]any{"title": variant.liveTitle})
			}
			stack.quiesce(t, role.Name+" before claim race "+variant.name)
			var release func()
			if kind == "contended" {
				release = r4PreparedContendedHook(t, stack, issueKey, []string{
					seeded[seedIndex+2].issueKey, seeded[seedIndex+1].issueKey,
				})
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
				stack.openWindow(t, role.Name+" before "+prefix)
				before := captureR4Probes(t, stack.Probes)
				beforeEffects := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, nil)
				ans := r4PreparedSendClaim(t, obs, prefix, stack, route, body, header)
				if ans.status != wantStatus || ans.code() != wantCode {
					t.Fatalf("%s %s %s %s: status=%d code=%s, want %d %s", role.Name, kind, variant.name, route.name, ans.status, ans.code(), wantStatus, wantCode)
				}
				claimRows := r4PreparedObserveRows(t, obs, prefix+r4PreparedClaimRowTable, []string{"key"}, stack, `
					select row_to_json(i)::text from issues i where key = $1`, issueKey)
				if len(claimRows) != 1 {
					t.Fatalf("%s %s: read %d stored claim rows, want 1", role.Name, prefix, len(claimRows))
				}
				// The donor and target can hold identical claims, so value matching cannot identify
				// which issues row the route read.
				catalog := r4PreparedSourceCatalog{"issues": claimRows}
				claimTime, ok := catalog.scalar("claimed_at", claimRows[0]["claimed_at"], r4PreparedResource{"issues", claimRows[0]})
				if !ok {
					t.Fatalf("%s %s: stored claim has no issues.claimed_at source", role.Name, prefix)
				}
				r4PreparedRememberSource(obs, r4TableLocation(prefix+r4PreparedClaimRowTable, "key="+issueKey, "claimed_at").canonicalPath(), claimTime)
				if wantStatus == http.StatusConflict {
					r4PreparedRememberSource(obs, "answer:"+prefix+":$.claim.at", claimTime)
				}
				holder := r4PreparedStoredHolder(t, stack, issueKey)
				head := role.Name == roles.Head.Name
				if head {
					r4PreparedScanClaim(t, prefix, stack, ans, holder, !raw)
				}
				if wantStatus == http.StatusConflict {
					r4PreparedRequireClaimAnswer(t, stack, issueKey, route.method, ans, variant, kind, head && !raw, head && raw)
				}
				if errorText, _ := r4PreparedDecodeMember(ans.body, "error").(string); kind == "unreachable-listener" && !strings.HasPrefix(errorText, r4PreparedUnreachableListenerPrefix) {
					t.Fatalf("%s unreachable-listener %s %s: the 503 is not fetchHolderLiveness's unreachable-listener answer (%s)", role.Name, variant.name, route.name, r4PreparedShape(errorText))
				}
				if route.keyed && wantStatus < 500 {
					storedBefore := r4PreparedKeySnapshot(t, stack, idemKey)
					var storedResponse []byte
					if err := stack.Pool.QueryRow(context.Background(), `select response from request_keys where idempotency_key = $1`, idemKey).Scan(&storedResponse); err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(storedResponse, ans.body) {
						t.Errorf("%s %s: fresh claim refusal differs from its stored answer bytes", role.Name, prefix)
					}
					for _, prefer := range []string{"", r4NativePreferRecip} {
						replayHeader := http.Header{"Idempotency-Key": {idemKey}}
						if prefer != "" {
							replayHeader.Set("Prefer", prefer)
						}
						name := prefix + r4PreparedClaimReplayMark + prefer
						replay := r4PreparedSendClaim(t, obs, name, stack, route, body, replayHeader)
						r4PreparedRememberSource(obs, "answer:"+name+":$.claim.at", claimTime)
						if head {
							r4PreparedScanClaim(t, prefix+" replay", stack, replay, holder, !raw)
						}
						if !bytes.Equal(replay.body, ans.body) || replay.status != ans.status {
							t.Errorf("%s %s: retained claim refusal replay changed status or body bytes", role.Name, prefix)
						}
					}
					if r4PreparedKeySnapshot(t, stack, idemKey) != storedBefore {
						t.Errorf("%s %s: retained claim key changed on replay", role.Name, prefix)
					}
				}
				stack.quiesce(t, role.Name+" after "+prefix)
				afterEffects := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, nil)
				r4PreparedClaimEffects(t, prefix, beforeEffects, afterEffects, issueKey, idemKey, kind == "contended")
				for probe, delta := range r4ProbeDelta(before, captureR4Probes(t, stack.Probes)) {
					obs.Probes[prefix+" "+probe] = delta
				}
				if route.keyed {
					if r4PreparedObserveRequestKey(t, obs, prefix+"|request_keys", "idempotency_key="+idemKey, stack, idemKey) && wantStatus < 500 {
						r4PreparedRememberSource(obs, r4TableLocation(prefix+"|request_keys", "idempotency_key="+idemKey, "response.claim.at").canonicalPath(), claimTime)
					}
				}
				r4PreparedEvidence(t, []string{"D25", "D38"}, fmt.Sprintf("role=%s kind=%s source=%s variant=%s route=%s status=%d", role.Name, kind, source, variant.name, route.name, ans.status),
					"answer_sha="+r4PreparedDigest(string(ans.body)))
			}
			if release != nil {
				release()
			}
			if kind != "unreachable-listener" && !variant.idWords {
				record := r4PreparedObserveListenerRecord(t, obs, variant.name+"|listener", stack, variant.holderID)
				if got, _ := r4PreparedDecodeMember(record.body, "title").(string); got != variant.liveTitle {
					t.Errorf("%s %s: claim refusal changed the native listener title (got %s want %s)",
						role.Name, variant.name, r4PreparedShape(got), r4PreparedShape(variant.liveTitle))
				}
			}
			r4PreparedObserveRows(t, obs, variant.name+"|issues", []string{"title"}, stack, `
				select row_to_json(i)::text from issues i where key = $1`, issueKey)
			expected := seeded[seedIndex]
			if kind == "contended" {
				expected = seeded[seedIndex+1]
				expected.issueKey = issueKey
			}
			assertR4APIHostSeededClaimsPreserved(t, role.Name+" after claim refusals", stack.Pool, []r4APIHostSeededClaim{expected})
		}
		r4PreparedObserveLines(t, obs, stack, 0, r4PreparedClaimLines())
		r4PreparedObserveSources(t, obs, stack)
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
	}
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	bToH := r4ComparisonConfig{AnswerConfigs: map[string]identifierComparisonConfig{}}
	for _, variant := range variants {
		r4PreparedClaimPermitted(t, kind, source, variant, left, hObs, &bToH)
	}
	r4PreparedCompareFor(t, h, fmt.Sprintf("claim-title/%s/%s", kind, source), wObs, nil, bObs, hObs, r4PreparedClaimListCase(left), bToH)
}

// r4PreparedClaimListCase is the compatibility list case of a claim-title comparison: each replay
// repeats the key its own build's first answer wrote and is answered from the refusal that key
// kept, a state neither answer shows.
func r4PreparedClaimListCase(obs *r4Observation) r4ComparisonConfig {
	var cfg r4ComparisonConfig
	for name := range obs.Answers {
		if strings.Contains(name, r4PreparedClaimReplayMark) {
			cfg = r4WToBReplay(cfg, name, wtobReplayBCreated, wtobReplayBCreated)
		}
	}
	return cfg
}

// r4PreparedRequireClaimAnswer holds a conflict's claim sentence to the stored holder, the selected
// title and the stored claim time: the title's lone CRs as LF and a lone-CR holder as words where
// prepared is set, and where kept is set each difference is a protection the rehearsal head kept.
func r4PreparedRequireClaimAnswer(t *testing.T, stack *r4PreparedStack, key, method string, answer httpAnswer, variant r4PreparedClaimVariant, kind string, prepared, kept bool) {
	t.Helper()
	var rawActor []byte
	var at time.Time
	if err := stack.Pool.QueryRow(context.Background(), `select claimed_by, claimed_at from issues where key = $1`, key).Scan(&rawActor, &at); err != nil {
		t.Fatal(err)
	}
	actor, err := decodeStrictJSON(rawActor)
	if err != nil {
		t.Fatal(err)
	}
	claim, _ := r4PreparedDecodeMember(answer.body, "claim").(map[string]any)
	if !jsonEqualExact(claim["actor"], actor) {
		t.Errorf("%s: structured claim differs from its source actor", variant.name)
	}
	stamp, _ := claim["at"].(string)
	gotAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || !gotAt.Equal(at) {
		t.Errorf("%s: structured claim time differs from issues.claimed_at", variant.name)
	}
	holder, _ := actor.(map[string]any)["id"].(string)
	if prepared && r4PreparedHoldsLoneCR(holder) {
		holder = r4PreparedLoneCRWords
	}
	label := "session " + holder
	title := variant.title
	if prepared {
		title = r4PreparedLineFeeds(title)
	}
	if title != "" {
		label += " (" + title + ")"
	}
	want := label + " holds the claim on " + key + " as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
	if kind == "issue-claimed" {
		alternative := "or any human can"
		if method == http.MethodPost || method == http.MethodPut {
			alternative = "or a human can force the claim"
		}
		want = label + r4PreparedClaimedAt(at) + " and is still running; ask that session to release it, " + alternative
	}
	if got, _ := r4PreparedDecodeMember(answer.body, "error").(string); got != want {
		switch {
		case kept && variant.prepared:
			r4RequireRaw(t, variant.name+": claim sentence", "P16-title", want, got)
		case kept && variant.idWords:
			r4RequireRaw(t, variant.name+": claim sentence", "P16-holder-id", want, got)
		default:
			t.Errorf("%s: claim sentence differs from selected title, stored holder and source time (got %s want %s)", variant.name, r4PreparedShape(got), r4PreparedShape(want))
		}
	}
}

func r4PreparedClaimEffects(t *testing.T, label string, before, after identifierEffectSnapshot, issueKey, idemKey string, moving bool) {
	t.Helper()
	decodeString := func(raw json.RawMessage) string {
		var value string
		_ = json.Unmarshal(raw, &value)
		return value
	}
	for table, oldTable := range before.Rows {
		nextTable, exists := after.Rows[table]
		if !exists {
			t.Errorf("%s: refusal removed observed table %s", label, table)
			continue
		}
		for key, oldRow := range oldTable.Rows {
			nextRow, exists := nextTable.Rows[key]
			if !exists {
				t.Errorf("%s: refusal deleted a pre-existing %s row", label, table)
				continue
			}
			for column, old := range oldRow {
				if moving && table == "issues" && decodeString(oldRow["key"]) == issueKey && (column == "claimed_by" || column == "claimed_at") {
					continue
				}
				if !bytes.Equal(old, nextRow[column]) {
					t.Errorf("%s: refusal changed pre-existing %s.%s", label, table, column)
				}
			}
			if len(oldRow) != len(nextRow) {
				t.Errorf("%s: refusal changed %s column membership", label, table)
			}
		}
		for key, row := range nextTable.Rows {
			if _, existed := oldTable.Rows[key]; existed {
				continue
			}
			if table != "request_keys" || idemKey == "" || decodeString(row["idempotency_key"]) != idemKey {
				t.Errorf("%s: refusal inserted an unexpected %s row", label, table)
			}
		}
	}
	for _, finding := range identifierTableGuard(before, after) {
		t.Errorf("%s: %s", label, finding)
	}
}

// r4PreparedClaimLines are the lines Dispatch logs on a claim route's path: the keyed route's own
// (r4PreparedRouteLines) and the claim's Legion-managed status walk's (api/issue_claim.go).
func r4PreparedClaimLines() map[string]string {
	lines := maps.Clone(r4PreparedRouteLines)
	lines["claim-managed-status"] = "dispatch: claim legion_managed_status omitted"
	return lines
}

// r4PreparedHistoricalClaim is one CLAIM_CONTENDED answer a producer stores: the holder id and
// origin title the contended row names, and whether either holds a lone CR.
type r4PreparedHistoricalClaim struct {
	name, holderID, title string
	loneCR                bool
}

var r4PreparedHistoricalClaims = []r4PreparedHistoricalClaim{
	{"ordinary", "r4hcl-ordinary", "R4HCL ordinary", false},
	{"holder-id", "R4HWCLHOLDERA\rR4HWCLHOLDERB", "R4HWCL title", true},
	{"mixed", "R4HMIXHOLDERA\rR4HMIXHOLDERB", "R4HCLMIXA\r\r\nR4HCLMIXB", true},
	{"lone-cr", "R4HCLHOLDERA\rR4HCLHOLDERB", "R4HCLTITLEA\rR4HCLTITLEB", true},
	{"crlf", "R4HCLCRLFA\r\nR4HCLCRLFB", "R4HCLCRLF\r\ntitle", false},
	{"lf", "R4HCLLFA\nR4HCLLFB", "R4HCLLF\ntitle", false},
	{"literal", `R4HCLLITA\rR4HCLLITB`, `R4HCLLIT\rtitle`, false},
}

// r4PreparedClaimHistoricalReplay has W and then B store, for each historical claim, two keyed
// CLAIM_CONTENDED answers on the real route. The producer replays one of them itself and stops;
// H replays the other against the same database under both Prefer settings. The producer's own
// replay is the baseline: H changes only a lone-CR holder ID, to the whole-identifier words, and
// keeps the historical title and every other byte, status, header and stored column. W's replays
// are compared with H's in W-to-H and B's in B-to-H.
func r4PreparedClaimHistoricalReplay(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	raw := r4ExpectsRaw(h)
	baseSeed, warningSeed := r4PreparedHistoricalSeedRoles(h)
	for _, producer := range []r4PreparedRole{warningSeed, baseSeed} {
		t.Run(producer.Name, func(t *testing.T) {
			if producer.Name == warningSeed.Name && roles.Warning == nil {
				t.Skip("the rehearsal runs no W, so no W producer's replays are compared")
			}
			var variants []r4PreparedClaimVariant
			for _, claim := range r4PreparedHistoricalClaims {
				variants = append(variants, r4PreparedClaimVariant{
					name: claim.name, holderID: claim.holderID, title: claim.title,
					hasOrigin: true, originTitle: claim.title, idWords: r4PreparedHoldsLoneCR(claim.holderID),
				})
			}
			dbURL, seeded := r4PreparedSeedClaims(t, h, "historical-claim", variants, true)
			stack := r4PreparedStart(t, h, producer, r4PreparedStackOptions{DatabaseURL: dbURL, Listener: true, Label: "claim-history"})
			defer stack.stop(t)
			assertR4APIHostSeededClaimsPreserved(t, producer.Name+" historical upgrade", stack.Pool, seeded)
			stack.quiesce(t, producer.Name+" before historical claim races")
			pObs := r4PreparedNewObservation(producer.Name)
			hObs := r4PreparedNewObservation(roles.Head.Name)
			type stored struct {
				route         r4PreparedClaimRoute
				body          string
				ownKey, hKey  string
				issueKey      string
				claim         r4PreparedHistoricalClaim
				storedAnswers []byte
				holder        string
			}
			var all []stored
			for index, claim := range r4PreparedHistoricalClaims {
				issueKey := seeded[index*3].issueKey
				release := r4PreparedContendedHook(t, stack, issueKey, []string{
					seeded[index*3+2].issueKey, seeded[index*3+1].issueKey,
				})
				route := r4PreparedClaimRoutes(issueKey)[1]
				body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "r4p-claim-history-claimant"}})
				entry := stored{route: route, body: body, claim: claim, issueKey: issueKey,
					ownKey: "r4p-claim-history-" + producer.Name + "-" + claim.name + "-own",
					hKey:   "r4p-claim-history-" + producer.Name + "-" + claim.name + "-h"}
				for _, key := range []string{entry.ownKey, entry.hKey} {
					ans := stack.call(t, credSharedAgent, route.method, route.path, body, http.Header{"Idempotency-Key": {key}})
					if ans.code() != "CLAIM_CONTENDED" {
						t.Fatalf("%s did not store CLAIM_CONTENDED for %s (code=%s)", producer.Name, claim.name, ans.code())
					}
					if entry.storedAnswers != nil && !bytes.Equal(entry.storedAnswers, ans.body) {
						t.Errorf("%s %s: paired native historical answers differ", producer.Name, claim.name)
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
				before := r4PreparedKeySnapshot(t, s, key)
				expectedBody := entry.storedAnswers
				converts := obs.Role == roles.Head.Name && entry.claim.loneCR
				if converts && !raw {
					message, _ := r4PreparedDecodeMember(expectedBody, "error").(string)
					oldJSON, err := json.Marshal(message)
					if err != nil {
						t.Fatal(err)
					}
					newJSON, err := json.Marshal(strings.Replace(message, "session "+entry.holder, "session "+r4PreparedLoneCRWords, 1))
					if err != nil {
						t.Fatal(err)
					}
					expectedBody = bytes.Replace(expectedBody, oldJSON, newJSON, 1)
				}
				// The stored answer's claim is the one the hook copied into this issue from its
				// donor, which still holds it, so only the issue's key names the row it was read from.
				claimTime := r4PreparedIssueClaimSource(t, s, entry.issueKey)
				for _, prefer := range []string{"", r4NativePreferRecip} {
					header := http.Header{"Idempotency-Key": {key}}
					if prefer != "" {
						header.Set("Prefer", prefer)
					}
					name := entry.claim.name + r4PreparedClaimReplayMark + prefer
					ans := r4PreparedSendClaim(t, obs, name, s, entry.route, entry.body, header)
					r4PreparedRememberSource(obs, "answer:"+name+":$.claim.at", claimTime)
					held := ans.status == http.StatusConflict && ans.code() == "CLAIM_CONTENDED"
					switch {
					case raw && converts && held:
						r4RequireRaw(t, obs.Role+" historical "+entry.claim.name+" replay", "P16-holder-id-replay", string(expectedBody), string(ans.body))
					case !held || !bytes.Equal(ans.body, expectedBody):
						t.Errorf("%s historical %s: replay changed bytes outside the exact holder-ID substitution", obs.Role, entry.claim.name)
					}
					if obs.Role == roles.Head.Name {
						r4PreparedScanClaim(t, entry.claim.name+" historical replay", s, ans, entry.holder, !raw)
					}
				}
				r4PreparedObserveRequestKey(t, obs, entry.claim.name+"|request_keys", "historical", s, key)
				r4PreparedRememberSource(obs, r4TableLocation(entry.claim.name+"|request_keys", "historical", "response.claim.at").canonicalPath(), claimTime)
				if r4PreparedKeySnapshot(t, s, key) != before {
					t.Errorf("%s historical %s: replay changed the stored request key", obs.Role, entry.claim.name)
				}
			}
			lines := r4PreparedClaimLines()
			since := len(stack.Process.Output.String())
			for _, entry := range all {
				replay(pObs, stack, entry, entry.ownKey)
			}
			stack.Process.Terminate(t)
			stack.Process.WaitExit(t, "stop producer "+producer.Name)
			r4PreparedObserveLines(t, pObs, stack, since, lines)
			r4PreparedObserveSources(t, pObs, stack)
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: stack, Label: "claim-history-on-" + producer.Name})
			defer head.stop(t)
			since = len(head.Process.Output.String())
			for _, entry := range all {
				replay(hObs, head, entry, entry.hKey)
			}
			r4PreparedObserveLines(t, hObs, head, since, lines)
			r4PreparedObserveSources(t, hObs, head)
			toHead := r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{}}
			for _, entry := range all {
				if err := toHead.IDBinder.BindPair(entry.ownKey, entry.hKey, "idempotency key"); err != nil {
					t.Fatal(err)
				}
				toHead.TableIDPaths[entry.claim.name+"|request_keys.headers.Idempotency-Key[0]"] = "idempotency key"
			}
			for _, entry := range all {
				if !entry.claim.loneCR {
					continue
				}
				for name := range pObs.Answers {
					if strings.HasPrefix(name, entry.claim.name+"|") {
						toHead.Permitted = append(toHead.Permitted, r4PermittedTransform{
							RuleID: "P16-holder-id-replay", Location: r4JSONLocation(name, "$.error"), Kind: r4TransformWholeIdentifier, Slot: entry.holder,
						})
					}
				}
			}
			caseID := "claim-title/historical-replay/" + producer.Name
			if producer.Name == warningSeed.Name {
				r4PreparedClaimCompareWToH(t, caseID, pObs, hObs, toHead)
			} else {
				r4PreparedCompareFor(t, h, caseID, nil, nil, pObs, hObs, r4ComparisonConfig{}, toHead)
			}
		})
	}
}

// r4PreparedClaimCompareWToH compares a historical W producer's replays w with H's h, in W-to-H,
// under cfg alone: r4PreparedCompare compares its b in B-to-H, and its W-to-head comparison asks
// the compatibility list, which no historical replay of this case consults.
func r4PreparedClaimCompareWToH(t *testing.T, caseID string, w, h *r4Observation, cfg r4ComparisonConfig) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	identifierInventoryNoWToB(t, "a historical W producer's replays are compared with H's alone")
	end := time.Now()
	for _, obs := range []*r4Observation{w, h} {
		if obs.Window.End.IsZero() {
			obs.Window.End = end
		}
	}
	if err := r4PreparedBindObservations(&cfg, w, h); err != nil {
		t.Errorf("%s: W-to-H generated identities do not pair one to one: %v", caseID, err)
	}
	cfg.Mode = compareWToH
	res := compareR4Observations(*w, *h, cfg)
	for _, binding := range res.Bindings {
		t.Logf("r4-binding case=%s comparison=W-to-H path=%s kind=%s source=%s", caseID, binding.Path, binding.Kind, binding.Source)
	}
	if !res.Equal {
		t.Errorf("%s: W-to-H comparison failed:\n  %s", caseID, strings.Join(res.Differences, "\n  "))
	}
}

func TestPreparedClaimedAtTransformNamesEachSidesClaimTime(t *testing.T) {
	t.Parallel()
	const title = "R4CLTITLEA\rR4CLTITLEB"
	bAt := time.Date(2026, 12, 15, 12, 0, 1, 500, time.UTC)
	hAt := bAt.Add(3*time.Minute + 7*time.Second)
	refusal := func(title string, at time.Time) string {
		return "session r4p-claim-holder-a (" + title + ")" + r4PreparedClaimedAt(at) +
			" and is still running; ask that session to release it, or a human can force the claim"
	}
	transform := r4PreparedClaimedAtTransform(r4FixedTransform(r4PermittedTransform{Kind: r4TransformLoneCRToLF, Slot: title}), bAt, hAt)
	check := r4NativeExactStringPerm("P16-title-stored", "", transform).Check
	b := refusal(title, bAt)
	if err := check(b, refusal(r4PreparedLineFeeds(title), hAt)); err != nil {
		t.Fatalf("H's refusal with the title's lone CR as LF and H's own claim time must pass: %v", err)
	}
	for name, h := range map[string]string{
		"b's-claim-time":    refusal(r4PreparedLineFeeds(title), bAt),
		"another-time":      refusal(r4PreparedLineFeeds(title), hAt.Add(time.Second)),
		"title-unconverted": refusal(title, hAt),
	} {
		if check(b, h) == nil {
			t.Errorf("%s: H's refusal must fail", name)
		}
	}
	for name, b := range map[string]string{
		"names-no-claim-time-of-b": refusal(title, hAt),
		"names-it-twice":           refusal(title, bAt) + r4PreparedClaimedAt(bAt),
	} {
		if _, err := transform(b); err == nil {
			t.Errorf("%s: B's refusal must not transform", name)
		}
	}
}

// TestPreparedClaimAnswersReachTheListWithTheirKeys holds each keyed claim-title answer to reach the
// compatibility list with the request it was sent with (r4PreparedObserveClaim): its route, its key,
// its preference and the shared agent's credential, and a replay as a repeat of the key its own
// build wrote (r4PreparedClaimListCase). WB-4b then holds W's two Vary lines against B's one merged
// line, and a replay's Idempotency-Replayed line. An answer kept without its request, a replay
// without the case's replay state and the unkeyed route's answer get no such rule.
func TestPreparedClaimAnswersReachTheListWithTheirKeys(t *testing.T) {
	t.Parallel()
	const key = "r4p-claim-issue-claimed-live-ordinary-v2-put"
	stack := &r4PreparedStack{identifierRoleStack: &identifierRoleStack{Process: &dispatchProcess{port: 1}}}
	routes := r4PreparedClaimRoutes("R4CL-1")
	unkeyed, keyed := routes[0], routes[1]
	plain, fresh := "ordinary|"+unkeyed.name, "ordinary|"+keyed.name
	// prefers is each keyed answer's Prefer value, by answer name.
	prefers := map[string]string{fresh: ""}
	for _, prefer := range []string{"", r4NativePreferRecip} {
		prefers[fresh+r4PreparedClaimReplayMark+prefer] = prefer
	}
	body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "r4p-claim-claimant-ordinary"}})
	refusal := []byte(`{"code":"ISSUE_CLAIMED","error":"session r4p-claim-holder-b claimed this issue"}` + "\n")
	observe := func(role string, keyedVary []string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		answer := func(vary []string, header http.Header) httpAnswer {
			header = header.Clone()
			header["Content-Type"] = []string{"application/json"}
			header["Vary"] = vary
			return httpAnswer{status: http.StatusConflict, header: header, body: refusal}
		}
		r4PreparedObserveClaim(obs, plain, stack, unkeyed, body, http.Header{}, answer(wtobVaryLines, http.Header{}), identifierTimeWindow{})
		for name, prefer := range prefers {
			sent, echoed := http.Header{"Idempotency-Key": {key}}, http.Header{"Idempotency-Key": {key}}
			if prefer != "" {
				sent.Set("Prefer", prefer)
			}
			if name != fresh {
				echoed.Set("Idempotency-Replayed", "?1")
			}
			r4PreparedObserveClaim(obs, name, stack, keyed, body, sent, answer(keyedVary, echoed), identifierTimeWindow{})
		}
		return obs
	}
	w, b := observe("W", wtobVaryLines), observe("B", wtobVaryMerged)
	listCase := func(cfg r4ComparisonConfig, w, b *r4Observation) identifierWToBObservationCase {
		cfg = r4WToBForCase("claim-title/issue-claimed/live", cfg)
		cfg.Mode = compareWToB
		return identifierWToBObservationCaseOf(cfg, *w, *b)
	}
	// wb4b reports whether the list gives answer name WB-4b's Vary rule holding W's two lines against
	// B's one, and whether that rule also holds the Idempotency-Replayed line.
	wb4b := func(t *testing.T, c identifierWToBObservationCase, name string) (vary, replayed bool) {
		t.Helper()
		rules, errs := identifierWToBObservationRulesFor(c)
		for _, err := range errs {
			t.Errorf("%s: %s", name, err)
		}
		for _, rule := range rules.Answers[name].Answer {
			if check, ok := rule.HeaderChecks["Vary"]; rule.ID == "WB-4b" && ok {
				vary = check(wtobVaryLines, true, wtobVaryMerged, true, &identifierComparisonResult{})
				_, replayed = rule.HeaderChecks["Idempotency-Replayed"]
			}
		}
		return vary, replayed
	}

	c := listCase(r4PreparedClaimListCase(b), w, b)
	for name, prefer := range prefers {
		answer, ok := identifierWToBObservationAnswer(c, name)
		if !ok {
			t.Fatalf("%s: the list finds the answer on only one side", name)
		}
		if r := answer.Request; r.Method != keyed.method || r.Pattern != keyed.pattern || r.IdempotencyKey != key || r.Prefer != (prefer != "") || r.Credential != credSharedAgent {
			t.Errorf("%s reaches the list as %+v, not as the shared agent's keyed claim it was sent as", name, r)
		}
		if vary, replayed := wb4b(t, c, name); !vary || replayed != (name != fresh) {
			t.Errorf("%s: WB-4b vary=%t replayed=%t, want the merged Vary line, with Idempotency-Replayed for a replay only", name, vary, replayed)
		}
	}
	if vary, _ := wb4b(t, c, plain); vary {
		t.Errorf("%s: the unkeyed route's answer must get no keyed Vary rule", plain)
	}

	bare := listCase(r4PreparedClaimListCase(b), r4PreparedWithoutSent(w), r4PreparedWithoutSent(b))
	stateless := listCase(r4ComparisonConfig{}, w, b)
	for name := range prefers {
		if vary, _ := wb4b(t, bare, name); vary {
			t.Errorf("%s kept without its request must get no keyed Vary rule", name)
		}
		if _, replayed := wb4b(t, stateless, name); replayed {
			t.Errorf("%s without the case's replay state must not be taken as a replay", name)
		}
	}
}
