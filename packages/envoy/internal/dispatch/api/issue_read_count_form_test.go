package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// issueCountStatement is whether statement is the count of an issue's own backlinks
// (refs.QueueBacklinkCounts of kind issue): a count statement whose refs arm reads the edges into
// an issue, as the count of every project or, for a reader that is not the server's own, as the
// count of the edges the reader's projects do not hide (refs' backlinkTarget.grouped). An open
// ask's count is the same statement over asks, which names 'ask' there instead.
func issueCountStatement(statement string) bool {
	const count = "select to_id, count(*)::int from ("
	const filtered = "with edges as materialized ("
	return (strings.HasPrefix(statement, count) || (strings.HasPrefix(statement, filtered) &&
		strings.Contains(statement, "select edge.to_id, sum(edge.n)::int from edges edge"))) &&
		strings.Contains(statement, "where r.to_kind = 'issue' and r.to_id")
}

// A caller that shows no backlink count reads an issue with ?referenced_by_count=none: the read
// sends no statement that counts the issue's backlinks, answers referenced_by_count null, and
// answers every other member byte for byte as the read with no form does, the open asks' own
// counts among them. The read with no form is the control: it sends the count statement and
// answers the count, which the fixture's citing issue makes more than zero, so the check of the
// statements would see one sent.
// The settings the batches executed also catch a trailing setting that no later plan can expose.
func TestTheIssueReadForNoCountSendsNoCountStatement(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	handler, _, _ := newTestServer(t, options)
	fixture := buildFullIssueRead(t, handler)
	path := "/api/v1/issues/" + fixture.key

	counted := countedGet(t, handler, path)
	_, countedStatements := counter.takeBatched()
	countedLocal, countedSet := counter.takeSettings()
	uncounted := countedGet(t, handler, path+"?referenced_by_count=none")
	_, uncountedStatements := counter.takeBatched()
	uncountedLocal, uncountedSet := counter.takeSettings()
	if counted.Code != http.StatusOK || uncounted.Code != http.StatusOK {
		t.Fatalf("read the issue: status %d with no form and %d with none: %s %s",
			counted.Code, uncounted.Code, counted.Body.String(), uncounted.Body.String())
	}
	t.Logf("settings executed: counted=%d (SET %d) no-count=%d (SET %d)", countedLocal, countedSet, uncountedLocal, uncountedSet)
	if countedLocal != 2 || countedSet != 0 || uncountedLocal != 0 || uncountedSet != 0 {
		t.Errorf("the counted read ran %d queued local settings and %d SETs, and the no-count read %d and %d; want 2 and 0, then 0 and 0",
			countedLocal, countedSet, uncountedLocal, uncountedSet)
	}
	if !slices.ContainsFunc(countedStatements, issueCountStatement) {
		t.Fatalf("the read with no form sent no count of the issue's backlinks, so this check cannot see one: %v",
			issueReadStatementNames(countedStatements))
	}
	if slices.ContainsFunc(uncountedStatements, issueCountStatement) {
		t.Errorf("the read with referenced_by_count=none sent a count of the issue's backlinks: %v",
			issueReadStatementNames(uncountedStatements))
	}

	withCount := decodeBody[map[string]json.RawMessage](t, counted)
	withoutCount := decodeBody[map[string]json.RawMessage](t, uncounted)
	var count int
	if err := json.Unmarshal(withCount["referenced_by_count"], &count); err != nil || count == 0 {
		t.Fatalf("the read with no form answers referenced_by_count %s (%v); want the count, more than zero",
			withCount["referenced_by_count"], err)
	}
	if got := string(withoutCount["referenced_by_count"]); got != "null" {
		t.Errorf("the read with referenced_by_count=none answers referenced_by_count %s; want null", got)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(withCount)), slices.Sorted(maps.Keys(withoutCount))) {
		t.Errorf("the two reads answer the members %v and %v; want the same members",
			slices.Sorted(maps.Keys(withCount)), slices.Sorted(maps.Keys(withoutCount)))
	}
	for member, value := range withCount {
		if member != "referenced_by_count" && !bytes.Equal(value, withoutCount[member]) {
			t.Errorf("%s is %s with no form and %s with referenced_by_count=none", member, value, withoutCount[member])
		}
	}
	if !bytes.Contains(withCount["open_asks"], []byte(`"referenced_by_count"`)) {
		t.Errorf("the fixture's open asks carry no count of their own, so the reads cannot show it is kept: %s", withCount["open_asks"])
	}
}

// A value of referenced_by_count other than none, an empty one and the key given twice are each
// refused 400 INVALID_QUERY, so a caller that misspells the form learns it rather than paying for
// a count it meant to leave out.
func TestTheIssueReadRefusesAnyCountFormButNone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	key := createTestIssue(t, handler, "CORE", "Counted")
	for _, query := range []string{
		"referenced_by_count=",
		"referenced_by_count=live",
		"referenced_by_count=None",
		"referenced_by_count=none&referenced_by_count=none",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"?"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
			t.Errorf("GET ?%s answered %d %s; want 400 INVALID_QUERY", query, response.Code, response.Body.String())
		}
	}
}
