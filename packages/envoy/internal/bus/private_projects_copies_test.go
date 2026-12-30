package bus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheListsCopiesAreCurrentOnlyWhereTheirLeaderNamesEachOne(t *testing.T) {
	t.Parallel()
	const (
		three  = `"config":{"num_replicas":3}`
		leads  = `"leader":"n1","leader_since":"2026-12-28T03:00:00.000000007Z"`
		second = `{"name":"n2","current":true,"active":200000000}`
		third  = `{"name":"n3","current":true,"active":200000000}`
	)
	leader := StreamLeader{Name: "n1", Since: time.Date(2026, 12, 28, 3, 0, 0, 7, time.UTC)}
	for _, tc := range []struct {
		name, reply string
		leader      StreamLeader
		behind      string
		refused     bool
	}{
		{name: "every copy current", leader: leader,
			reply: `{` + three + `,"cluster":{` + leads + `,"replicas":[` + second + `,` + third + `]}}`},
		{name: "a copy that a new leader has not heard from, active for 0", leader: leader, behind: "n3 not current, lag 0",
			reply: `{` + three + `,"cluster":{` + leads + `,"replicas":[` + second + `,{"name":"n3","current":false,"active":0}]}}`},
		{name: "a copy that the leader does not name", leader: leader, behind: "2 copies of 3",
			reply: `{` + three + `,"cluster":{` + leads + `,"replicas":[` + second + `]}}`},
		{name: "a leader that takes no write yet", behind: "n1 leads the stream and takes no write yet",
			reply: `{` + three + `,"cluster":{"leader":"n1","replicas":[` + second + `,` + third + `]}}`},
		{name: "a single server without copies", leader: StreamLeader{Name: "n1"},
			reply: `{"config":{"num_replicas":1},"cluster":{"leader":"n1"}}`},
		{name: "a server that does not lead", refused: true,
			reply: `{` + three + `,"cluster":{"leader":"n2","replicas":[` + second + `,` + third + `]}}`},
		{name: "no leader", refused: true,
			reply: `{` + three + `,"cluster":{"replicas":[` + second + `,` + third + `]}}`},
		{name: "an error", refused: true,
			reply: `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copies, err := readPrivateProjectsCopies([]byte(tc.reply))
			if (err != nil) != tc.refused {
				t.Fatalf("the reply read as %+v, %v; want it refused %t", copies, err, tc.refused)
			}
			if copies.Leader.Name != tc.leader.Name || !copies.Leader.Since.Equal(tc.leader.Since) || copies.Behind != tc.behind {
				t.Fatalf("the reply read as %+v; want leader %+v and behind %q", copies, tc.leader, tc.behind)
			}
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheCountsReadsOfADeletedListWriteTheirAPIErrorLines(t *testing.T) {
	uri, kv := leaderReadBucket(t, PrivateProjectsBucket)
	js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	if err := js.DeleteKeyValue(PrivateProjectsBucket); err != nil {
		t.Fatalf("delete the list: %v", err)
	}
	projects := &PrivateProjects{client: kv.owner, kv: kv}
	for _, row := range []struct {
		caller string
		read   func(context.Context) error
	}{
		{"PrivateProjects.Confirm", func(ctx context.Context) error {
			_, err := projects.Confirm(ctx, "ONE", "store", StoredPrivateProject{})
			return err
		}},
		{"PrivateProjects.Copies", func(ctx context.Context) error {
			_, err := projects.Copies(ctx)
			return err
		}},
	} {
		t.Run(row.caller, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
			if err := row.read(testwait.Context(t)); err == nil {
				t.Fatal("the read of a deleted list answered no error")
			}
			want := []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: row.caller, Code: 10059}}
			if got := lines.APIErrors(t); !slices.Equal(got, want) {
				t.Fatalf("the read wrote the API error lines %+v, want %+v", got, want)
			}
		})
	}
}
