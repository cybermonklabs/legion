//go:build e2e

package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        famWCreatedFamily,
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         famWCreatedRun,
	})
}

const (
	famWCreatedFamily = "keyed/w-created-replays"
	// famWCreatedProject holds the fixtures of the 204, array and refusal states. Each issue the
	// object state writes is the one issue of a project of its own, so its two kept answers differ
	// only by what each write generated: a second issue of one project has another number and rank.
	famWCreatedProject        = "WCRP"
	famWCreatedObjectProjectW = "WCRW"
	famWCreatedObjectProjectB = "WCRB"
	famWCreatedArchRepo       = "acme/wcr-arch"
	// famWCreatedBroadTopic matches the subscriber subject of every issue and is no one issue's own,
	// so W refuses to remove a session that follows it from one issue: 409 NOT_REMOVABLE.
	famWCreatedBroadTopic = "notifications.dispatch.>"
	// famWCreatedStoredSource names where a value the two writes of a state stored differently binds
	// from: each key's own stored answer, which that key's replay answers.
	famWCreatedStoredSource = "the key's stored answer"
)

// famWCreatedPreference is how a replay is sent: without the recipients preference, or with it.
type famWCreatedPreference struct{ name, value string }

var famWCreatedPreferences = []famWCreatedPreference{{"no-prefer", ""}, {"prefer", wbRecipientPreference}}

// famWCreatedKeyTables are the keyed layer's own tables: what a replay does to its key's row is for
// the comparison to judge by the list, not for the fixture.
var famWCreatedKeyTables = map[string]bool{"request_keys": true, "request_key_steps": true, "message_send_request_keys": true}

// famWCreatedState is one kept-answer state of a W-created key. W sends its write twice, under the
// keys <name>-w and <name>-b (key), each copy to the path seed made for it, and must answer status
// and code with a body that opens with opens, 0 for none. The W phase fills the rest: each key's
// stored answer, the values the two stored differently (famWCreatedStoredPairs) and W's replay of
// the -w key by preference name.
type famWCreatedState struct {
	name, method, pattern, body string
	status                      int
	code                        string
	opens                       byte
	extraTables                 []string
	seed                        func(t *testing.T, w *identifierRoleStack) [2]string

	paths    [2]string
	stored   [2][]byte
	ids      map[string][2]string
	times    map[string][2]time.Time
	wReplays map[string]identifierObservedAnswer
	seeded   bool
}

func (s *famWCreatedState) key(side int) string { return s.name + [2]string{"-w", "-b"}[side] }

func (s *famWCreatedState) request(side int, prefer string) identifierBuiltRequest {
	req := identifierBuiltRequest{Method: s.method, Path: s.paths[side], Body: s.body, Credential: credPersonalPerson, IdempotencyKey: s.key(side)}
	if prefer != "" {
		req.Headers = http.Header{"Prefer": {prefer}}
	}
	return req
}

// answered is nil where ans is the answer W must give the state's write.
func (s *famWCreatedState) answered(ans httpAnswer) error {
	if ans.status != s.status || ans.code() != s.code {
		return fmt.Errorf("answered %d %q, want %d %q", ans.status, ans.code(), s.status, s.code)
	}
	body := bytes.TrimSpace(ans.body)
	switch {
	case s.opens == 0 && len(body) != 0:
		return fmt.Errorf("answered a body of %d bytes, want none", len(ans.body))
	case s.opens != 0 && (len(body) == 0 || body[0] != s.opens):
		return fmt.Errorf("answered a body of %d bytes, want one that opens with %q", len(ans.body), rune(s.opens))
	}
	return nil
}

