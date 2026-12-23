//go:build !race

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns holds the priorities read to one answer
// across the fill of the fields priority_members stores (store.FillPriorityMembersFields), as a
// deployment meets it when this release rolls out over rows its triggers wrote before the fields.
// On the corpus of production's counts, both its fills done, it reads each form with no project and
// with the largest project named, over the stored fields (priorityReadQuery, prioritySummaryQuery).
// Then it writes the fields of about half the rows null, as a row stored before 20261206010100
// holds them, and sets the fill's record back to its start. A new server reads that record not
// done, sends the reads over the fields from issues (priorityReadIssuesQuery,
// prioritySummaryIssuesQuery), which main sends, and answers the same bytes. The fill then runs, and
// the server reads every form again and again while it runs: each answer is the same bytes. Once
// the fill records itself done, no row's fields differ from its issue's, and within
// fillRecordReread the server sends the reads over the stored fields again, which answer the
// same bytes.
//
// Negative control: a read that takes the fields from priority_members before their fill is done
// (priorityMembersFieldsFilled answering true) counts the rows whose fields are null in no status,
// and the first read after the fields are nulled fails the comparison.
// If this test fails because it is brittle, delete it.
func TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns(t *testing.T) {
	t.Parallel()
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.hold(t)
	ctx := context.Background()
	reads := fieldsFillReads(t, corpus.database)

	filled := newFieldsFillReader(t, corpus.database)
	requirePriorityMembersRead(t, filled.server, true, true, "the filled corpus")
	want := map[string][]byte{}
	for _, r := range reads {
		want[r.target] = filled.read(t, r.target, fieldsFillText(r.summary, true))
	}

	if _, err := corpus.database.Pool.Exec(ctx, `
		update priority_members set project_key = null, status = null, closed_at = null, claimed = null,
			last_seq = null, last_event_at = null, last_event_at_seq = null
		where hashtext(issue_key) % 2 = 0`); err != nil {
		t.Fatalf("write half the rows' fields null: %v", err)
	}
	resetFieldsFill(t, corpus.database)
	nulled := fieldsDiffering(t, corpus.database)
	t.Logf("%d rows of priority_members hold fields that are not their issue's before the fill", nulled)
	if nulled == 0 {
		t.Fatal("no row's fields differ from its issue's before the fill, so the fill has nothing to write")
	}

	filling := newFieldsFillReader(t, corpus.database)
	requirePriorityMembersRead(t, filling.server, true, false, "the corpus with its fields' record set back")
	for _, r := range reads {
		if got := filling.read(t, r.target, fieldsFillText(r.summary, false)); !bytes.Equal(got, want[r.target]) {
			t.Errorf("GET %s over the fields from issues, before the fill, answers %d bytes, want the stored fields' %d byte for byte: %s",
				r.target, len(got), len(want[r.target]), firstJSONDifference(got, want[r.target]))
		}
	}

	fillDone := make(chan error, 1)
	go func() {
		_, err := corpus.database.FillPriorityMembersFields(ctx)
		fillDone <- err
	}()
	during := 0
	for running := true; running; {
		select {
		case err := <-fillDone:
			if err != nil {
				t.Fatalf("FillPriorityMembersFields: %v", err)
			}
			running = false
			continue
		default:
		}
		for _, r := range reads {
			if got := filling.read(t, r.target, ""); !bytes.Equal(got, want[r.target]) {
				t.Fatalf("GET %s while the fill runs answers %d bytes, want %d byte for byte: %s",
					r.target, len(got), len(want[r.target]), firstJSONDifference(got, want[r.target]))
			}
			during++
		}
	}
	t.Logf("the server answered %d reads the same while the fill ran", during)
	if during == 0 {
		t.Fatal("no read was answered while the fill ran, so the test shows nothing of the answer during it")
	}
	if left := fieldsDiffering(t, corpus.database); left != 0 {
		t.Fatalf("after the fill, %d rows of priority_members hold fields that are not their issue's, want 0", left)
	}

	testwait.Until(t, "the server to read the fill of the fields done and send the reads over the stored fields", func() (struct{}, bool) {
		_, sent := filling.sent(t, reads[0].target)
		return struct{}{}, sent == priorityReadQuery
	})
	for _, r := range reads {
		if got := filling.read(t, r.target, fieldsFillText(r.summary, true)); !bytes.Equal(got, want[r.target]) {
			t.Errorf("GET %s over the stored fields after the fill answers %d bytes, want %d byte for byte: %s",
				r.target, len(got), len(want[r.target]), firstJSONDifference(got, want[r.target]))
		}
	}
}

// TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill holds the read over
// the stored fields to the walk's answer once the fill of the fields has run over a row of an issue
// that is gone, as a deployment holds the rows of an issue deleted before 20261206010101 created
// the trigger that deletes a deleted issue's rows. On the corpus of production's counts, both its
// fills done, it sets the membership fill's record back to not done, so a new server walks the
// issues (priorityReadWalkQuery, prioritySummaryWalkQuery), reads each form with no project and with
// the largest project named, and sets the record done again. It then writes a row of a live
// priority for an issue key no issue holds, with its fields null, as such a row holds them, and sets
// the fill of the fields back to its start. The fill (store.FillPriorityMembersFields) runs and
// leaves no row of an issue that is gone, and a new server, which reads both fills done, answers
// every read over the stored fields with the walk's bytes.
//
// Negative control: the fill without its last statement leaves the row, which the read over the
// stored fields counts under no status, and the read with no project named fails the comparison.
func TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill(t *testing.T) {
	t.Parallel()
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.hold(t)
	ctx := context.Background()
	reads := fieldsFillReads(t, corpus.database)
	setMembershipDone := func(done bool) {
		t.Helper()
		if _, err := corpus.database.Pool.Exec(ctx, `update priority_members_fill set done = $1`, done); err != nil {
			t.Fatalf("set the membership fill's record done = %t: %v", done, err)
		}
	}

	setMembershipDone(false)
	walking := newFieldsFillReader(t, corpus.database)
	requirePriorityMembersRead(t, walking.server, false, false, "the corpus with the membership's record set back")
	want := map[string][]byte{}
	for _, r := range reads {
		want[r.target] = walking.read(t, r.target, "")
	}
	setMembershipDone(true)

	if _, err := corpus.database.Pool.Exec(ctx, `
		insert into priority_members (priority_id, issue_key, own, inherited)
		select m.priority_id, 'GONE-1', true, false
		from priority_members m
		join priority_nodes n on n.kind = 'priority' and n.id = m.priority_id and n.state = 'live'
		group by m.priority_id
		order by count(*) desc, m.priority_id
		limit 1`); err != nil {
		t.Fatalf("write a row of an issue that is gone: %v", err)
	}
	resetFieldsFill(t, corpus.database)
	if _, err := corpus.database.FillPriorityMembersFields(ctx); err != nil {
		t.Fatalf("FillPriorityMembersFields: %v", err)
	}
	var gone int
	if err := corpus.database.Pool.QueryRow(ctx, `
		select count(*) from priority_members m where not exists (select from issues i where i.key = m.issue_key)`).Scan(&gone); err != nil {
		t.Fatalf("count the rows of issues that are gone: %v", err)
	}
	if gone != 0 {
		t.Errorf("%d rows of priority_members are of issues that are gone after the fill of the fields, want 0", gone)
	}

	stored := newFieldsFillReader(t, corpus.database)
	requirePriorityMembersRead(t, stored.server, true, true, "the corpus after the fill of the fields")
	for _, r := range reads {
		if got := stored.read(t, r.target, fieldsFillText(r.summary, true)); !bytes.Equal(got, want[r.target]) {
			t.Errorf("GET %s over the stored fields after the fill answers %d bytes, want the walk's %d byte for byte: %s",
				r.target, len(got), len(want[r.target]), firstJSONDifference(got, want[r.target]))
		}
	}
}

// fieldsFillRead is one read the tests of the fill of the fields send: target, a form of the
// priorities read, and whether that form is the summary.
type fieldsFillRead struct {
	target  string
	summary bool
}

// fieldsFillReads is every form of the priorities read (prioritiesReadForms) with no project named
// and with the largest project of database named.
func fieldsFillReads(t *testing.T, database *store.Store) []fieldsFillRead {
	t.Helper()
	largest := readCorpusLargestProjects(t, database, 1)
	reads := []fieldsFillRead{}
	for _, form := range prioritiesReadForms {
		for _, projects := range [][]string{{}, largest} {
			reads = append(reads, fieldsFillRead{form.target(projects), form.summary})
		}
	}
	return reads
}

