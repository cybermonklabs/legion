package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mayBeMade = "The store can be made now."

func TestTheCommandSaysThatAStoreCanBeMadeOnlyAfterTheWait(t *testing.T) {
	t.Parallel()
	const never = time.Hour
	for _, row := range []struct {
		name     string
		args     []string
		refused  string
		leftOut  []string
		anew     bool
		from     time.Time
		stop     time.Duration
		code     int
		took     time.Duration
		out, err []string
	}{
		{name: "a loss", args: []string{"--store-lost"}, stop: never, took: 30 * time.Second,
			out: []string{"group.small: written: ", "group.rest: written: ", mayBeMade}},
		{name: "a stop during the wait", args: []string{"--leases-lost"}, stop: 29 * time.Second, code: 1, took: 29 * time.Second,
			out: []string{"group.small: written: ", "group.rest: written: "}, err: []string{"The loss is noted. Do not make the store before 2000-01-01T00:00:31Z."}},
		{name: "a group that is refused", args: []string{"--leases-lost"}, refused: bus.RoleGroupSmall, stop: never, code: 1,
			out: []string{"group.rest: written: "}, err: []string{"group.small: ", "a spoiled record", "Do not make the store yet"}},
		{name: "a side", args: []string{"--group", "rest", "--side", "service"}, stop: never, out: []string{"group.rest: written: "}},
		{name: "a side, and void copies without room", args: []string{"--group", "rest", "--side", "listener"}, leftOut: []string{"id-1", "id-2"}, stop: never,
			out: []string{"group.rest: written: ", "no room for 2 void copies", ": id-1 id-2\n"}},
		{name: "a list after a loss, and a place that is left", args: []string{"--group", "small", "--side", "listener", "--roles", "ACME.reviewer"}, anew: true, from: time.Date(2000, 1, 2, 3, 4, 5, 1, time.UTC), stop: never,
			out: []string{"group.small: written: ", "can lose mail that nobody read. From 2000-01-02T03:04:06Z on another list does no harm, and a wrong one cannot be put right before that.\n"}},
		{name: "a list after a loss, and no place", args: []string{"--group", "small", "--side", "listener", "--roles", "ACME.reviewer"}, anew: true, stop: never,
			out: []string{"group.small: written: ", "can lose mail that nobody read.\n"}},
		{name: "a side that is refused", args: []string{"--group", "rest", "--side", "service"}, refused: bus.RoleGroupRest, stop: never, code: 1, err: []string{"group.rest: "}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asked, err := readGroupChange(row.args, nil)
				require.NoError(t, err)
				time.Sleep(time.Millisecond)
				ctx, cancel := context.WithTimeout(t.Context(), row.stop)
				defer cancel()
				began := time.Now()
				var out, errs bytes.Buffer
				code := asked.apply(ctx, func(_ context.Context, key string) (rolestore.GroupWrite, error) {
					if key == row.refused {
						return rolestore.GroupWrite{}, errors.New("a spoiled record")
					}
					return rolestore.GroupWrite{Record: roles.Group{Side: roles.GroupListener, LeasesLostAt: asked.change.LeasesLostAt, Number: 7}, LeftOut: row.leftOut, ListUncompared: row.anew, OtherListFrom: row.from}, nil
				}, &out, &errs)
				require.Equal(t, row.code, code, errs.String())
				require.Equal(t, row.took, time.Since(began))
				for _, want := range row.out {
					require.Contains(t, out.String(), want)
				}
				for _, want := range row.err {
					require.Contains(t, errs.String(), want)
				}
				require.Equal(t, row.code == 0 && row.took > 0, strings.Contains(out.String(), mayBeMade), out.String())
			})
		})
	}
}

func TestTheCommandRefusesAChangeThatItCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ args, want string }{
		{"", "say what changes"},
		{"--group small", "say what changes"},
		{"--group all --store-lost", "small, rest or both"},
		{"--side service", "--side and --number need --group"},
		{"--group both --side moving", "listener or service"},
		{"--group both --roles ACME.reviewer", "--roles needs --group small"},
		{"--roles ACME.reviewer", "--roles needs --group small"},
		{"--store-lost now", `unexpected argument "now"`},
		{"--number 7", "--side and --number need --group"},
		{"--group rest --number 0", "--number is above 0"},
		{"--group rest --side service --number 0", "--number is above 0"},
		{"--store-lost", "NATS_URLS is required"},
	} {
		var out, errs bytes.Buffer
		require.Equal(t, 2, run(t.Context(), append([]string{changeGroup}, strings.Fields(row.args)...), nil, &out, &errs), row.args)
		require.Contains(t, errs.String(), row.want, row.args)
	}
	var out, errs bytes.Buffer
	require.Zero(t, run(t.Context(), []string{changeGroup, "--help"}, nil, &out, &errs))
	for _, want := range []string{"-leases-lost", "-store-lost", "-side listener", "waits 30s"} {
		require.Contains(t, out.String(), want)
	}
}

type stopsAt struct {
	bytes.Buffer
	text string
	stop func()
}

func (w *stopsAt) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.Contains(w.String(), w.text) {
		w.stop()
	}
	return n, err
}

func TestTheCommandChangesTheRecordsOnThreeServers(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	rolestoretest.Provision(t, cluster, conn)
	began := time.Now().Truncate(time.Millisecond)
	rolestoretest.Serve(t, conn, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, roles.Group{Side: roles.GroupListener})
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a token"), 0o600))
	environ := []string{"NATS_URLS=" + cluster.URL(), "NATS_SERVICE_TOKEN_FILE=" + token}

	ctx, stop := context.WithCancel(testwait.Context(t))
	out, errs := &stopsAt{text: "Waiting until", stop: stop}, &bytes.Buffer{}
	require.Equal(t, 1, run(ctx, []string{changeGroup, "--leases-lost"}, environ, out, errs), out.String()+errs.String())
	require.Contains(t, errs.String(), "Stopped during the wait. The loss is noted.")
	small, rest := storedGroup(t, conn, bus.RoleGroupSmall), storedGroup(t, conn, bus.RoleGroupRest)
	for _, record := range []roles.Group{small, rest} {
		require.False(t, record.LeasesLostAt.Before(began), "%+v", record)
		require.True(t, record.RestoredAt.IsZero(), "%+v", record)
		require.GreaterOrEqual(t, record.Number, uint64(began.Unix()))
	}

	out, errs = &stopsAt{text: "Waiting until", stop: stop}, &bytes.Buffer{}
	require.Zero(t, run(testwait.Context(t), []string{changeGroup, "--group", "small", "--roles", "ACME.tester,ACME.planner"}, environ, out, errs), errs.String())
	small.Roles = []string{"ACME.tester", "ACME.planner"}
	small.Number++
	changed := storedGroup(t, conn, bus.RoleGroupSmall)
	small.Number = max(small.Number, changed.Number)
	require.Equal(t, small, changed)
	require.Equal(t, rest, storedGroup(t, conn, bus.RoleGroupRest))

	errs.Reset()
	require.Equal(t, 1, run(testwait.Context(t), []string{changeGroup, "--group", "small", "--side", "service"}, environ, out, errs))
	require.Contains(t, errs.String(), "only the program that moves a group")
	require.Equal(t, changed, storedGroup(t, conn, bus.RoleGroupSmall))

	errs.Reset()
	higher := changed.Number + 1_000_000
	require.Zero(t, run(testwait.Context(t), []string{changeGroup, "--group", "small", "--number", strconv.FormatUint(higher, 10)}, environ, out, errs), errs.String())
	changed.Number = higher
	require.Equal(t, changed, storedGroup(t, conn, bus.RoleGroupSmall))

	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		require.NoError(t, js.PurgeStream("KV_"+bucket, &nats.StreamPurgeRequest{Subject: "$KV." + bucket + "." + bus.RoleGroupRest}))
	}
	require.Zero(t, run(testwait.Context(t), []string{changeGroup, "--group", "rest", "--side", "service"}, environ, out, errs), errs.String())
	require.Equal(t, roles.GroupService, storedGroup(t, conn, bus.RoleGroupRest).Side)
}

func storedGroup(t *testing.T, conn *nats.Conn, key string) roles.Group {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	var texts []string
	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		stored, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
		require.NoError(t, err)
		texts = append(texts, string(stored.Data))
	}
	require.Equal(t, texts[0], texts[1])
	record, err := roles.DecodeGroup(key, []byte(texts[0]))
	require.NoError(t, err)
	return record
}