// famWCreatedStates are the four states: a 204 and a bare array, which WB-4d judges, and a kept
// refusal and a kept object, the two halves of the zero-difference legacy boundary, which no entry
// lets differ.
func famWCreatedStates() []*famWCreatedState {
	sameTwice := func(path string) [2]string { return [2]string{path, path} }
	return []*famWCreatedState{{
		name: "legacy-204", method: http.MethodDelete, pattern: "/api/v2/asks/{id}/followers/{session_id}",
		status: http.StatusNoContent, extraTables: []string{"ask_followers"},
		// Each key removes a follower of its own, so neither removal finds its follower gone already.
		seed: func(t *testing.T, w *identifierRoleStack) (paths [2]string) {
			issue, _ := fieldRowCreateIssue(t, w, famWCreatedProject, "W-created follower owner")
			ask := fieldRowCreateAsk(t, w, issue, "Which follower stays?")
			for side, session := range [2]string{"wcr-follower-w", "wcr-follower-b"} {
				famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+session, nil, http.StatusNoContent)
				paths[side] = "/api/v2/asks/" + ask + "/followers/" + session
			}
			return paths
		},
	}, {
		name: "legacy-array", method: http.MethodPost, pattern: "/api/v1/projects/{key}/architecture-sources/sync",
		status: http.StatusOK, opens: '[', extraTables: []string{"architecture_sources"},
		// The stack runs without the GitHub App, so each sync records the one source's failure and
		// answers its row: the two kept arrays differ by the time each failure was recorded.
		seed: func(t *testing.T, w *identifierRoleStack) [2]string {
			recoverySeedArchSource(t, w.Pool, famWCreatedProject, famWCreatedArchRepo)
			return sameTwice("/api/v1/projects/" + famWCreatedProject + "/architecture-sources/sync")
		},
	}, {
		name: "legacy-refusal-kept", method: http.MethodDelete, pattern: "/api/v2/issues/{key}/subscribers/{session_id}",
		status: http.StatusConflict, code: "NOT_REMOVABLE", opens: '{',
		// The interest record is the one a listener keeps for a session following the broad topic,
		// which W's removal reads; the refusal W keeps names that topic, which holds no lone CR.
		seed: func(t *testing.T, w *identifierRoleStack) [2]string {
			issue, _ := fieldRowCreateIssue(t, w, famWCreatedProject, "W-created subscription owner")
			const session = "wcr-broad-subscriber"
			r4NativePutKVJSON(t, w.Probes.NATSJetStream, "envoy_interests", session, map[string]any{
				"session_id": session,
				"machine_id": "wcr-machine",
				"dir":        "/work/wcr",
				"topics":     []string{famWCreatedBroadTopic},
				"updated_at": time.Now().UnixMilli(),
			})
			return sameTwice("/api/v2/issues/" + issue + "/subscribers/" + session)
		},
	}, {
		// A bearer caller's issue patch names its session actor; W refuses one that names none
		// (400 ACTOR_KIND).
		name: "legacy-object-kept", method: http.MethodPatch, pattern: "/api/v1/issues/{key}",
		body: `{"actor":{"kind":"session","id":"` + idRefSharedAgentSess + `"},"priority":1}`, status: http.StatusOK, opens: '{',
		seed: func(t *testing.T, w *identifierRoleStack) (paths [2]string) {
			for side, project := range [2]string{famWCreatedObjectProjectW, famWCreatedObjectProjectB} {
				famKeyedCreateProject(t, w, project)
				issue, _ := fieldRowCreateIssue(t, w, project, "W-created kept object")
				paths[side] = "/api/v1/issues/" + issue
			}
			return paths
		},
	}}
}

// famWCreatedRun moves one database from W to B with W-created keys on it. W writes each state
// twice and replays the -w key, once without the preference and once with it, then stops; B
// migrates the database and replays the -b key the same two ways. Each W replay is compared with
// B's of the same state and preference as a repeat of a key W created, so each pair is two
// replays of two copies of one kept answer.
func famWCreatedRun(t *testing.T, h *identifierRefusalsHarness) {
	db := storetest.Empty(t)
	w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role+"-w-created", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db})
	defer w.stop(t)
	famKeyedCreateProject(t, w, famWCreatedProject)
	states := famWCreatedStates()
	seeded := 0
	for _, s := range states {
		t.Run(s.name+"/w-seed", func(t *testing.T) {
			identifierMemCase(t)
			identifierInventoryNoWToB(t, "W writes the state's two keys and replays the -w key; the state's preference cases compare those replays with B's")
			famWCreatedSeed(t, h, w, s)
		})
		if s.seeded {
			seeded++
		}
	}
	if seeded == 0 {
		t.Fatal("W seeded no state, so no W/B pair can be compared")
	}
	w.quiesce(t, "W before B migrates its database")
	w.stop(t)

	b := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-w-created", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db, inventoryPhase: "migration"})
	defer b.stop(t)
	tokens := famWCreatedTokenRows(t, b)
	for _, s := range states {
		if !s.seeded {
			continue
		}
		for _, pref := range famWCreatedPreferences {
			t.Run(s.name+"/"+pref.name, func(t *testing.T) {
				identifierMemCase(t)
				caseID := famWCreatedFamily + "/" + s.name + "/" + pref.name
				identifierInventoryLabel(t, caseID)
				famWCreatedCompare(t, h, caseID, s, pref, famWCreatedReplay(t, h, b, s, 1, pref), tokens)
			})
		}
	}
}

