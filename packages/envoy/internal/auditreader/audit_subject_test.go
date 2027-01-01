package auditreader

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/auditreader/audithub"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	job, forbidden, inside = "job", "forbidden", "inside"
	readerToken            = "example-token"
)

var storeAccounts = []string{"MAILBOXES", "ROLELEASES", "ROLESUCCESSION", "STORE"}

func storesInTheirOwnAccounts(t *testing.T, publish ...string) *testnats.Cluster {
	t.Helper()
	var stores, reports []string
	info := fmt.Sprintf(`{ service: { account: %s, subject: "$JS.API.INFO" }, share: true }`, "STORE")
	calls := []string{info}
	for i, account := range storeAccounts {
		users := ""
		if i == 0 {
			users = fmt.Sprintf("users: [ { nkey: %q } ]", audithub.StaticPublic(inside))
		}
		stores = append(stores, fmt.Sprintf(`%s {
    jetstream: enabled
    %s
    exports: [ { service: "$JS.API.INFO" }, { service: "$JS.API.STREAM.*.%s_STORE" }, { stream: %q } ]
  }`, account, users, account, natsgrant.AuditSubject))
		calls = append(calls, fmt.Sprintf(`{ service: { account: %s, subject: "$JS.API.STREAM.*.%s_STORE" }, share: true }`, account, account))
		reports = append(reports, fmt.Sprintf(`{ stream: { account: %s, subject: %q }, to: "envoy.audit.%s" }`, account, natsgrant.AuditSubject, strings.ToLower(account)))
	}
	seed, err := audithub.StaticKey(inside).Seed()
	require.NoError(t, err)
	return testnats.StartClusterConfigWithSeed(t, audithub.Servers, fmt.Sprintf(`accounts {
  %s
  PROGRAMS {
    users: [
      { nkey: %q }
      { nkey: %q, permissions: { publish: "envoy.>", subscribe: "_INBOX.>" } }
    ]
    imports: [ %s ]
  }
  CLIENTS {
    users: [ { user: %q, password: %q, permissions: { publish: [ "%s" ], subscribe: [ %q, "envoy.audit.*" ] } } ]
    imports: [ %s ]
  }
}
`, strings.Join(stores, "\n  "), audithub.StaticPublic(job), audithub.StaticPublic(forbidden), strings.Join(calls, ", "),
		natscred.ServiceUser, readerToken, strings.Join(append(publish, natsgrant.AuditReadInbox+".>"), `", "`), natsgrant.AuditSubject,
		strings.Join(append(reports, info), ", ")), string(seed))
}

