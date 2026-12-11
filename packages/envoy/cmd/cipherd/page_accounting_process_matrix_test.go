//go:build hotreadsprocess && multiprocess

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

type pageAccountingOracle struct {
	keys    []membershipListKey
	visible []wire.PendingEntry
	byID    map[string]wire.PendingEntry
}

func (s *pageAccountingSuite) oracle(t *testing.T, login string, states []string) pageAccountingOracle {
	t.Helper()
	scopes := []string{login, record.AnyoneApprover}
	if login == wiredMember {
		scopes = append(scopes, record.GroupPrefix+wiredGroup)
	}
	predicate, order := `coalesce(stored,false)`, `created_at desc,id desc`
	args := []any{scopes}
	if len(states) > 0 {
		predicate = `state=any($2::text[])and(state<>'expired'or not dismissed)`
		order = `state='expired',` + order
		args = append(args, states)
	}
	rows, err := s.db.Query(t.Context(), membershipAuthoritative+`select id,created_at,coalesce(state='expired',false)from expected where approver=any($1::text[])and `+predicate+` order by `+order, args...)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membershipListKey, error) {
		var k membershipListKey
		err := row.Scan(&k.ID, &k.CreatedAt, &k.Expired)
		k.Expired = len(states) > 0 && k.Expired
		return k, err
	})
	if err != nil {
		t.Fatal(err)
	}
	// The broker refuses an unmarked list over 100 candidates, so the complete list is the
	// in-process PendingForApprover on the same database (completeReader), in the route's entry
	// form. No ?state= is the zero PendingStates, as the route reads it. The JSON round trip gives
	// the decoded form of the HTTP pages that walk compares with reflect.DeepEqual.
	summaries, err := s.complete.PendingForApprover(t.Context(), login, requests.PendingStates{Pending: slices.Contains(states, "pending"), Expired: slices.Contains(states, "expired")})
	if err != nil {
		t.Fatalf("authoritative complete reader failed: %v", err)
	}
	raw, err := json.Marshal(api.PendingEntries(summaries, s.approveURL))
	var complete []wire.PendingEntry
	if err != nil || json.Unmarshal(raw, &complete) != nil {
		t.Fatal("authoritative complete reader failed")
	}
	slices.SortFunc(complete, func(a, b wire.PendingEntry) int {
		if len(states) > 0 && (a.State == "expired") != (b.State == "expired") {
			if a.State == "expired" {
				return 1
			}
			return -1
		}
		if at := b.RequestedAt.Compare(a.RequestedAt); at != 0 {
			return at
		}
		return strings.Compare(b.RecordID, a.RecordID)
	})
	o := pageAccountingOracle{keys: keys, visible: complete, byID: map[string]wire.PendingEntry{}}
	candidates := map[string]bool{}
	for _, key := range keys {
		candidates[key.ID] = true
	}
	for _, row := range complete {
		if !candidates[row.RecordID] {
			t.Fatal("complete visible reader returned a row outside the independent source oracle")
		}
		if _, exists := o.byID[row.RecordID]; exists {
			t.Fatal("duplicate complete-reader identity")
		}
		o.byID[row.RecordID] = row
	}
	s.e.write(t, map[string]any{"kind": "authoritative-list", "scale": s.scale, "physical": s.physical, "approver": login, "states": states, "source_candidates": keys, "complete_visible": complete, "complete_reader": "in-process Machine.PendingForApprover"})
	return o
}
func pageAccountingAfter(a, b membershipListKey) bool {
	if b.ID == "" {
		return true
	}
	if a.Expired != b.Expired {
		return a.Expired
	}
	return a.CreatedAt.Before(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID < b.ID
}
func pageAccountingCursor(login string, states []string, key membershipListKey) string {
	raw, _ := json.Marshal(map[string]any{"v": 1, "approver": login, "pending": slices.Contains(states, "pending"), "expired": slices.Contains(states, "expired"), "key": key})
	return base64.RawURLEncoding.EncodeToString(raw)
}
func (o pageAccountingOracle) derive(key membershipListKey, limit int) (batch []membershipListKey, visible []wire.PendingEntry, next *membershipListKey) {
	for _, candidate := range o.keys {
		if pageAccountingAfter(candidate, key) {
			batch = append(batch, candidate)
			if len(batch) == limit+1 {
				break
			}
		}
	}
	for _, candidate := range batch {
		if row, ok := o.byID[candidate.ID]; ok {
			visible = append(visible, row)
		}
	}
	if len(visible) > limit {
		visible = visible[:limit]
		last := visible[len(visible)-1].RecordID
		for _, k := range batch {
			if k.ID == last {
				copy := k
				next = &copy
				break
			}
		}
	} else if len(batch) == limit+1 {
		copy := batch[len(batch)-1]
		next = &copy
	}
	return
}
func pageAccountingSameKeys(a, b []membershipListKey) bool {
	return slices.EqualFunc(a, b, func(a, b membershipListKey) bool {
		return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) && a.Expired == b.Expired
	})
}
func (s *pageAccountingSuite) walk(t *testing.T, scenario, login string, states []string, limit int) bool {
	t.Helper()
	o := s.oracle(t, login, states)
	if scenario == "hidden_1000_then_one_visible_traversal" && !slices.Equal(states, []string{"expired"}) {
		if len(o.keys) != 1001 || len(o.visible) != 1 || o.keys[len(o.keys)-1].ID != o.visible[0].RecordID {
			s.e.fail(t, "hidden_population", "required row must have exactly 1000 hidden candidates followed by one visible record")
			return false
		}
	}
	if scenario == "terminal_full_100" && !slices.Equal(states, []string{"expired"}) && (len(o.keys) != 100 || len(o.visible) != 100) {
		s.e.fail(t, "terminal_full_population", "required terminal-full row must hold exactly 100 visible records")
		return false
	}
	var key membershipListKey
	var joined []wire.PendingEntry
	var after string
	calls := 0
	total := 0.0
	ok, terminal := true, false
	for calls < len(o.keys)+2 {
		wantBatch, wantRows, wantNext := o.derive(key, limit)
		answer, batch, cost, callOK := s.call(t, scenario, login, states, after, limit)
		calls++
		total += cost
		if !callOK {
			ok = false
			if s.e.label != "head" {
				break
			}
		}
		if !pageAccountingSameKeys(batch.Candidates, wantBatch) {
			s.e.fail(t, "candidate_row_trace", "selected rows differ from independent source candidates")
			ok = false
		}
		if !reflect.DeepEqual(answer.Pending, wantRows) && !(len(answer.Pending) == 0 && len(wantRows) == 0) {
			s.e.fail(t, "traversal_equality", "page payload differs from complete authoritative visibility")
			ok = false
		}
		joined = append(joined, answer.Pending...)
		if answer.NextAfter == nil {
			ok = false
			break
		}
		if wantNext == nil {
			terminal = *answer.NextAfter == ""
			if !terminal {
				s.e.fail(t, "traversal_equality", "short final candidate batch did not terminate")
			}
			break
		}
		if *answer.NextAfter == "" {
			s.e.fail(t, "traversal_equality", "short nonterminal page ended before authoritative visible tail")
			ok = false
			break
		}
		got, err := pageAccountingDecodeCursor(*answer.NextAfter)
		if err != nil || !pageAccountingSameKeys([]membershipListKey{got}, []membershipListKey{*wantNext}) || !pageAccountingAfter(got, key) {
			s.e.fail(t, "traversal_equality", "cursor failed independent exact-boundary/monotonicity check")
			ok = false
			break
		}
		key, after = *wantNext, *answer.NextAfter
	}
	if !terminal || !reflect.DeepEqual(joined, o.visible) && !(len(joined) == 0 && len(o.visible) == 0) {
		s.e.fail(t, "traversal_equality", "joined traversal does not equal authoritative complete list")
		ok = false
	}
	if s.e.label == "head" && scenario == "hidden_1000_then_one_visible_traversal" && !slices.Equal(states, []string{"expired"}) && calls != 10 {
		s.e.fail(t, "hidden_traversal_call_count", fmt.Sprintf("1000 hidden plus one visible took %d calls, want 10", calls))
		ok = false
	}
	s.e.write(t, map[string]any{"kind": "traversal", "scenario": scenario, "scale": s.scale, "physical": s.physical, "approver": login, "states": states, "calls": calls, "traversal_total_blocks": total, "traversal_total_capped": false, "expected_visible": o.visible, "joined": joined, "equal": ok && terminal})
	return ok && terminal
}
func (s *pageAccountingSuite) matrix(t *testing.T) {
	t.Helper()
	answer, batch, _, dispatchOK := s.call(t, "real_dispatch_empty", "empty@example.com", nil, "", 100)
	s.e.require(t, s.scale+"/"+s.physical+"/real_dispatch_empty", dispatchOK && len(batch.Candidates) == 0 && len(answer.Pending) == 0 && answer.NextAfter == nil)
	filters := []struct {
		name   string
		states []string
	}{{"no_state", nil}, {"pending", []string{"pending"}}, {"expired", []string{"expired"}}, {"both", []string{"pending", "expired"}}}
	for _, filter := range filters {
		for _, viewer := range []struct{ scenario, login string }{{"mixed_visibility_invalid_bodies", "alice@example.com"}, {"hidden_1000_then_one_visible_traversal", "hidden-viewer@example.com"}, {"terminal_full_100", "terminal-viewer@example.com"}, {"empty", "empty@example.com"}, {"interleaved_live_before_expired_candidates", "sparse-viewer@example.com"}, {"group", "member@example.com"}} {
			if viewer.scenario == "interleaved_live_before_expired_candidates" && filter.name != "expired" && filter.name != "both" {
				continue
			}
			ok := s.walk(t, viewer.scenario, viewer.login, filter.states, 100)
			s.e.require(t, fmt.Sprintf("%s/%s/%s/%s", s.scale, s.physical, viewer.scenario, filter.name), ok)
		}
		// Limit one exposes a second visible lookahead and a deliberately smaller
		// internal batch even when the ordinary 100-row traversal would hide it.
		o := s.oracle(t, "alice@example.com", filter.states)
		want, visible, next := o.derive(membershipListKey{}, 1)
		answer, batch, _, ok := s.call(t, "one_lookahead", "alice@example.com", filter.states, "", 1)
		if !pageAccountingSameKeys(batch.Candidates, want) || !reflect.DeepEqual(answer.Pending, visible) && !(len(answer.Pending) == 0 && len(visible) == 0) {
			s.e.fail(t, "candidate_row_trace", "one-lookahead row trace changed")
			ok = false
		}
		if next != nil && (answer.NextAfter == nil || *answer.NextAfter == "") {
			s.e.fail(t, "traversal_equality", "lookahead continuation missing")
			ok = false
		}
		s.e.require(t, fmt.Sprintf("%s/%s/one_lookahead/%s", s.scale, s.physical, filter.name), ok)
		if len(o.keys) > 0 {
			after := pageAccountingCursor("alice@example.com", filter.states, o.keys[len(o.keys)-1])
			answer, batch, _, ok := s.call(t, "empty_continuation", "alice@example.com", filter.states, after, 100)
			if len(batch.Candidates) != 0 || len(answer.Pending) != 0 || answer.NextAfter == nil || *answer.NextAfter != "" {
				s.e.fail(t, "traversal_equality", "empty continuation did not terminate without loading")
				ok = false
			}
			s.e.require(t, fmt.Sprintf("%s/%s/empty_continuation/%s", s.scale, s.physical, filter.name), ok)
		}
	}
	// Keep the dedicated 1000+1 and 100-row lists exact while also measuring the
	// shared queue. At the post-vacuum stage, vacuum after this source write too.
	membershipSQL(t, s.db, `update requests set state='pending',decided_at=null,pending_expires_at=now()+interval '12 hours'where record_id=any($1::text[])`, s.anyoneIDs)
	if s.physical == "post_vacuum" {
		s.vacuum(t)
	}
	for _, filter := range filters {
		for _, viewer := range []string{"queue-viewer@example.com", "restricted-viewer@example.com"} {
			ok := s.walk(t, "anyone_queue", viewer, filter.states, 100)
			s.e.require(t, fmt.Sprintf("%s/%s/anyone_queue/%s/%s", s.scale, s.physical, viewer, filter.name), ok)
		}
	}
	membershipSQL(t, s.db, `update requests set state='cancelled',decided_at=now()where record_id=any($1::text[])`, s.anyoneIDs)
}
func (s *pageAccountingSuite) controlPage(t *testing.T) {
	if s.e.label == "empty_cursor_on_short_page" {
		s.walk(t, "hidden_1000_then_one_visible_traversal", "hidden-viewer@example.com", nil, 100)
		return
	}
	states := []string{"expired"}
	if s.e.label == "second_visible_lookahead" {
		states = []string{"pending"}
	}
	_, _, _, _ = s.call(t, "control/"+s.e.label, "alice@example.com", states, "", 3)
}