// famWCreatedSeed makes s's fixtures on W, writes both copies of s's write and replays the -w key
// under each preference.
func famWCreatedSeed(t *testing.T, h *identifierRefusalsHarness, w *identifierRoleStack, s *famWCreatedState) {
	t.Helper()
	s.paths = s.seed(t, w)
	for side := range s.stored {
		s.stored[side] = famWCreatedWrite(t, h, w, s, side)
	}
	ids, times, err := famWCreatedStoredPairs(s.stored[0], s.stored[1])
	if err != nil {
		t.Fatalf("%s: the two writes kept answers that differ by more than what each generated: %v", s.name, err)
	}
	s.ids, s.times = ids, times
	s.wReplays = map[string]identifierObservedAnswer{}
	for _, pref := range famWCreatedPreferences {
		s.wReplays[pref.name] = famWCreatedReplay(t, h, w, s, 0, pref)
	}
	s.seeded = true
}

// famWCreatedWrite sends side's copy of s's write to W, requires W's answer and the row W's keyed
// layer kept for it, and answers that row's stored response.
func famWCreatedWrite(t *testing.T, h *identifierRefusalsHarness, w *identifierRoleStack, s *famWCreatedState, side int) []byte {
	t.Helper()
	req := s.request(side, "")
	req.UserAgent = h.nextUserAgent("wcr-write-" + req.IdempotencyKey)
	ans, _, _ := w.sendBuilt(t, req)
	if err := s.answered(ans); err != nil {
		t.Fatalf("W %s %s under key %s %v", req.Method, req.Path, req.IdempotencyKey, err)
	}
	var status int
	var stored []byte
	if err := w.Pool.QueryRow(context.Background(), `SELECT coalesce(status, 0), response FROM request_keys WHERE idempotency_key = $1`, req.IdempotencyKey).Scan(&status, &stored); err != nil {
		t.Fatalf("W kept no row for key %s: %v", req.IdempotencyKey, err)
	}
	if status != ans.status {
		t.Fatalf("W's row for key %s holds status %d, want the %d it answered", req.IdempotencyKey, status, ans.status)
	}
	return stored
}

// famWCreatedReplay sends side's key of s again on stack, in a capture window of its own, and
// answers the observation the comparison takes. Whatever the list permits, a replay carries
// Idempotency-Replayed and writes no domain row, so a key the replaying build did not find fails
// here as the fixture's and never as a list result.
func famWCreatedReplay(t *testing.T, h *identifierRefusalsHarness, stack *identifierRoleStack, s *famWCreatedState, side int, pref famWCreatedPreference) identifierObservedAnswer {
	t.Helper()
	req := s.request(side, pref.value)
	req.ExtraTables = s.extraTables
	req.UserAgent = h.nextUserAgent("wcr-replay-" + req.IdempotencyKey + "-" + pref.name)
	req.inventoryEffects = &identifierRequestEffectDelta{}
	ans, _, win, _, clocks := stack.sendBuiltWitnessed(t, req)
	label := fmt.Sprintf("%s replay of key %s (%s)", stack.Role, req.IdempotencyKey, pref.name)
	if got := ans.header.Get(contracts.IdempotencyReplayedHeader); got != "?1" {
		t.Errorf("%s answered %d with %s %q, want ?1", label, ans.status, contracts.IdempotencyReplayedHeader, got)
	}
	if effects := req.inventoryEffects; !identifierRequestEffectsObserved(effects) {
		t.Errorf("%s: its capture window read no effects, so a domain write cannot be ruled out", label)
	} else if wrote := famWCreatedDomainWrites(effects); len(wrote) > 0 {
		t.Errorf("%s wrote domain rows: %s", label, strings.Join(wrote, ", "))
	}
	return identifierObservedAnswer{
		Method: req.Method, Status: ans.status, Header: ans.header, Body: ans.body, Window: win,
		BuildCommit: stack.Health.Commit, BuiltCommit: stack.Input.DispatchCommit, Clocks: clocks,
		Sent: stack.sentRequest(req, s.pattern), RequestEffects: req.inventoryEffects,
	}
}