func TestAReaderHearsTheReportsOfEachAccountUnderTheGivenSubject(t *testing.T) {
	t.Parallel()
	cluster := storesInTheirOwnAccounts(t)
	connect := func(user string) *nats.Conn {
		conn, err := nats.Connect(cluster.URL(), audithub.AsStatic(user), nats.Name(user))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	h := hub{ctx: testwait.Context(t)}
	token := func(path string) error { return os.WriteFile(path, []byte(readerToken), 0o600) }
	r := h.start(t, "reader-0", quick, cluster.URLs(), token, "--maker", audithub.StaticPublic(job), "--audit-subject", "envoy.audit.*")
	unchanged := h.start(t, "reader-1", quick, cluster.URLs(), token)
	asking := connect(inside)
	testwait.Until(t, "the reader to be ready", func() (string, bool) {
		h.answer(t, asking, "$JS.API.STREAM.NAMES", "")
		why := r.ready()
		return why + r.log.String(), why == ""
	})

	type change struct {
		verb, stream, answer string
		code                 int
	}
	var want []change
	began, asker := time.Now(), connect(job)
	for _, account := range storeAccounts {
		stream := account + "_STORE"
		settings := fmt.Sprintf(`{"name":%q,"subjects":[%q],"storage":"memory","num_replicas":1}`, stream, "example."+strings.ToLower(account))
		for _, call := range []struct {
			verb, body string
			code       int
		}{{"CREATE", settings, 0}, {"UPDATE", settings, 0}, {"RESTORE", fmt.Sprintf(`{"config":%s,"state":{}}`, settings), 10130}, {"DELETE", "", 0}} {
			code, _ := h.answer(t, asker, "$JS.API.STREAM."+call.verb+"."+stream, call.body)
			require.Equal(t, call.code, code, "%s of %s", call.verb, stream)
			answer := "success"
			if call.code != 0 {
				answer = "error"
			}
			want = append(want, change{strings.ToLower(call.verb), stream, answer, call.code})
		}
	}
	ended := time.Now()

	written := testwait.Until(t, "a line for each change", func() ([]line, bool) {
		lines := r.out.lines(t, "write")
		return lines, len(lines) >= len(want)
	})
	var got []change
	for _, line := range written {
		got = append(got, change{line.Verb, line.StreamName, line.Answer, line.ErrorCode})
		require.Equal(t, audithub.StaticPublic(job), line.Client.User, "%+v", line)
		require.True(t, line.Maker, "%+v", line)
		require.NotEmpty(t, line.Client.Host, "%+v", line)
		require.WithinRange(t, line.Client.Start, began.Add(-time.Minute), ended, "%+v", line)
	}
	require.ElementsMatch(t, want, got)

	_, err := connect(forbidden).Request("$JS.API.STREAM.CREATE.STORE_STORE", []byte(`{"name":"STORE_STORE"}`), time.Second)
	require.Error(t, err)
	testwait.Until(t, "the other reader's connection", func() (string, bool) {
		return unchanged.log.String(), strings.Contains(unchanged.log.String(), "connected to the hub")
	})
	unchanged.stop()
	r.stop()
	require.Len(t, r.out.lines(t, "write"), len(want), "%s", &r.out)
	require.Empty(t, unchanged.out.lines(t, "write"), "a reader of %s alone heard a report of another account", natsgrant.AuditSubject)
}

func TestAReaderThatAsksForItselfIsReadyOnAHubThatNobodyElseAsks(t *testing.T) {
	t.Parallel()
	const complaint = "could not ask the hub"
	for _, c := range []struct {
		name         string
		right, flags []string
		ready, tells bool
	}{
		{name: "asking", right: []string{"$JS.API.INFO"}, flags: []string{"--ask-account-info"}, ready: true},
		{name: "not asking", right: []string{"$JS.API.INFO"}},
		{name: "asking without the right", flags: []string{"--ask-account-info"}, tells: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cluster := storesInTheirOwnAccounts(t, c.right...)
			token := func(path string) error { return os.WriteFile(path, []byte(readerToken), 0o600) }
			r := hub{ctx: testwait.Context(t)}.start(t, "reader-0", quick, cluster.URLs(), token, append(c.flags, "--audit-subject", "envoy.audit.*")...)
			testwait.Until(t, "the reader's connection", func() (string, bool) {
				return r.log.String(), strings.Contains(r.log.String(), "connected to the hub")
			})
			if c.ready {
				r.awaitReady(t)
			}
			before, from := len(r.out.lines(t, "heartbeat")), time.Now()
			testwait.Until(t, "six minutes of the reader", func() (string, bool) {
				if why := r.ready(); (why == "") != c.ready {
					t.Fatalf("the reader answers %q, want it ready: %t\n%s%s", why, c.ready, &r.out, &r.log)
				}
				return r.out.String(), time.Since(from) > 6*quick.Minute
			})
			beats := r.out.lines(t, "heartbeat")[before:]
			if c.ready {
				require.GreaterOrEqual(t, len(beats), 5, "%s", &r.out)
			}
			for _, beat := range beats {
				require.Equal(t, c.ready, beat.EventsRead > 0, "%+v", beat)
			}
			require.Equal(t, c.tells, strings.Contains(r.log.String(), complaint), "%s", &r.log)
			require.Empty(t, r.out.lines(t, "write"))
			require.Empty(t, r.out.lines(t, "gap"))
		})
	}
}

func TestAReaderRefusesASubjectThatNoClientCanSubscribeTo(t *testing.T) {
	t.Parallel()
	for subject, refused := range map[string]bool{
		natsgrant.AuditSubject: false, "envoy.audit.*": false, "envoy.>": false, ">": false,
		"": true, "envoy..store": true, ".envoy": true, "envoy.": true, "envoy.>.store": true, "envoy.audit. store": true, "envoy.audit.store\n": true,
	} {
		t.Run(fmt.Sprintf("%q", subject), func(t *testing.T) {
			var stderr bytes.Buffer
			_, err := Command{Stderr: &stderr}.parse([]string{
				"--servers", "hub.example", "--service-token-file", "token", "--replica", "reader-0", "--maker", maker, "--audit-subject", subject,
			})
			if refused {
				require.ErrorContains(t, err, "--audit-subject")
			} else {
				require.NoError(t, err)
			}
		})
	}
}