func (s *pageAccountingSuite) membershipReference(t *testing.T) {
	t.Helper()
	path := os.Getenv("PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF")
	if path == "" {
		if s.e.smoke {
			s.e.write(t, map[string]any{"kind": "membership_migrate_ref", "value": nil, "required_for_full": true})
			return
		}
		t.Fatal("PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF must name same-head M4 evidence.jsonl")
	}
	info, statErr := os.Stat(path)
	if !filepath.IsAbs(path) || statErr != nil || !info.Mode().IsRegular() {
		t.Fatal("membership_migrate_ref must name an absolute regular evidence file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	identity, summary := false, false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row struct {
			Kind, Row, Verdict string
			Manifest           membershipInputs `json:"manifest"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			t.Fatal("malformed membership_migrate_ref")
		}
		if row.Kind == "identity" {
			identity = row.Manifest.Candidate == s.e.manifest.Candidate && row.Manifest.Parent == s.e.manifest.Parent && row.Manifest.Label == "head"
		}
		if row.Row == "summary" {
			summary = row.Verdict == "PASS"
		}
	}
	s.e.require(t, "membership_migrate_ref", identity && summary)
	s.e.write(t, map[string]any{"kind": "membership_migrate_ref", "path": path, "sha256": pendingDigest(t, path), "same_head": identity, "M4_pass": summary, "scope": "old/new writers during concurrent backfill and rollback; initialized-reader activation and valid concurrent indexes; no unit substitute"})
}