// famWCreatedDomainWrites names each row effects changed outside the keyed layer's tables and the
// tables a request's own credential stamps.
func famWCreatedDomainWrites(effects *identifierRequestEffectDelta) []string {
	var wrote []string
	for _, table := range slices.Sorted(maps.Keys(effects.Tables)) {
		if famWCreatedKeyTables[table] || identifierOwnRequestTables[table] {
			continue
		}
		for _, row := range effects.Tables[table] {
			wrote = append(wrote, table+"["+row.Key+"]")
		}
	}
	return wrote
}

// famWCreatedStoredPairs is each value at which the two kept answers w and b of one state differ,
// by path: an RFC 3339 time under times, any other string under ids. Both are W's answers to one
// write in one state, so such a value is one the write generated, and each key's replay must
// answer its own. Any other difference fails as the fixture's.
func famWCreatedStoredPairs(w, b []byte) (map[string][2]string, map[string][2]time.Time, error) {
	ids, times := map[string][2]string{}, map[string][2]time.Time{}
	if len(w) == 0 && len(b) == 0 {
		return ids, times, nil
	}
	l, err := decodeStrictJSON(w)
	if err != nil {
		return nil, nil, fmt.Errorf("the -w key's kept answer: %w", err)
	}
	r, err := decodeStrictJSON(b)
	if err != nil {
		return nil, nil, fmt.Errorf("the -b key's kept answer: %w", err)
	}
	var walk func(path string, l, r any) error
	walk = func(path string, l, r any) error {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok || len(lv) != len(rv) {
				return fmt.Errorf("%s: the kept answers differ in shape", path)
			}
			for _, member := range slices.Sorted(maps.Keys(lv)) {
				rm, ok := rv[member]
				if !ok {
					return fmt.Errorf("%s: only the -w key's kept answer holds %q", path, member)
				}
				if err := walk(path+"."+member, lv[member], rm); err != nil {
					return err
				}
			}
			return nil
		case []any:
			rv, ok := r.([]any)
			if !ok || len(lv) != len(rv) {
				return fmt.Errorf("%s: the kept answers differ in shape", path)
			}
			for i := range lv {
				if err := walk(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i]); err != nil {
					return err
				}
			}
			return nil
		}
		if jsonEqualExact(l, r) {
			return nil
		}
		ls, lok := l.(string)
		rs, rok := r.(string)
		if !lok || !rok {
			return fmt.Errorf("%s: the kept answers hold a %T and a %T that differ, which no write generates", path, l, r)
		}
		lt, lErr := time.Parse(time.RFC3339Nano, ls)
		rt, rErr := time.Parse(time.RFC3339Nano, rs)
		if lErr == nil && rErr == nil {
			times[path] = [2]time.Time{lt, rt}
		} else {
			ids[path] = [2]string{ls, rs}
		}
		return nil
	}
	return ids, times, walk("$", l, r)
}

// famWCreatedBindings is what a W/B pair of s binds by: the two keys, the fixture tokens each stack
// minted, and each value the two writes of s kept differently, bound only to the value each side's
// own key kept.
func famWCreatedBindings(s *famWCreatedState, tokens [2]map[string][]identifierFixtureTokenRow) (*identifierIDBinder, map[string]string, map[string]identifierTimestampBinding, error) {
	binder := newIdentifierIDBinder()
	if err := binder.BindPair(s.key(0), s.key(1), "request_keys.idempotency_key"); err != nil {
		return nil, nil, nil, err
	}
	idPaths := map[string]string{}
	for _, path := range slices.Sorted(maps.Keys(s.ids)) {
		source := famWCreatedStoredSource + " " + path
		if err := binder.BindPair(s.ids[path][0], s.ids[path][1], source); err != nil {
			return nil, nil, nil, err
		}
		idPaths[path] = source
	}
	times := map[string]identifierTimestampBinding{}
	for path, at := range s.times {
		times[path] = identifierTimestampBinding{SourceColumn: famWCreatedStoredSource + " " + path, LeftExpected: at[0], RightExpected: at[1], Preexisting: true}
	}
	identifierBindFixtureTokens(tokens[0], tokens[1], binder)
	return binder, idPaths, times, nil
}

