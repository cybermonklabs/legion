package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

type afterFirstList struct {
	base  http.RoundTripper
	then  func()
	lists int
}

func (a *afterFirstList) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := a.base.RoundTrip(r)
	if err == nil && r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues" {
		if a.lists++; a.lists == 1 {
			a.then()
		}
	}
	return response, err
}

func TestTheDaemonsIssueListKeepsAnIssueThatMovesToAnEarlierPage(t *testing.T) {
	t.Parallel()
	const copies = 254
	ctx := context.Background()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	conn, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatalf("seed: connect to the scratch Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	first := createScratchDispatchIssue(t, d.base)
	if _, err := conn.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select project_key || '-' || (number + copy), project_key, number + copy, 'Read page ' || copy || ' of the parts list',
		       status, created_by, rank || lpad(copy::text, 4, '0')
		  from issues, generate_series(1, $2::int) copy
		 where key = $1`, first, copies); err != nil {
		t.Fatalf("seed: write %d issues after %s: %v", copies, first, err)
	}
	order := func() (keys []string) {
		t.Helper()
		rows, err := conn.Query(ctx, `select key from issues where project_key = 'LEGION' order by status, rank, created_at, key`)
		if err != nil {
			t.Fatalf("read the order of the issues: %v", err)
		}
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the order of the issues: %v", err)
		}
		return keys
	}
	before := order()
	if len(before) != copies+1 || before[0] != first {
		t.Fatalf("seed: %d issues, %q the first; want %d and %s", len(before), before[0], copies+1, first)
	}
	last := before[len(before)-1]

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	watched := &afterFirstList{base: transport, then: func() {
		dispatchCall(t, d.base, http.MethodPatch, "/api/v2/issues/"+last, map[string]any{"rank": map[string]string{"before": first}}, nil)
	}}
	client := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, watched))
	issues, err := client.ListIssues(ctx, "LEGION", nil)
	if err != nil {
		t.Fatalf("read %d issues: %v", len(before), err)
	}
	if after := order(); after[0] != last {
		t.Fatalf("%s is the first issue after the first page; want %s, which moved", after[0], last)
	}
	if watched.lists < 2 {
		t.Fatalf("the daemon read %d page; want more than one", watched.lists)
	}
	times := map[string]int{}
	for _, issue := range issues {
		times[issue.Key]++
	}
	for _, key := range before {
		if times[key] != 1 {
			t.Errorf("the list holds %s %d times; want once", key, times[key])
		}
	}
	if len(issues) != len(before) {
		t.Errorf("the list holds %d issues; want %d", len(issues), len(before))
	}
}