// resetFieldsFill sets the record of the fill of the fields (priority_members_fields_fill) back to
// its start: no cursor, not done, never completed, and a migration_xid of 0, so the next
// store.FillPriorityMembersFields waits for no transaction before its first batch.
func resetFieldsFill(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update priority_members_fields_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("set the fill of the fields back to its start: %v", err)
	}
}

// fieldsFillReader is a server over a store, with the trace that sees what a counted request sends.
type fieldsFillReader struct {
	handler http.Handler
	trace   *speedTrace
	server  *server
}

func newFieldsFillReader(t *testing.T, database *store.Store) fieldsFillReader {
	t.Helper()
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	return fieldsFillReader{handler: handler, trace: trace, server: served}
}

// sent reads target as a counted request, holds it to 200 OK, and answers its body and the text of
// the statement that reads the work, the last statement it sent.
func (r fieldsFillReader) sent(t *testing.T, target string) ([]byte, string) {
	t.Helper()
	r.trace.take()
	response := listRead(t, r.handler, target, listReadOptions{counted: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	statements, _ := r.trace.take()
	if len(statements) == 0 {
		t.Fatalf("read %s: the trace saw no statement", target)
	}
	return response.Body.Bytes(), statements[len(statements)-1].sql
}

// read is sent, held to sending text where text is not empty.
func (r fieldsFillReader) read(t *testing.T, target, text string) []byte {
	t.Helper()
	body, sent := r.sent(t, target)
	if text != "" && sent != text {
		t.Fatalf("read %s sent a statement other than the one it must send while the fill of the fields reads as it does:\n%.400s", target, sent)
	}
	return body
}

// fieldsFillText is the statement readPriorities sends for a form over the stored membership: over
// the stored fields where stored is set, over the fields from issues where it is not.
func fieldsFillText(summary, stored bool) string {
	switch {
	case summary && stored:
		return prioritySummaryQuery
	case summary:
		return prioritySummaryIssuesQuery
	case stored:
		return priorityReadQuery
	default:
		return priorityReadIssuesQuery
	}
}

// priorityMembersFieldsDifferingCount counts the rows of priority_members whose seven stored values
// are not their issue's. The corpus's census (readCorpusCensusQuery) splices it into its one
// statement, and fieldsDiffering sends it alone.
const priorityMembersFieldsDifferingCount = `select count(*) from priority_members m join issues i on i.key = m.issue_key
        where (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq)
              is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null,
                                i.last_seq, i.last_event_at, i.last_event_at_seq)`

// fieldsDiffering is how many rows of priority_members store fields that are not their issue's.
func fieldsDiffering(t *testing.T, database *store.Store) int {
	t.Helper()
	var differing int
	if err := database.Pool.QueryRow(context.Background(), priorityMembersFieldsDifferingCount).Scan(&differing); err != nil {
		t.Fatalf("count the rows whose fields differ: %v", err)
	}
	return differing
}

// firstJSONDifference locates the first differing JSON value, sorting object keys for stable output.
func firstJSONDifference(got, want []byte) string {
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		return fmt.Sprintf("the answer is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return fmt.Sprintf("the expected answer is not JSON: %v", err)
	}
	path, at, wanted := jsonDifference("$", a, b)
	if path == "" {
		return "the two answers hold the same values in other bytes"
	}
	describe := func(value any) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%.200s", encoded)
	}
	return fmt.Sprintf("%s (the server answers %s, want %s)", path, describe(at), describe(wanted))
}

func jsonDifference(path string, a, b any) (string, any, any) {
	switch wanted := b.(type) {
	case map[string]any:
		got, isObject := a.(map[string]any)
		if !isObject {
			return path, a, b
		}
		keys := make([]string, 0, len(wanted)+len(got))
		for key := range wanted {
			keys = append(keys, key)
		}
		for key := range got {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if differs, at, want := jsonDifference(path+"."+key, got[key], wanted[key]); differs != "" {
				return differs, at, want
			}
		}
	case []any:
		got, isList := a.([]any)
		if !isList {
			return path, a, b
		}
		for index := range min(len(got), len(wanted)) {
			if differs, at, want := jsonDifference(fmt.Sprintf("%s[%d]", path, index), got[index], wanted[index]); differs != "" {
				return differs, at, want
			}
		}
		if len(got) != len(wanted) {
			return fmt.Sprintf("%s[%d]", path, min(len(got), len(wanted))), len(got), len(wanted)
		}
	default:
		if !reflect.DeepEqual(a, b) {
			return path, a, b
		}
	}
	return "", nil, nil
}
