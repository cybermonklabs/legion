package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader/audithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type received struct {
	Received time.Time
	Instance string
	Line     string
}

type line struct {
	EventID                                              string    `json:"event_id"`
	EventTime                                            time.Time `json:"event_time"`
	Schema, Kind, Replica, Subject, Server, Verb, Answer string
	StreamName                                           string `json:"stream_name"`
	ErrorCode                                            int    `json:"error_code"`
	ErrorDescription                                     string `json:"error_description"`
	Client                                               struct {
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

func whatWasRead(r *run) string {
	var said strings.Builder
	steps, err := os.ReadFile(filepath.Join(r.out, "steps.jsonl"))
	if err != nil {
		fmt.Fprintf(&said, "steps.jsonl: %v\n", err)
	}
	fmt.Fprintf(&said, "steps.jsonl:\n%s\n", steps)
	for _, name := range []string{"a", "b"} {
		for _, file := range []string{name + ".log", name + ".jsonl"} {
			text, err := os.ReadFile(filepath.Join(r.out, file))
			if err != nil {
				fmt.Fprintf(&said, "%s: %v\n", file, err)
			}
			for each := range strings.Lines(string(text)) {
				if strings.HasSuffix(file, ".log") || strings.Contains(each, `kind\":\"gap`) || strings.Contains(each, `kind\":\"heartbeat`) || strings.Contains(each, `verb\":\"restore`) {
					said.WriteString(file + ": " + each)
				}
			}
		}
	}
	if r.observer == nil {
		return said.String()
	}
	for _, event := range r.observer.Events() {
		if strings.HasPrefix(event.Subject, "$JS.API.STREAM.RESTORE.") {
			fmt.Fprintf(&said, "the hub: %s at %s, from %s: %s\n", event.Subject, event.Time.Format(time.RFC3339Nano), event.Server, event.Response)
		}
	}
	return said.String()
}

func TestAWaitOfTheHarnessEndsAndNamesItsRequest(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	conn, err := nats.Connect(url, nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	r := &run{limit: 300 * time.Millisecond, steps: &stepLog{out: io.Discard}}
	of := identity{user: "dispatch/example", stream: "ONE"}
	err = r.ask(testwait.Context(t), conn, of, "create", "ONE", nil)
	require.ErrorContains(t, err, "the create of ONE as dispatch/example did not succeed within 300ms")
	undone := 0
	err = r.transfer(testwait.Context(t), conn, of, "restore", func(context.Context) error { return errors.New("the name is held") }, func(context.Context) error {
		undone++
		return nil
	})
	require.ErrorContains(t, err, "the restore of ONE as dispatch/example did not succeed within 300ms")
	require.ErrorContains(t, err, "the name is held")
	require.Positive(t, undone, "a restore is tried again only once the stream is deleted")
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	require.ErrorContains(t, r.ends("the hub", func() { <-never }), "the hub did not stop within 300ms")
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
	args := append([]string{"run", "--out", out, "--outage", "3s", "--after", "6s", "--", "--replica", "a deployment's own", "--listen", ":1"}, set...)
	r, err := parseRun(args[1:])
	require.NoError(t, err)
	r.timing, r.stores = timing, audithub.MemoryDir(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(whatWasRead(r))
		}
	})
	err = r.do(testwait.Context(t), &printed)
	require.NoError(t, err)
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

	type operation struct{ user, verb, stream string }
	identities := map[string]string{
		"webhook-listener/gke":             "AUDIT_HARNESS_webhook-listener",
		"dispatch/dispatch":                "AUDIT_HARNESS_dispatch",
		"listener/envoy-hub":               "AUDIT_HARNESS_listener",
		audithub.StaticPublic("gke"):       "AUDIT_HARNESS_static-gke",
		audithub.StaticPublic("dispatch"):  "AUDIT_HARNESS_static-dispatch",
		audithub.StaticPublic("envoy-hub"): "AUDIT_HARNESS_static-envoy-hub",
	}
	drills := []string{"audit-drill/" + worker, "audit-drill-control/" + worker}
	requests := of("request")
	clientNames := map[string]bool{}
	for _, connection := range of("connect") {
		clientNames[connection.ClientName] = true
	}
	succeeded := map[operation]int{}
	transportError := func(text string) bool {
		return slices.ContainsFunc([]string{nats.ErrNoResponders.Error(), nats.ErrTimeout.Error(), context.DeadlineExceeded.Error(), context.Canceled.Error()}, func(cause string) bool {
			return strings.Contains(text, cause)
		})
	}
	for _, request := range requests {
		require.Contains(t, []string{"success", "error", "none"}, request.Answer, "%+v", request)
		if request.Answer != "success" {
			require.NotEmpty(t, request.Error, "%+v", request)
			if request.Answer == "none" {
				require.True(t, transportError(request.Error), "%+v", request)
			}
		}
		switch {
		case request.Stream == outageStream:
			require.Equal(t, "dispatch/dispatch", request.Identity)
			require.Equal(t, "create", request.Verb)
		case slices.Contains(drills, request.Identity):
			require.Equal(t, natsgrant.AuditDrillStream, request.Stream)
			require.Equal(t, "delete", request.Verb)
			if request.Answer != "none" {
				require.Equal(t, "error", request.Answer)
				require.Equal(t, 10059, request.ErrorCode)
			}
		default:
			require.Contains(t, identities, request.Identity, "%+v", request)
			require.Equal(t, identities[request.Identity], request.Stream)
			require.Contains(t, []string{"create", "update", "snapshot", "delete", "restore"}, request.Verb)
		}
		if request.Answer == "success" {
			succeeded[operation{request.Identity, request.Verb, request.Stream}]++
		}
	}
	for user, stream := range identities {
		require.Positive(t, succeeded[operation{user, "snapshot", stream}], "%s's successful snapshot", user)
	}
	require.Positive(t, succeeded[operation{"dispatch/dispatch", "create", outageStream}])

	const service, present = "dispatch/dispatch", "AUDIT_HARNESS_dispatch"
	type lack struct{ user, request, stream string }
	asked, unanswered := map[lack]int{}, map[lack]int{}
	for _, s := range of("missing") {
		require.True(t, s.At.Before(stops[0].At), "%+v is asked after the first stop", s)
		require.NotEmpty(t, s.ClientServer, "%+v", s)
		if s.Answer == "none" {
			unanswered[lack{s.Identity, s.Request, s.Stream}]++
			continue
		}
		require.Equal(t, "error", s.Answer, "%+v", s)
		if s.Request == "$JS.API.CONSUMER.INFO."+present+"."+absentConsumer {
			require.Equal(t, present, s.Stream)
			require.Equal(t, 10014, s.ErrorCode, "the consumer of a stream that is there")
		} else {
			require.Equal(t, 10059, s.ErrorCode, "%+v", s)
		}
		asked[lack{s.Identity, s.Request, s.Stream}]++
	}
	want := map[lack]int{
		{service, "$JS.API.STREAM.INFO." + lackedStream, lackedStream}:                               2,
		{"webhook-listener/gke", "$JS.API.STREAM.INFO." + lackedStream, lackedStream}:                1,
		{audithub.StaticPublic("gke"), "$JS.API.STREAM.INFO." + lackedStream, lackedStream}:          1,
		{audithub.StaticPublic("dispatch"), "$JS.API.STREAM.INFO." + lackedStream, lackedStream}:     1,
		{"listener/envoy-hub", "$JS.API.STREAM.INFO." + lackedStream, lackedStream}:                  1,
		{service, "$JS.API.CONSUMER.CREATE." + lackedStream + "." + absentConsumer, lackedStream}:    1,
		{service, "$JS.API.CONSUMER.INFO." + lackedStream + "." + absentConsumer, lackedStream}:      1,
		{service, "$JS.API.STREAM.MSG.GET." + lackedStream, lackedStream}:                            1,
		{service, "$JS.API.CONSUMER.INFO." + present + "." + absentConsumer, present}:                1,
		{"listener/envoy-hub", "$JS.API.STREAM.INFO.missing-store-drill", "missing-store-drill"}:     1,
		{"listener/envoy-hub", "$JS.API.STREAM.INFO.missing-store-drill-x", "missing-store-drill-x"}: 1,
		{"listener/envoy-hub", "$JS.API.STREAM.INFO.x-missing-store-drill", "x-missing-store-drill"}: 1,
		{"listener/envoy-hub", "$JS.API.STREAM.INFO.MISSING-STORE-DRILL", "MISSING-STORE-DRILL"}:     1,
	}
	require.Equal(t, want, asked)
	require.True(t, slices.ContainsFunc(requests, func(request step) bool {
		return request.Identity == service && request.Verb == "delete" && request.Stream == present && request.ErrorCode == 10059
	}), "%s deletes its own stream a second time", service)
	silent := func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.INFO."+present+".")
	}
	lacking := map[string]natsserver.JSAPIAudit{}
	for _, event := range r.observer.Events() {
		if event.Client != nil && slices.ContainsFunc(of("missing"), func(s step) bool { return s.Identity == event.Client.User && s.Request == event.Subject }) {
			lacking[event.ID] = event
		}
	}

	type audited struct {
		event                natsserver.JSAPIAudit
		verb, stream, answer string
		code                 int
		description          string
	}
	audits := map[string]audited{}
	attemptEvents := make([][]audited, len(requests))
	observed := map[operation]int{}
	for _, event := range r.observer.Events() {
		of, refused, err := requestOf(event)
		require.NoError(t, err)
		verb, stream, _ := strings.Cut(strings.TrimPrefix(of.subject, "$JS.API.STREAM."), ".")
		verb = strings.ToLower(verb)
		if !slices.Contains([]string{"create", "update", "snapshot", "delete", "restore"}, verb) {
			continue
		}
		require.NotEmpty(t, event.ID)
		require.NotNil(t, event.Client, "%s", event.ID)
		record := audited{event: event, verb: verb, stream: stream, answer: "success"}
		if refused != nil {
			record.answer, record.code, record.description = "error", int(refused.ErrCode), refused.Description
		}
		attempt := -1
		for i, request := range requests {
			if request.Identity == event.Client.User && request.Verb == verb && request.Stream == stream && !event.Time.Before(request.At) {
				attempt = i
			}
		}
		require.NotEqual(t, -1, attempt, "unrecorded attempt: %s by %s: %s", event.Subject, event.Client.User, event.Response)
		asked := requests[attempt]
		if verb != "restore" && verb != "snapshot" && asked.Answer != "none" {
			require.Equal(t, asked.Answer, record.answer, "%+v: %s", asked, event.ID)
			require.Equal(t, asked.ErrorCode, record.code)
			require.Equal(t, asked.Error, record.description)
		} else if asked.Answer == "success" {
			require.Equal(t, "success", record.answer, "%+v: %s", asked, event.ID)
		} else if asked.Answer == "error" && record.answer == "error" {
			require.Contains(t, asked.Error, record.description, "%+v: %s", asked, event.ID)
		}
		attemptEvents[attempt] = append(attemptEvents[attempt], record)
		if verb == "snapshot" {
			continue
		}
		require.NotContains(t, audits, event.ID)
		audits[event.ID] = record
		if record.answer == "success" {
			observed[operation{event.Client.User, verb, stream}]++
		}
	}
	for i, request := range requests {
		switch request.Answer {
		case "success":
			want := 1
			if request.Verb == "restore" {
				want = 2
			}
			if request.Stream != outageStream || len(attemptEvents[i]) != 0 {
				require.GreaterOrEqual(t, len(attemptEvents[i]), want, "%+v", request)
			}
		case "error":
			if request.Stream != outageStream || len(attemptEvents[i]) != 0 {
				require.NotEmpty(t, attemptEvents[i], "%+v", request)
			}
		}
	}
	for user, stream := range identities {
		for verb, want := range map[string]int{"create": 1, "update": 1, "restore": 2} {
			require.GreaterOrEqual(t, observed[operation{user, verb, stream}], want, "%s's audited %s", user, verb)
		}
		require.GreaterOrEqual(t, observed[operation{user, "delete", stream}], 2, "%s's audited deletes", user)
	}
	for _, user := range drills {
		require.True(t, slices.ContainsFunc(requests, func(request step) bool {
			return request.Identity == user && request.Answer == "error" && request.ErrorCode == 10059
		}), "%s's refused drill", user)
	}
	elsewhere := 0
	for _, name := range []string{"a", "b"} {
		var lines []line
		written := map[string]bool{}
		outageAttempts := make([]int, len(requests))
		sawOutageCreate := false
		for _, each := range readLines[received](t, filepath.Join(out, name+".jsonl")) {
			require.Equal(t, name, each.Instance)
			require.NotContains(t, each.Line, marker, "a line holds a body")
			var one line
			require.NoError(t, json.Unmarshal([]byte(each.Line), &one))
			require.Equal(t, name, one.Replica)
			lines = append(lines, one)
			if one.Kind == "missing_stream" {
				require.True(t, each.Received.Before(stops[0].At), "%s wrote %s after the first stop", name, one.EventID)
			}
			if one.Kind == "write" {
				require.NotEmpty(t, one.EventID)
				require.False(t, written[one.EventID], "%s wrote %s twice", name, one.EventID)
				written[one.EventID] = true
				if one.StreamName == outageStream {
					attempt := -1
					for i, request := range requests {
						if request.Identity == one.Client.User && request.Verb == one.Verb && request.Stream == one.StreamName && !one.EventTime.Before(request.At) {
							attempt = i
						}
					}
					require.NotEqual(t, -1, attempt, "%s's unrecorded outage write: %+v", name, one)
					request := requests[attempt]
					outageAttempts[attempt]++
					require.Equal(t, "$JS.API.STREAM.CREATE."+outageStream, one.Subject)
					require.Equal(t, auditreader.Schema, one.Schema)
					require.False(t, one.Maker)
					require.NotEmpty(t, one.Client.Host)
					require.Equal(t, "audit-harness "+request.Identity, one.Client.Name)
					require.NotNil(t, one.Client.Start)
					require.True(t, clientNames[one.Client.Name], "the outage writer has a recorded connect step")
					require.False(t, one.EventTime.Before(stops[0].At))
					if request.Answer != "none" {
						require.Equal(t, request.Answer, one.Answer)
						require.Equal(t, request.ErrorCode, one.ErrorCode)
						require.Equal(t, request.Error, one.ErrorDescription)
					}
					if _, observed := audits[one.EventID]; !observed {
						continue
					}
					if name == "b" && one.Answer == "success" {
						sawOutageCreate = true
						require.True(t, each.Received.Before(starts[3].At), "%s wrote outage create %s after the stopped server restarted", name, one.EventID)
					}
				}
				record, found := audits[one.EventID]
				require.True(t, found, "%s wrote an event the observer did not read: %s", name, one.EventID)
				event := record.event
				require.Equal(t, auditreader.Schema, one.Schema)
				require.True(t, event.Time.Equal(one.EventTime), "%s's event time of %s", name, event.ID)
				require.Equal(t, []string{event.Subject, event.Server, record.verb, record.stream, record.answer, record.description},
					[]string{one.Subject, one.Server, one.Verb, one.StreamName, one.Answer, one.ErrorDescription}, "%s's event %s", name, event.ID)
				require.Equal(t, record.code, one.ErrorCode)
				require.Equal(t, event.Client.User, one.Client.User)
				require.Equal(t, event.Client.Host, one.Client.Host)
				require.Equal(t, event.Client.Name, one.Client.Name)
				require.True(t, clientNames[one.Client.Name], "the audited writer has a recorded connect step")
				require.Equal(t, slices.Contains(makers, event.Client.User), one.Maker)
				require.NotEmpty(t, one.Client.Host)
				require.NotEmpty(t, event.Client.Server)
				require.NotNil(t, one.Client.Start)
				require.NotNil(t, event.Client.Start)
				require.True(t, event.Client.Start.Equal(*one.Client.Start), "%s's client start of %s", name, event.ID)
				if event.Server != event.Client.Server {
					elsewhere++
				}
				if record.stream != outageStream {
					require.True(t, event.Time.Before(stops[0].At), "pre-stop event %s was audited after the first stop", event.ID)
					require.True(t, each.Received.Before(stops[0].At), "%s wrote %s after the first stop", name, event.ID)
				}
			}
		}
		ofKind := func(kind string) []line {
			return slices.DeleteFunc(slices.Clone(lines), func(l line) bool { return l.Kind != kind })
		}
		told, ids := map[lack]int{}, map[string]bool{}
		for _, one := range ofKind("missing_stream") {
			event, found := lacking[one.EventID]
			require.True(t, found, "%s names a missing stream in an event that nobody asked for: %+v", name, one)
			require.False(t, ids[one.EventID], "%s wrote %s twice", name, one.EventID)
			ids[one.EventID] = true
			told[lack{one.Client.User, one.Subject, one.StreamName}]++
			require.Equal(t, auditreader.Schema, one.Schema)
			require.Equal(t, []string{event.Server, event.Client.Host, event.Client.Name}, []string{one.Server, one.Client.Host, one.Client.Name})
			require.True(t, event.Time.Equal(one.EventTime))
			require.NotNil(t, one.Client.Start)
			require.True(t, event.Client.Start.Equal(*one.Client.Start))
		}
		for of, count := range want {
			if silent(of.request) {
				require.Zero(t, told[of], "%s has a line for %+v", name, of)
				continue
			}
			require.GreaterOrEqual(t, told[of], count, "%s's lines for %+v", name, of)
			require.LessOrEqual(t, told[of], count+unanswered[of], "%s's lines for %+v", name, of)
			delete(told, of)
		}
		require.Empty(t, told, "%s has lines for more than was asked", name)
		for id, record := range audits {
			if record.stream == outageStream && name == "a" {
				continue
			}
			require.True(t, written[id], "%s has no line for %s: %s by %s", name, id, record.event.Subject, record.event.Client.User)
		}
		if name == "b" {
			require.True(t, sawOutageCreate, "reader b has no independently observed successful create while reader a's server was down")
			for i, request := range requests {
				if request.Stream == outageStream && request.Answer != "none" {
					require.Equal(t, 1, outageAttempts[i], "%s's missing outage attempt: %+v", name, request)
				}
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
				require.Zero(t, beat.EventsDropped, "%s's heartbeat before the all-server outage: %+v", name, beat)
			}
		}
		require.True(t, slices.ContainsFunc(beats, func(beat line) bool { return !beat.Start.Before(overOutage[0].End) && counted(beat) }), "%s does not count again after the outage", name)
	}
	require.Positive(t, elsewhere, "no write was answered by a server other than its client's")

	drilled, lacked := map[string]natsserver.JSAPIAudit{}, map[string]natsserver.JSAPIAudit{}
	for id, record := range audits {
		if record.event.Client.User == drills[0] {
			drilled[id] = record.event
		}
	}
	for id, event := range lacking {
		if _, refusal, err := requestOf(event); err == nil && ofNoStream(refusal) && !silent(event.Subject) {
			lacked[id] = event
		}
	}
	for what, candidates := range map[string]map[string]natsserver.JSAPIAudit{"drill": drilled, "missing stream": lacked} {
		t.Run("a missing final line of a "+what+" ends the barrier", func(t *testing.T) {
			check := *r
			check.limit = 100 * time.Millisecond
			var steps bytes.Buffer
			check.steps = &stepLog{out: &steps}
			for _, s := range r.steps.steps {
				if s.At.Before(stops[0].At) {
					check.steps.steps = append(check.steps.steps, s)
				}
			}
			readers := []*instance{{name: "a"}, {name: "b"}}
			require.NoError(t, check.awaitLines(testwait.Context(t), check.expected(), readers))
			check.out = t.TempDir()
			missing := ""
			var final time.Time
			for id, event := range candidates {
				if event.Time.After(final) {
					missing, final = id, event.Time
				}
			}
			require.NotEmpty(t, missing)
			for _, name := range []string{"a", "b"} {
				text, err := os.ReadFile(filepath.Join(out, name+".jsonl"))
				require.NoError(t, err)
				var retained strings.Builder
				removed := 0
				for each := range strings.Lines(string(text)) {
					if name == "a" && strings.Contains(each, missing) {
						removed++
						continue
					}
					retained.WriteString(each)
				}
				if name == "a" {
					require.Equal(t, 1, removed)
				}
				require.NoError(t, os.WriteFile(filepath.Join(check.out, name+".jsonl"), []byte(retained.String()), 0o600))
			}
			err := check.awaitLines(testwait.Context(t), check.expected(), readers)
			if err == nil {
				check.steps.write(step{Step: "stop"})
			}
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.ErrorContains(t, err, "reader a")
			require.ErrorContains(t, err, missing)
			require.Empty(t, steps.String(), "the missing line must end the barrier before any stop")
		})
	}
}

