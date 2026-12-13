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
	for _, kind := range []string{"issue-claimed", "contended", "unreachable-listener"} {
		for _, source := range []string{"live", "origin-fallback"} {
			registerR4Case(r4Case{
				Name: "claim-title/" + kind + "/" + source, PRow: "P16", DRows: []string{"D25", "D38"},
				Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedClaimTitle(t, h, kind, source) },
			})
		}
	}
	registerR4Case(r4Case{
		Name: "claim-title/historical-replay", PRow: "P16", DRows: []string{"D25"},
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

type r4PreparedClaimShot struct {
	status    int
	code      string
	errorText string
	claim     json.RawMessage
}

func r4PreparedClaimShotOf(t *testing.T, ans httpAnswer) r4PreparedClaimShot {
	t.Helper()
	var body struct {
		Code  string          `json:"code"`
		Error string          `json:"error"`
		Claim json.RawMessage `json:"claim"`
	}
	if err := json.Unmarshal(ans.body, &body); err != nil {
		t.Fatalf("decode claim refusal status=%d: %v", ans.status, err)
	}
	return r4PreparedClaimShot{status: ans.status, code: body.Code, errorText: body.Error, claim: body.Claim}
}

// r4PreparedContendedHook moves the issue's claim between two holders on every registry read
// Dispatch makes, so each attempt of the claim cycle judges a holder the row no longer shows and
// the cycle ends CLAIM_CONTENDED on the real route.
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
			`update issues set claimed_by = $1::jsonb, claimed_at = now() where key = $2`, r4PreparedJSON(t, actor), key); err != nil {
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

func r4PreparedClaimVariants() []r4PreparedClaimVariant {
	return []r4PreparedClaimVariant{
		{name: "lone-cr", title: "R4CLTITLEA\rR4CLTITLEB", holderID: "r4p-claim-holder-a", prepared: true},
		{name: "ordinary", title: "R4CLPLAIN title", holderID: "r4p-claim-holder-b"},
		{name: "lf", title: "R4CLLF\ntitle", holderID: "r4p-claim-holder-c"},
		{name: "crlf", title: "R4CLCRLF\r\ntitle", holderID: "r4p-claim-holder-d"},
		{name: "mixed", title: "R4CLMIX\r\r\ntitle", holderID: "r4p-claim-holder-e", prepared: true},
		{name: "literal", title: `R4CLLIT\rtitle`, holderID: "r4p-claim-holder-f"},
		{name: "holder-id", title: "R4CLIDTITLE", holderID: "R4CLHOLDERA\rR4CLHOLDERB", idWords: true},
	}
}

func r4PreparedClaimTitle(t *testing.T, h *identifierRefusalsHarness, kind, source string) {
	roles := r4PreparedRolesOf(h)
	type key struct{ variant, route string }

	run := func(role r4PreparedRole) map[key]r4PreparedClaimShot {
		stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: kind != "unreachable-listener", Label: "claim-" + kind + "-" + source})
		defer stack.stop(t)
		out := map[key]r4PreparedClaimShot{}
		for _, variant := range r4PreparedClaimVariants() {
			if variant.idWords && (kind == "issue-claimed" || source == "live") {
				continue
			}
			issueKey := r4PreparedCreateIssue(t, stack, "R4 claim title "+variant.name)
			claimant := "r4p-claim-claimant-" + variant.name
			originTitle := ""
			if source == "origin-fallback" {
				originTitle = variant.title
			}
			if kind != "unreachable-listener" && !variant.idWords {
				liveTitle := variant.title
				if source == "origin-fallback" {
					liveTitle = ""
				}
				r4PreparedRegister(t, stack, variant.holderID, map[string]any{"title": liveTitle})
			}
			r4PreparedSetClaim(t, stack, issueKey, r4PreparedClaimActor(variant.holderID, originTitle))
			var release func()
			if kind == "contended" {
				// A contended answer names the row's holder without a listener read, so only an
				// origin title reaches it: the live branch carries one as today's writers store it,
				// with no lone CR, and the fallback branch a legacy one stored before the first stage.
				moverTitle := r4PreparedLineFeeds(variant.title)
				if source == "origin-fallback" {
					moverTitle = variant.title
				}
				// Each read moves the claim off the holder the attempt just judged (sameHolder
				// compares actors), so the first mover is not the seeded holder.
				movers := []map[string]any{
					r4PreparedClaimActor(variant.holderID+"-moved", moverTitle),
					r4PreparedClaimActor(variant.holderID, moverTitle),
				}
				release = r4PreparedContendedHook(t, stack, issueKey, movers)
			}
			for _, route := range r4PreparedClaimRoutes(issueKey) {
				header := http.Header{}
				idemKey := ""
				if route.keyed {
					idemKey = fmt.Sprintf("r4p-claim-%s-%s-%s-%s", kind, source, variant.name, route.name)
					header.Set("Idempotency-Key", idemKey)
				}
				body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": claimant}})
				ans := stack.call(t, credSharedAgent, route.method, route.path, body, header)
				shot := r4PreparedClaimShotOf(t, ans)
				wantStatus, wantCode := http.StatusConflict, "ISSUE_CLAIMED"
				switch kind {
				case "contended":
					wantCode = "CLAIM_CONTENDED"
				case "unreachable-listener":
					wantStatus, wantCode = http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"
				}
				if shot.status != wantStatus || shot.code != wantCode {
					t.Fatalf("%s %s %s %s: status=%d code=%s, want %d %s", role.Name, kind, variant.name, route.name, shot.status, shot.code, wantStatus, wantCode)
				}
				// The stack starts no listener, and an unset ENVOY_URL defaults to this machine's
				// (cmd/dispatch boot_config_features.go), so deps.Envoy is never nil in a process and
				// the 503 is fetchHolderLiveness's ErrUnavailable branch (issue_claim.go): the envoy
				// client's own error for its read of the holder's registry record.
				if kind == "unreachable-listener" && !strings.HasPrefix(shot.errorText, r4PreparedUnreachableListenerPrefix) {
					t.Fatalf("%s unreachable-listener %s %s: the 503 is not fetchHolderLiveness's unreachable-listener answer (%s)", role.Name, variant.name, route.name, r4PreparedShape(shot.errorText))
				}
				if len(shot.claim) > 0 && kind != "contended" {
					var stored string
					if err := stack.Pool.QueryRow(context.Background(), `select claimed_by::text from issues where key = $1`, issueKey).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					var claim struct {
						Actor json.RawMessage `json:"actor"`
					}
					if err := json.Unmarshal(shot.claim, &claim); err != nil {
						t.Fatal(err)
					}
					var gotActor, storedActor any
					_ = json.Unmarshal(claim.Actor, &gotActor)
					_ = json.Unmarshal([]byte(stored), &storedActor)
					if r4PreparedJSON(t, gotActor) != r4PreparedJSON(t, storedActor) {
						t.Errorf("%s %s %s: claim member is not the stored claim (digest %s vs %s)", role.Name, variant.name, route.name,
							r4PreparedDigest(r4PreparedJSON(t, gotActor)), r4PreparedDigest(r4PreparedJSON(t, storedActor)))
					}
				}
				if route.keyed && wantStatus < 500 {
					before := r4PreparedKeySnapshot(t, stack, idemKey)
					for _, prefer := range []string{"", r4NativePreferRecip} {
						replayHeader := http.Header{"Idempotency-Key": {idemKey}}
						if prefer != "" {
							replayHeader.Set("Prefer", prefer)
						}
						replay := r4PreparedClaimShotOf(t, stack.call(t, credSharedAgent, route.method, route.path, body, replayHeader))
						if replay.status != shot.status || replay.code != shot.code || replay.errorText != shot.errorText {
							t.Errorf("%s %s %s: keyed replay differs from first answer (prefer=%q)", role.Name, variant.name, route.name, prefer)
						}
					}
					if after := r4PreparedKeySnapshot(t, stack, idemKey); after != before {
						t.Errorf("%s %s %s: replay rewrote the stored request-key row", role.Name, variant.name, route.name)
					}
				}
				out[key{variant.name, route.name}] = shot
				r4PreparedEvidence(t, []string{"D25"}, fmt.Sprintf("role=%s kind=%s source=%s variant=%s route=%s", role.Name, kind, source, variant.name, route.name), r4PreparedShape(shot.errorText))
			}
			if release != nil {
				release()
			}
		}
		return out
	}

	if roles.Warning != nil {
		run(*roles.Warning)
	}
	var base map[key]r4PreparedClaimShot
	if roles.Base != nil {
		base = run(*roles.Base)
	}
	head := run(roles.Head)
	for k, got := range head {
		var variant r4PreparedClaimVariant
		for _, v := range r4PreparedClaimVariants() {
			if v.name == k.variant {
				variant = v
			}
		}
		label := fmt.Sprintf("claim-title/%s/%s/%s/%s", kind, source, k.variant, k.route)
		if variant.idWords {
			if r4PreparedHoldsLoneCR(got.errorText) || strings.Contains(got.errorText, "R4CLHOLDERA") ||
				(!strings.Contains(got.errorText, r4PreparedLoneCRWords) && !strings.Contains(got.errorText, url.PathEscape(r4PreparedLoneCRWords))) {
				t.Errorf("%s: lone-CR holder ID must render as whole-identifier words (%s)", label, r4PreparedShape(got.errorText))
			}
			if base != nil {
				r4PreparedRequireHolderIDWords(t, label, kind, base[k], got)
			}
			continue
		}
		if base == nil {
			if r4PreparedHoldsLoneCR(got.errorText) {
				t.Errorf("%s: newly formatted claim text holds a lone CR", label)
			}
			continue
		}
		want := base[k]
		// Only these callers format a holder title from a source that can hold a lone CR: the
		// unreachable-listener 503 formats the client's error alone (issue_claim.go,
		// fetchHolderLiveness's ErrUnavailable branch), and a contended answer formats the row's
		// origin title only (issue_claim.go:822), which the live fixture stores as today's writers
		// do, with no lone CR.
		titleReaches := kind == "issue-claimed" || (kind == "contended" && source == "origin-fallback")
		if variant.prepared && titleReaches {
			r4PreparedRequirePrepared(t, label, want.errorText, got.errorText)
		} else {
			r4PreparedRequireSame(t, label, want.errorText, got.errorText)
		}
	}
}