// famWCreatedTokenRows is each fixture token on the family's one database, W's row of each name
// apart from B's: each stack's sign-in minted its own on start (signInAndMintTokens), W's first.
// A name that does not hold exactly those two rows binds nothing, and neither does a read that
// fails (identifierBindFixtureTokens).
func famWCreatedTokenRows(t *testing.T, b *identifierRoleStack) [2]map[string][]identifierFixtureTokenRow {
	t.Helper()
	out := [2]map[string][]identifierFixtureTokenRow{{}, {}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := b.Pool.Query(ctx, `
		SELECT token_table, name, id FROM (
			SELECT 'agent_tokens' AS token_table, name, id::text AS id, created_at FROM agent_tokens WHERE owner = $1 AND name = ANY($2)
			UNION ALL
			SELECT 'agent_read_tokens', name, id::text, created_at FROM agent_read_tokens WHERE owner = $1 AND name = ANY($2)
		) tokens ORDER BY created_at, id`, idRefPersonEmail, identifierFixtureTokenNames)
	if err != nil {
		t.Logf("W-to-B fixture tokens stay unbound: read them: %v", err)
		return out
	}
	defer rows.Close()
	held := map[string][]identifierFixtureTokenRow{}
	for rows.Next() {
		var table, name, id string
		if err := rows.Scan(&table, &name, &id); err != nil {
			t.Logf("W-to-B fixture tokens stay unbound: read them: %v", err)
			return out
		}
		held[name] = append(held[name], identifierFixtureTokenRow{Table: table, ID: id})
	}
	if err := rows.Err(); err != nil {
		t.Logf("W-to-B fixture tokens stay unbound: read them: %v", err)
		return out
	}
	for name, minted := range held {
		if len(minted) == 2 {
			out[0][name], out[1][name] = minted[:1], minted[1:]
		}
	}
	return out
}

// famWCreatedCompare compares W's replay of s's -w key with bObs, B's replay of its -b key under
// pref, as a repeat of a key W created, through the registry. The comparison records itself in the
// difference inventory, and outside a collect run each difference fails the case.
func famWCreatedCompare(t *testing.T, h *identifierRefusalsHarness, caseID string, s *famWCreatedState, pref famWCreatedPreference, bObs identifierObservedAnswer, tokens [2]map[string][]identifierFixtureTokenRow) {
	t.Helper()
	binder, idPaths, times, err := famWCreatedBindings(s, tokens)
	if err != nil {
		t.Fatalf("%s: %v", caseID, err)
	}
	request := identifierWToBRequestOf(bObs.Sent)
	request.ProvedSession = r4CredentialSession(credPersonalPerson)
	request.Replay, request.KeyOrigin = wtobReplayWCreated, wtobReplayWCreated
	wObs := s.wReplays[pref.name]
	res := compareIdentifierAnswers(wObs, bObs, identifierRefusalBuildWToBConfig(wObs, bObs, identifierRefusalBuildWToB{
		Mode: compareWToB, Binder: binder, IDPaths: idPaths, TimestampPaths: times,
		WToB:    &identifierWToBCase{CaseID: caseID, Request: request},
		Effects: h.effectConfig(t, s.request(1, pref.value)),
	}))
	if failure := identifierWarningComparisonFailure(res, identifierInventoryEnabled()); failure != "" {
		t.Errorf("%s %s", caseID, failure)
	}
}

// TestIdentifierWCreatedReplayBindsEachKeysOwnKeptValues holds what a W/B pair of W-created replays
// binds by: each value the state's two writes kept differently binds only to the value the
// replaying side's own key kept, every other byte compares as it stands, a difference between the
// two kept answers that no write generates fails as the fixture's, and only a row outside the keyed
// layer's tables and the credential's own stamps is a replay's domain write.
func TestIdentifierWCreatedReplayBindsEachKeysOwnKeptValues(t *testing.T) {
	t.Parallel()
	const (
		wDoc = "0195d1a0-0000-7000-8000-00000000c001"
		bDoc = "0195d1a0-0000-7000-8000-00000000c002"
		wAt  = "2026-12-17T10:00:00.123456Z"
		bAt  = "2026-12-17T10:00:05.654321Z"
	)
	kept := func(project, doc, at string, priority int) []byte {
		return fmt.Appendf(nil, `{"key":"%s-1","project":"%s","priority":%d,"primary_artifact_id":"%s","created_at":"%s","updated_at":"%s"}`+"\n",
			project, project, priority, doc, at, at)
	}
	s := &famWCreatedState{name: "legacy-object-kept", stored: [2][]byte{kept("WCRW", wDoc, wAt, 1), kept("WCRB", bDoc, bAt, 1)}}
	ids, times, err := famWCreatedStoredPairs(s.stored[0], s.stored[1])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(ids)), []string{"$.key", "$.primary_artifact_id", "$.project"}; !slices.Equal(got, want) {
		t.Fatalf("generated ids at %v, want %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(times)), []string{"$.created_at", "$.updated_at"}; !slices.Equal(got, want) {
		t.Fatalf("generated times at %v, want %v", got, want)
	}
	s.ids, s.times = ids, times
	replay := func(side int, body []byte) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPatch, Status: http.StatusOK, Body: body, Header: http.Header{
			"Content-Type":         {"application/json"},
			"Idempotency-Key":      {s.key(side)},
			"Idempotency-Replayed": {"?1"},
			"Link":                 {"</api/v2/issues/" + [2]string{"WCRW-1", "WCRB-1"}[side] + `>; rel="successor-version"`},
		}}
	}
	compare := func(t *testing.T, bBody []byte) identifierComparisonResult {
		t.Helper()
		binder, idPaths, timePaths, err := famWCreatedBindings(s, [2]map[string][]identifierFixtureTokenRow{})
		if err != nil {
			t.Fatal(err)
		}
		return compareIdentifierAnswersUnrecorded(replay(0, s.stored[0]), replay(1, bBody), identifierComparisonConfig{
			Mode: compareWToB, IDBinder: binder, IDPaths: idPaths, TimestampPaths: timePaths,
		})
	}

	t.Run("each-side's-own-kept-values-bind", func(t *testing.T) {
		if res := compare(t, s.stored[1]); !res.Equal {
			t.Fatalf("each replay answering its own key's kept values must pass: %v", res.Differences)
		}
	})
	for name, body := range map[string][]byte{
		"a-time-the-other-key-kept":                kept("WCRB", bDoc, wAt, 1),
		"an-issue-the-other-key-kept":              kept("WCRW", bDoc, bAt, 1),
		"a-document-neither-key-kept":              kept("WCRB", "0195d1a0-0000-7000-8000-00000000c003", bAt, 1),
		"a-change-of-a-value-both-keys-kept-alike": kept("WCRB", bDoc, bAt, 2),
		"the-other-key's-whole-answer":             s.stored[0],
		"no-answer-where-the-key-kept-one":         nil,
	} {
		t.Run(name+"-fails", func(t *testing.T) {
			if res := compare(t, body); res.Equal {
				t.Fatal("a replay that answers other than its own key's kept answer must fail")
			}
		})
	}

	t.Run("a-difference-no-write-generates-is-the-fixture's", func(t *testing.T) {
		for name, b := range map[string][]byte{
			"a number":                kept("WCRB", bDoc, bAt, 2),
			"a member only one holds": []byte(`{"key":"WCRB-1"}` + "\n"),
			"no kept answer":          nil,
		} {
			if _, _, err := famWCreatedStoredPairs(s.stored[0], b); err == nil {
				t.Errorf("kept answers that differ by %s must fail as the fixture's", name)
			}
		}
		if ids, times, err := famWCreatedStoredPairs(nil, nil); err != nil || len(ids) != 0 || len(times) != 0 {
			t.Errorf("two kept 204s must bind nothing: ids=%v times=%v err=%v", ids, times, err)
		}
	})

	t.Run("only-a-row-outside-the-keyed-layer-and-the-credential's-stamps-is-a-domain-write", func(t *testing.T) {
		effects := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{
			"agent_tokens":  {{Key: "id=tok-w"}},
			"request_keys":  {{Key: "login=ada@example.test,idempotency_key=legacy-204-w"}},
			"ask_followers": {},
		}}
		if wrote := famWCreatedDomainWrites(effects); len(wrote) != 0 {
			t.Fatalf("a token's use and the key's own row are no domain write: %v", wrote)
		}
		effects.Tables["ask_followers"] = []r4TableRow{{Key: "ask_id=a-1,session_id=wcr-follower-w"}}
		if wrote, want := famWCreatedDomainWrites(effects), []string{"ask_followers[ask_id=a-1,session_id=wcr-follower-w]"}; !slices.Equal(wrote, want) {
			t.Fatalf("domain writes %v, want %v", wrote, want)
		}
	})
}
