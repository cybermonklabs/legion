//go:build unix

package clickhousestaging_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/clickhousestaging"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	listedAccount   = "system:serviceaccount:event-store:clickhouse-staging-consumers"
	listedToken     = "token-of-the-clickhouse-staging-consumers-account"
	unlistedAccount = "system:serviceaccount:event-store:unlisted"
	unlistedToken   = "token-of-the-unlisted-account"
	ciSubject       = "notifications.ci.acme.widgets.workflow_job"
	dispatchSubject = "notifications.dispatch.example"
)

type creatorHub struct {
	url, tokenFile, unlistedFile string
	admin                        *nats.Conn
	js                           nats.JetStreamContext
}

func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(value+"\n"), 0o600))
	return path
}

func startHub(t *testing.T) *creatorHub {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
	keys := testnats.NewCalloutKeys(t)
	keysDir, tokensDir := t.TempDir(), t.TempDir()
	require.NoError(t, (testnats.CalloutKeys{
		ServiceSeed: keys.ServiceSeed + "\n",
		IssuerSeed:  keys.IssuerSeed + "\n",
		XKeySeed:    keys.XKeySeed + "\n",
	}).WriteSeeds(keysDir))
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed, nats.Name(t.Name()+"/admin"))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: bus.ClickHouseFilters(), Storage: nats.MemoryStorage})
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: topology.CIEventsStream, Subjects: []string{topology.CIEventsSubjects}, Storage: nats.MemoryStorage})
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	production := bus.ClickHouseDurableConfig()
	_, err = js.AddConsumer(bus.Stream, &production)
	require.NoError(t, err)
	ci := topology.ClickHouseCIConfig()
	_, err = js.AddConsumer(topology.CIEventsStream, &ci)
	require.NoError(t, err)
	h := &creatorHub{url: url, admin: admin, js: js,
		tokenFile:    writeFile(t, tokensDir, listedAccount, listedToken),
		unlistedFile: writeFile(t, tokensDir, unlistedAccount, unlistedToken)}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", url, "-services", "clickhouse-staging-consumers/-/*="+listedAccount,
		"-service-tokens", tokensDir))
	process.WaitForOutput(t, "calloutd: ready")
	return h
}

func (h *creatorHub) run(t *testing.T, start time.Time, extra ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{"create", "--servers", h.url, "--token-file", h.tokenFile, "--start", start.Format(time.RFC3339Nano)}, extra...)
	code := command.Command(testwait.Context(t), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func (h *creatorHub) stored(t *testing.T, stream, subject, body string) time.Time {
	t.Helper()
	ack, err := h.js.Publish(subject, []byte(body))
	require.NoError(t, err)
	require.Equal(t, stream, ack.Stream)
	msg, err := h.js.GetMsg(stream, ack.Sequence)
	require.NoError(t, err)
	return msg.Time
}

func (h *creatorHub) watchWrites(t *testing.T) func() []string {
	t.Helper()
	messages := make(chan *nats.Msg, 64)
	for _, subject := range []string{"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>"} {
		sub, err := h.admin.ChanSubscribe(subject, messages)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	require.NoError(t, h.admin.FlushWithContext(testwait.Context(t)))
	return func() []string {
		require.NoError(t, h.admin.FlushWithContext(testwait.Context(t)))
		var subjects []string
		for {
			select {
			case msg := <-messages:
				subjects = append(subjects, msg.Subject)
			default:
				return subjects
			}
		}
	}
}

func (h *creatorHub) first(t *testing.T, stream, durable string) string {
	t.Helper()
	msg, err := h.admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+durable, []byte(`{"batch":1}`))
	require.NoError(t, err)
	require.Empty(t, msg.Header.Get("Status"), "the pull of %s answered %s", durable, msg.Header.Get("Description"))
	return string(msg.Data)
}

func (h *creatorHub) production(t *testing.T) map[string]*nats.ConsumerInfo {
	t.Helper()
	infos := map[string]*nats.ConsumerInfo{}
	for stream, durable := range map[string]string{bus.Stream: bus.ClickHouseDurable, topology.CIEventsStream: topology.ClickHouseCIDurable} {
		info, err := h.js.ConsumerInfo(stream, durable)
		require.NoError(t, err)
		infos[durable] = info
	}
	return infos
}

func outcomes(start time.Time, outcome string) []string {
	from := start.Format(time.RFC3339Nano)
	return []string{
		"clickhouse-notifications-staging on ENVOY_NOTIFICATIONS from " + from + ": " + outcome,
		"clickhouse-ci-staging on ENVOY_CI_EVENTS from " + from + ": " + outcome,
	}
}

func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func TestCreateMakesEachStagingDurableFromItsStartAndLeavesProductionsAlone(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.stored(t, bus.Stream, dispatchSubject, "before")
	h.stored(t, topology.CIEventsStream, ciSubject, "before")
	start := h.stored(t, bus.Stream, dispatchSubject, "after")
	h.stored(t, topology.CIEventsStream, ciSubject, "after")
	before := h.production(t)
	watch := h.watchWrites(t)

	code, stdout, stderr := h.run(t, start)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, outcomes(start, "made"), lines(stdout))
	require.NotContains(t, stdout+stderr, listedToken)
	require.Equal(t, []string{
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci-staging",
	}, watch())
	for _, declared := range bus.ClickHouseStagingDurables(start) {
		info, err := h.js.ConsumerInfo(declared.Stream, declared.Config.Durable)
		require.NoError(t, err)
		require.Empty(t, command.Differences(declared.Config, info.Config), "%s as the hub holds it", declared.Config.Durable)
		require.Equal(t, nats.DeliverByStartTimePolicy, info.Config.DeliverPolicy)
		require.True(t, info.Config.OptStartTime.Equal(start), "%s starts at %v, want %v", declared.Config.Durable, info.Config.OptStartTime, start)
		require.Equal(t, "after", h.first(t, declared.Stream, declared.Config.Durable), "the first message %s delivers", declared.Config.Durable)
	}
	after := h.production(t)
	for durable, info := range before {
		require.Equal(t, info.Created, after[durable].Created, "%s was made again", durable)
		require.Equal(t, info.Config, after[durable].Config, "%s changed", durable)
		require.Equal(t, info.Delivered, after[durable].Delivered, "%s delivered", durable)
	}

	t.Run("an equal durable is left as it is", func(t *testing.T) {
		code, stdout, stderr := h.run(t, start)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, outcomes(start, "equal, left as it is"), lines(stdout))
		require.Empty(t, watch(), "an equal durable got a create or a delete")
	})

	later := start.Add(time.Hour)
	t.Run("a durable that differs is printed and left", func(t *testing.T) {
		code, stdout, stderr := h.run(t, later)
		require.Equal(t, 1, code, stderr)
		difference := `opt_start_time is "` + start.UTC().Format(time.RFC3339Nano) + `", declared "` + later.UTC().Format(time.RFC3339Nano) + `"`
		require.Equal(t, []string{
			"clickhouse-notifications-staging on ENVOY_NOTIFICATIONS: " + difference,
			outcomes(later, "differs, left as it is")[0],
			"clickhouse-ci-staging on ENVOY_CI_EVENTS: " + difference,
			outcomes(later, "differs, left as it is")[1],
		}, lines(stdout))
		require.Empty(t, watch(), "a durable that differs got a create or a delete without --replace")
		for _, declared := range bus.ClickHouseStagingDurables(start) {
			info, err := h.js.ConsumerInfo(declared.Stream, declared.Config.Durable)
			require.NoError(t, err)
			require.True(t, info.Config.OptStartTime.Equal(start), "%s moved without --replace", declared.Config.Durable)
		}
	})

	t.Run("--replace deletes a durable that differs and makes it again", func(t *testing.T) {
		code, stdout, stderr := h.run(t, later, "--replace")
		require.Equal(t, 0, code, stderr)
		difference := `opt_start_time is "` + start.UTC().Format(time.RFC3339Nano) + `", declared "` + later.UTC().Format(time.RFC3339Nano) + `"`
		require.Equal(t, []string{
			"clickhouse-notifications-staging on ENVOY_NOTIFICATIONS: " + difference,
			outcomes(later, "replaced")[0],
			"clickhouse-ci-staging on ENVOY_CI_EVENTS: " + difference,
			outcomes(later, "replaced")[1],
		}, lines(stdout))
		require.Equal(t, []string{
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.DELETE.ENVOY_CI_EVENTS.clickhouse-ci-staging",
			"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci-staging",
		}, watch())
		for _, declared := range bus.ClickHouseStagingDurables(later) {
			info, err := h.js.ConsumerInfo(declared.Stream, declared.Config.Durable)
			require.NoError(t, err)
			require.Empty(t, command.Differences(declared.Config, info.Config), "%s after --replace", declared.Config.Durable)
		}
		after := h.production(t)
		for durable, info := range before {
			require.Equal(t, info.Created, after[durable].Created, "%s was made again", durable)
			require.Equal(t, info.Config, after[durable].Config, "%s changed", durable)
		}
	})

	t.Run("control: --replace on equal durables changes nothing", func(t *testing.T) {
		code, stdout, stderr := h.run(t, later, "--replace")
		require.Equal(t, 0, code, stderr)
		require.Equal(t, outcomes(later, "equal, left as it is"), lines(stdout))
		require.Empty(t, watch())
	})
}

func TestADurableOfOtherSettingsIsNamedByEachSetting(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	declared := bus.ClickHouseStagingDurables(start)[0]
	deployed := declared.Config
	deployed.FilterSubjects = deployed.FilterSubjects[1:]
	deployed.MaxAckPending = 5
	_, err := h.js.AddConsumer(declared.Stream, &deployed)
	require.NoError(t, err)
	code, stdout, stderr := h.run(t, start)
	require.Equal(t, 1, code, stderr)
	got := lines(stdout)
	require.Len(t, got, 4)
	require.Contains(t, got[0], "clickhouse-notifications-staging on ENVOY_NOTIFICATIONS: filter_subjects is [")
	require.Equal(t, "clickhouse-notifications-staging on ENVOY_NOTIFICATIONS: max_ack_pending is 5, declared 10000", got[1])
	require.Equal(t, outcomes(start, "differs, left as it is")[0], got[2])
	require.Equal(t, outcomes(start, "made")[1], got[3])
}

func TestTheCreatorIsRefusedOrStoppedAtUsage(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	var stdout, stderr bytes.Buffer
	code := command.Command(testwait.Context(t), []string{"create", "--servers", h.url, "--token-file", h.unlistedFile, "--start", "2026-12-20T00:00:00Z"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "nats: Authorization Violation")
	require.NotContains(t, stderr.String(), unlistedToken)
	for _, declared := range bus.ClickHouseStagingDurables(time.Time{}) {
		_, err := h.js.ConsumerInfo(declared.Stream, declared.Config.Durable)
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	}
	for name, args := range map[string][]string{
		"no subcommand":          nil,
		"no start":               {"create", "--servers", h.url, "--token-file", h.tokenFile},
		"a start of no time":     {"create", "--servers", h.url, "--token-file", h.tokenFile, "--start", "yesterday"},
		"no servers":             {"create", "--token-file", h.tokenFile, "--start", "2026-12-20T00:00:00Z"},
		"no token file":          {"create", "--servers", h.url, "--start", "2026-12-20T00:00:00Z"},
		"a negative wait":        {"create", "--servers", h.url, "--token-file", h.tokenFile, "--start", "2026-12-20T00:00:00Z", "--admit-wait", "-1s"},
		"a word after the flags": {"create", "--servers", h.url, "--token-file", h.tokenFile, "--start", "2026-12-20T00:00:00Z", "again"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.Equal(t, 2, command.Command(testwait.Context(t), args, &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), "usage: envoy-infra clickhouse-staging create")
		})
	}
}
