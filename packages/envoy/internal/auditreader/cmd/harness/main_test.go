package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/auditreader"
	"github.com/sjawhar/envoy/internal/auditreader/audithub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type received struct {
	Received time.Time
	Instance string
	Line     string
}

type line struct {
	Kind, Replica, Subject, Server, Verb, Answer string
	StreamName                                   string `json:"stream_name"`
	ErrorCode                                    int    `json:"error_code"`
	Client                                       struct {
		User, Host, Name string
		Start            *time.Time
	}
	Maker         bool
	Start, End    time.Time
	EventsRead    int    `json:"events_read"`
	EventsDropped int    `json:"events_dropped"`
	MakersDigest  string `json:"makers_digest"`
}

func readLines[T any](t *testing.T, path string) []T {
	t.Helper()
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	var all []T
	for each := range strings.Lines(string(text)) {
		var one T
		require.NoError(t, json.Unmarshal([]byte(each), &one), "%s: %s", path, each)
		all = append(all, one)
	}
	return all
}

func joined(gaps []line) []line {
	var whole []line
	for _, gap := range gaps {
		if last := len(whole) - 1; last >= 0 && whole[last].End.Equal(gap.Start) {
			whole[last].End = gap.End
			continue
		}
		whole = append(whole, gap)
	}
	return whole
}

func TestTheHarnessKeepsWhatEachReaderWroteOfItsSteps(t *testing.T) {
	t.Parallel()
	timing := auditreader.Timing{
		Minute: time.Second, UserLife: natsgrant.CalloutUserLife, RenewBefore: 5 * time.Minute,
		Retry: 500 * time.Millisecond, Settle: 300 * time.Millisecond, Ping: 500 * time.Millisecond,
	}
	const worker = "system:serviceaccount:example:worker"
	makers := []string{"listener/envoy-hub", audithub.StaticPublic("envoy-hub"), "audit-drill-control/" + worker}
	set := []string{"--maker", makers[0], "--maker", makers[1], "--maker", makers[2]}
	out := t.TempDir()
	var printed bytes.Buffer
	args := append([]string{"run", "--out", out, "--outage", "3s", "--after", "4s", "--", "--replica", "a deployment's own", "--listen", ":1"}, set...)
	require.NoError(t, command(testwait.Context(t), args, &printed, timing, audithub.MemoryDir(t)))
	var digest bytes.Buffer
	require.Zero(t, auditreader.Command{Stdout: &digest, Stderr: &digest}.Run(t.Context(), append([]string{"--digest"}, set...)))

	steps := readLines[step](t, filepath.Join(out, "steps.jsonl"))
	kept, err := os.ReadFile(filepath.Join(out, "steps.jsonl"))
	require.NoError(t, err)
	require.Equal(t, printed.String(), string(kept))
	of := func(kind string) []step {
		return slices.DeleteFunc(slices.Clone(steps), func(s step) bool { return s.Step != kind })
	}
	require.Equal(t, natsserver.VERSION, of("version")[0].NATSServer)
	require.Len(t, of("key"), 3)
	stops, starts := of("stop"), of("start")
	require.Len(t, stops, 4, "one server, then all three")
	require.Len(t, starts, 7)
	require.Equal(t, []string{"a"}, stops[0].Instances)

	servers := map[string]string{}
	for _, connect := range of("connect") {
		servers[connect.ClientName] = connect.ClientServer
	}
	requests := slices.DeleteFunc(of("request"), func(s step) bool { return s.Answer == "none" || s.Verb == "snapshot" })
	require.Len(t, requests, 6*5+2+1, "a create, an update, two deletes and a restore as each of six identities, two drills, and the create while a server is down")

	elsewhere := 0
	for _, name := range []string{"a", "b"} {
		var lines []line
		for _, each := range readLines[received](t, filepath.Join(out, name+".jsonl")) {
			require.Equal(t, name, each.Instance)
			require.NotContains(t, each.Line, marker, "a line holds a body")
			var one line
			require.NoError(t, json.Unmarshal([]byte(each.Line), &one))
			require.Equal(t, name, one.Replica)
			lines = append(lines, one)
		}
		ofKind := func(kind string) []line {
			return slices.DeleteFunc(slices.Clone(lines), func(l line) bool { return l.Kind != kind })
		}
		writes := ofKind("write")
		for i, request := range requests {
			during := i == len(requests)-1
			if during && name == "a" {
				continue
			}
			matching := slices.DeleteFunc(slices.Clone(writes), func(l line) bool {
				return l.Client.User != request.Identity || l.Verb != request.Verb || l.StreamName != request.Stream
			})
			want := 1
			if request.Verb == "restore" {
				want = 2
			}
			require.GreaterOrEqual(t, len(matching), want, "%s's lines of the %s of %s by %s", name, request.Verb, request.Stream, request.Identity)
			for _, l := range matching {
				require.Equal(t, slices.Contains(makers, request.Identity), l.Maker, "%s", request.Identity)
				require.NotEmpty(t, l.Client.Host)
				require.Contains(t, servers, l.Client.Name)
				require.NotNil(t, l.Client.Start)
				require.False(t, request.Verb != "delete" && l.Client.Start.After(request.At), "%s's connection started after its %s", request.Identity, request.Verb)
				if l.Server != servers[l.Client.Name] {
					elsewhere++
				}
			}
			if request.Stream == "audit/drill" {
				require.Equal(t, 10059, matching[0].ErrorCode)
			}
		}

		gaps := ofKind("gap")
		overOutage := joined(slices.DeleteFunc(slices.Clone(gaps), func(l line) bool { return l.Start.Before(stops[1].At) }))
		require.Len(t, overOutage, 1, "%s's gaps of the outage: %v", name, gaps)
		require.False(t, overOutage[0].End.Before(starts[len(starts)-1].At))
		overStop := joined(slices.DeleteFunc(slices.Clone(gaps), func(l line) bool { return !l.Start.Before(stops[1].At) }))
		if name == "a" {
			require.Len(t, overStop, 1)
			require.False(t, overStop[0].Start.Before(stops[0].At))
		} else {
			require.Empty(t, overStop)
		}

		beats := ofKind("heartbeat")
		counted := func(l line) bool { return l.EventsRead > 0 && l.EventsDropped == 0 }
		for i, beat := range beats {
			require.Equal(t, strings.TrimSpace(digest.String()), beat.MakersDigest)
			require.Equal(t, i > 0, i > 0 && beats[i-1].End.Equal(beat.Start), "%s's heartbeats miss a minute before %s", name, beat.Start)
			if beat.End.Before(stops[1].At) {
				require.True(t, counted(beat), "%s's heartbeat of %s, while the servers run", name, beat.Start)
			}
		}
		require.True(t, counted(beats[len(beats)-1]), "%s does not count again after the outage", name)
	}
	require.Positive(t, elsewhere, "no write was answered by a server other than its client's")
}

func TestTheHarnessTakesADeploymentsServices(t *testing.T) {
	t.Parallel()
	named, err := parseServices(strings.ReplaceAll(exampleServices, ":worker", ":worker=first,second") + " jsread/-/*=system:serviceaccount:example:worker=first")
	require.NoError(t, err)
	plain, err := parseServices(exampleServices)
	require.NoError(t, err)
	require.Equal(t, plain, named)
	_, err = parseServices(strings.TrimPrefix(exampleServices, "dispatch/dispatch/*=system:serviceaccount:example:dispatch "))
	require.ErrorContains(t, err, "0 entries of the kind dispatch")
}