func TestTheHarnessWaitsForNoLineOfAnAnswerThatGivesNone(t *testing.T) {
	t.Parallel()
	const user, asked = "dispatch/example", "$JS.API.STREAM.INFO.ONE"
	answer := func(id string, code int) natsserver.JSAPIAudit {
		event := natsserver.JSAPIAudit{Subject: asked, Client: &natsserver.ClientInfo{User: user}, Response: fmt.Sprintf(`{"type":%q,"error":{"err_code":%d}}`, natsserver.JSApiStreamInfoResponseType, code)}
		event.ID = id
		return event
	}
	r := &run{out: t.TempDir(), steps: &stepLog{steps: []step{{Step: "missing", Identity: user, Request: asked, Stream: "ONE", Answer: "error", ErrorCode: 10059}}}}
	events := []natsserver.JSAPIAudit{answer("FROM_THE_LEADER", 10059), answer("FROM_A_PEER_THAT_SEES_NO_LEADER", 10008)}
	require.Equal(t, 1, r.expected()[request{user, asked}].atLeast)
	r.steps.steps = append(r.steps.steps, step{Step: "missing", Identity: user, Request: asked, Stream: "ONE", Answer: "error", ErrorCode: 10008})
	require.Equal(t, 1, r.expected()[request{user, asked}].atLeast, "a peer's 10008 asks for no line")
	r.steps.steps = r.steps.steps[1:]
	for written, want := range map[string][]string{
		"FROM_THE_LEADER": nil,
		"":                {"the reader a has no line of the answer FROM_THE_LEADER to " + asked + " by " + user},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(r.out, "a.jsonl"), []byte(written), 0o600))
		missing, err := r.missing(r.expected(), events, []*instance{{name: "a"}})
		require.NoError(t, err)
		require.Equal(t, want, missing)
	}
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