// r4PreparedRequireHolderIDWords holds a lone-CR holder ID's answer against B's: every byte but
// the holder-ID slot is B's. A contended answer names the holder through claimHolder, so H's is
// B's with the claim's stored actor id written as the whole-identifier words. The
// unreachable-listener answer names it in the client's GET target, path-escaped, whose protected
// rendering the target owner chooses, so only the bytes on either side of that slot are B's.
func r4PreparedRequireHolderIDWords(t *testing.T, label, kind string, base, got r4PreparedClaimShot) {
	t.Helper()
	if got.status != base.status || got.code != base.code {
		t.Errorf("%s: status or code differs from B's", label)
	}
	if kind == "unreachable-listener" {
		var holderID string
		for _, v := range r4PreparedClaimVariants() {
			if v.idWords {
				holderID = v.holderID
			}
		}
		slot := strings.Index(base.errorText, url.PathEscape(holderID))
		if slot < 0 {
			t.Fatalf("%s: B's GET target does not carry the escaped holder ID (%s)", label, r4PreparedShape(base.errorText))
		}
		head, tail := base.errorText[:slot], base.errorText[slot+len(url.PathEscape(holderID)):]
		if !strings.HasPrefix(got.errorText, head) || !strings.HasSuffix(got.errorText, tail) {
			t.Errorf("%s: H changed bytes outside the holder-ID slot (%s vs %s)", label, r4PreparedShape(got.errorText), r4PreparedShape(base.errorText))
		}
		return
	}
	var claim struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(base.claim, &claim); err != nil || claim.Actor.ID == "" {
		t.Fatalf("%s: B's answer names no claim actor: %v", label, err)
	}
	want := strings.Replace(base.errorText, claim.Actor.ID, r4PreparedLoneCRWords, 1)
	if want == base.errorText {
		t.Fatalf("%s: B's text does not name the stored holder ID (%s)", label, r4PreparedShape(base.errorText))
	}
	if got.errorText != want {
		t.Errorf("%s: H is not B with the holder-ID slot written as the whole-identifier words (%s vs %s)", label, r4PreparedShape(got.errorText), r4PreparedShape(want))
	}
}