func TestTransfersKeepTheirRequestOutcome(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"snapshot", "restore"} {
		for _, outcome := range []string{"unanswered", "refused", "after admission", "final refusal", "terminal 408", "terminal 500", "terminal 204", "terminal headerless", "chunk refusal", "chunk empty ack", "chunk ordinary ack"} {
			if verb == "snapshot" && outcome == "final refusal" {
				continue
			}
			if (verb == "restore" && strings.HasPrefix(outcome, "terminal ")) || (verb == "snapshot" && strings.HasPrefix(outcome, "chunk ")) {
				continue
			}
			t.Run(verb+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				_, url := testnats.StartConfig(t, "", nil, true)
				client, err := nats.Connect(url, nats.NoReconnect())
				require.NoError(t, err)
				t.Cleanup(client.Close)
				server, err := nats.Connect(url, nats.NoReconnect())
				require.NoError(t, err)
				t.Cleanup(server.Close)
				requests, err := server.SubscribeSync("$JS.API.STREAM." + strings.ToUpper(verb) + ".ONE")
				require.NoError(t, err)
				require.NoError(t, server.Flush())
				ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
				defer cancel()
				var snapshot testnats.StreamSnapshot
				if strings.HasPrefix(outcome, "chunk ") {
					prepares, err := server.SubscribeSync("$JS.API.STREAM.SNAPSHOT.PREPARE")
					require.NoError(t, err)
					require.NoError(t, server.Flush())
					prepared := make(chan testnats.StreamSnapshot, 1)
					prepareErr := make(chan error, 1)
					go func() {
						snap, err := testnats.SnapshotStream(ctx, client, "PREPARE")
						prepared <- snap
						prepareErr <- err
					}()
					request, err := prepares.NextMsgWithContext(ctx)
					require.NoError(t, err)
					var to struct {
						Subject string `json:"deliver_subject"`
					}
					require.NoError(t, json.Unmarshal(request.Data, &to))
					require.NoError(t, request.Respond([]byte(`{"config":{},"state":{}}`)))
					require.NoError(t, server.Publish(to.Subject, []byte("snapshot data")))
					require.NoError(t, server.Publish(to.Subject, nil))
					snapshot = testwait.Receive(t, "the controlled nonempty snapshot", prepared)
					require.NoError(t, testwait.Receive(t, "the controlled snapshot result", prepareErr))
				}
				var encoded bytes.Buffer
				r := &run{limit: time.Second, steps: &stepLog{out: &encoded}}
				finished := make(chan error, 1)
				go func() {
					finished <- r.transfer(ctx, client, identity{user: "synthetic/user", stream: "ONE"}, verb, func(once context.Context) error {
						defer cancel()
						if verb == "snapshot" {
							_, err := testnats.SnapshotStream(once, client, "ONE")
							return err
						}
						return testnats.RestoreStream(once, client, "ONE", snapshot)
					}, nil)
				}()
				request, err := requests.NextMsgWithContext(ctx)
				require.NoError(t, err)
				const refusal = `{"error":{"code":400,"err_code":10130,"description":"synthetic API refusal"}}`
				switch outcome {
				case "unanswered":
					cancel()
				case "refused":
					require.NoError(t, request.Respond([]byte(refusal)))
				default:
					if verb == "snapshot" {
						var to struct {
							Subject string `json:"deliver_subject"`
						}
						require.NoError(t, json.Unmarshal(request.Data, &to))
						acks, err := server.SubscribeSync(nats.NewInbox())
						require.NoError(t, err)
						require.NoError(t, server.Flush())
						require.NoError(t, request.Respond([]byte(`{"config":{},"state":{}}`)))
						require.NoError(t, server.PublishRequest(to.Subject, acks.Subject, []byte("chunk")))
						_, err = acks.NextMsgWithContext(ctx)
						require.NoError(t, err)
						if strings.HasPrefix(outcome, "terminal ") {
							terminal := nats.NewMsg(to.Subject)
							if outcome != "terminal headerless" {
								terminal.Header.Set("Status", strings.TrimPrefix(outcome, "terminal "))
								terminal.Header.Set("Description", "controlled terminal outcome")
							}
							require.NoError(t, server.PublishMsg(terminal))
						} else {
							cancel()
						}
					} else {
						chunks, err := server.SubscribeSync(nats.NewInbox())
						require.NoError(t, err)
						require.NoError(t, server.Flush())
						require.NoError(t, request.Respond([]byte(`{"deliver_subject":"`+chunks.Subject+`"}`)))
						end, err := chunks.NextMsgWithContext(ctx)
						require.NoError(t, err)
						if strings.HasPrefix(outcome, "chunk ") {
							require.Equal(t, "snapshot data", string(end.Data))
							if outcome == "chunk refusal" {
								require.NoError(t, end.Respond([]byte(refusal)))
								require.NoError(t, chunks.Unsubscribe())
							} else {
								ack := []byte(nil)
								if outcome == "chunk ordinary ack" {
									ack = []byte(`{"success":true}`)
								}
								require.NoError(t, end.Respond(ack))
								end, err = chunks.NextMsgWithContext(ctx)
								require.NoError(t, err)
								require.Empty(t, end.Data)
								require.NoError(t, end.Respond([]byte(`{"success":true}`)))
							}
						} else if outcome == "final refusal" {
							require.Empty(t, end.Data)
							require.NoError(t, end.Respond([]byte(refusal)))
						} else {
							cancel()
						}
					}
				}
				result := testwait.Receive(t, "the bounded transfer", finished)
				success := outcome == "terminal 204" || outcome == "terminal headerless" || outcome == "chunk empty ack" || outcome == "chunk ordinary ack"
				if success {
					require.NoError(t, result)
				} else {
					require.Error(t, result)
				}
				var record step
				require.NoError(t, json.Unmarshal(bytes.TrimSpace(encoded.Bytes()), &record))
				want := "error"
				if outcome == "unanswered" {
					want = "none"
				}
				if success {
					want = "success"
				}
				require.Equal(t, want, record.Answer)
				if outcome == "refused" || outcome == "final refusal" || outcome == "chunk refusal" {
					require.Equal(t, 10130, record.ErrorCode)
					require.Contains(t, record.Error, "synthetic API refusal")
					if outcome == "chunk refusal" {
						require.Contains(t, record.Error, "chunk 0")
					}
				} else {
					require.Zero(t, record.ErrorCode)
					if strings.HasPrefix(outcome, "terminal ") && !success {
						require.Contains(t, record.Error, strings.TrimPrefix(outcome, "terminal "))
						require.Contains(t, record.Error, "controlled terminal outcome")
						var unanswered *testnats.UnansweredRequest
						require.False(t, errors.As(result, &unanswered))
					}
				}
				if outcome == "after admission" {
					phase := "chunk 1"
					if verb == "restore" {
						phase = "end of data"
					}
					require.Contains(t, record.Error, phase)
				}
			})
		}
	}
}