// r4PreparedClaimHistoricalReplay stores CLAIM_CONTENDED answers on W and on B, each naming a
// lone-CR holder ID and a lone-CR origin title, and replays them on H against the same database
// under both Prefer settings: only the holder-ID slot changes, to the whole-identifier words.
func r4PreparedClaimHistoricalReplay(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	if roles.Base == nil || roles.Warning == nil {
		t.Fatal("historical claim replay needs W and B producers (complete mode)")
	}
	for _, producer := range []r4PreparedRole{*roles.Warning, *roles.Base} {
		t.Run(producer.Name, func(t *testing.T) {
			stack := r4PreparedStart(t, h, producer, r4PreparedStackOptions{Listener: true, Label: "claim-history"})
			issueKey := r4PreparedCreateIssue(t, stack, "R4 historical claim")
			const holderID, title = "R4HCLHOLDERA\rR4HCLHOLDERB", "R4HCLTITLEA\rR4HCLTITLEB"
			r4PreparedSetClaim(t, stack, issueKey, r4PreparedClaimActor(holderID, title))
			release := r4PreparedContendedHook(t, stack, issueKey, []map[string]any{
				r4PreparedClaimActor(holderID+"2", title),
				r4PreparedClaimActor(holderID, title),
			})
			route := r4PreparedClaimRoutes(issueKey)[1]
			idemKey := "r4p-claim-history-" + producer.Name
			body := r4PreparedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "r4p-claim-history-claimant"}})
			stored := r4PreparedClaimShotOf(t, stack.call(t, credSharedAgent, route.method, route.path, body, http.Header{"Idempotency-Key": {idemKey}}))
			release()
			if stored.code != "CLAIM_CONTENDED" || !r4PreparedHoldsLoneCR(stored.errorText) {
				t.Fatalf("%s did not store a CLAIM_CONTENDED naming the lone-CR holder (code=%s %s)", producer.Name, stored.code, r4PreparedShape(stored.errorText))
			}
			rowBefore := r4PreparedKeySnapshot(t, stack, idemKey)
			stack.Process.Terminate(t)
			stack.Process.WaitExit(t, "stop producer "+producer.Name)
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: stack, Label: "claim-history-on-" + producer.Name})
			for _, prefer := range []string{"", r4NativePreferRecip} {
				header := http.Header{"Idempotency-Key": {idemKey}}
				if prefer != "" {
					header.Set("Prefer", prefer)
				}
				replay := r4PreparedClaimShotOf(t, head.call(t, credSharedAgent, route.method, route.path, body, header))
				if replay.status != stored.status || replay.code != stored.code || string(replay.claim) != string(stored.claim) {
					t.Errorf("%s replay on H changed status/code/claim (prefer=%q)", producer.Name, prefer)
				}
				if strings.Contains(replay.errorText, "R4HCLHOLDERA") || !strings.Contains(replay.errorText, r4PreparedLoneCRWords) {
					t.Errorf("%s replay on H shows the stored lone-CR holder ID (prefer=%q, %s)", producer.Name, prefer, r4PreparedShape(replay.errorText))
				}
				if !strings.Contains(replay.errorText, title) {
					t.Errorf("%s replay on H rewrote the historical title (prefer=%q)", producer.Name, prefer)
				}
			}
			if rowAfter := r4PreparedKeySnapshot(t, head, idemKey); rowAfter != rowBefore {
				t.Errorf("%s stored request-key row changed on H replay", producer.Name)
			}
		})
	}
}
