//go:build natslive

package main

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func prototypeEnvironment(t *testing.T) []string {
	t.Helper()
	key, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	defer key.Wipe()
	seed, err := key.Seed()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, seed, 0600); err != nil {
		t.Fatal(err)
	}
	return []string{
		layoutSetting + "=scan", natsURLsSetting + "=nats://127.0.0.1:4222", credentialsFileSetting + "=" + path,
		holderSetting + "=replica-a", partitionsSetting + "=2", contextCapSetting + "=8", projectsSetting + "=INFRA",
		cipherURLSetting + "=http://127.0.0.1:8080", cipherTokenFileSetting + "=" + path,
		dispatchURLSetting + "=http://127.0.0.1:8081", dispatchTokenFileSetting + "=" + path,
	}
}

// ENVOY_FANOUT_BATCH is each partition's most decided sources above its committed checkpoint at
// once: unset, 256; a whole number of at least 1 as written; anything else refused, naming the
// setting.
func TestTheBatchSettingBoundsEachPartitionsUnsettledSources(t *testing.T) {
	v, err := readSettings(prototypeEnvironment(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := armConfig(v, nil, nil, nil, nil).Batch; got != 256 {
		t.Fatalf("the arm's Batch with %s unset is %d, want 256", batchSetting, got)
	}
	for _, value := range []string{"1", "3", "4096"} {
		v, err := readSettings(append(prototypeEnvironment(t), batchSetting+"="+value))
		if err != nil {
			t.Fatalf("readSettings with %s=%s: %v", batchSetting, value, err)
		}
		if got := armConfig(v, nil, nil, nil, nil).Batch; strconv.Itoa(got) != value {
			t.Fatalf("the arm's Batch with %s=%s is %d", batchSetting, value, got)
		}
	}
	for _, value := range []string{"", "0", "-1", "1.5", "many", " 4", "4 "} {
		if _, err := readSettings(append(prototypeEnvironment(t), batchSetting+"="+value)); err == nil || !strings.Contains(err.Error(), batchSetting) {
			t.Fatalf("readSettings with %s=%q: %v; want an error naming that setting", batchSetting, value, err)
		}
	}
}

// ENVOY_FANOUT_DISPATCH_URL and ENVOY_FANOUT_DISPATCH_TOKEN_FILE are where partition 0's authority
// writer reads each project's visibility, Dispatch's membership answer, and the projected token it
// presents there, read from its file. Each is required: unset, a URL that is no http or https URL
// with a host, and a file that cannot be read are refused, naming the setting.
func TestTheDispatchSettingsAreWhereAndAsWhomTheWriterReadsEachProjectsVisibility(t *testing.T) {
	records := fanouttest.StartProjectRecords(t)
	records.Set("INFRA", "closing", 4)
	token := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(token, []byte(fanouttest.ProjectRecordsToken), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := readSettings(append(prototypeEnvironment(t), dispatchURLSetting+"="+records.URL, dispatchTokenFileSetting+"="+token))
	if err != nil {
		t.Fatal(err)
	}
	want := protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: 4}
	if got, err := armConfig(v, nil, nil, nil, nil).Authority.Visibility.Visibility(testwait.Context(t), "INFRA"); err != nil || got != want {
		t.Fatalf("the writer's read of INFRA's visibility = %+v, %v; want %+v", got, err, want)
	}
	without := func(name string) []string {
		return slices.DeleteFunc(prototypeEnvironment(t), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
	}
	for _, row := range []struct {
		setting string
		environ []string
	}{
		{dispatchURLSetting, without(dispatchURLSetting)},
		{dispatchURLSetting, append(prototypeEnvironment(t), dispatchURLSetting+"= ")},
		{dispatchURLSetting, append(prototypeEnvironment(t), dispatchURLSetting+"=ftp://dispatch.example")},
		{dispatchURLSetting, append(prototypeEnvironment(t), dispatchURLSetting+"=dispatch.example")},
		{dispatchTokenFileSetting, without(dispatchTokenFileSetting)},
		{dispatchTokenFileSetting, append(prototypeEnvironment(t), dispatchTokenFileSetting+"="+filepath.Join(t.TempDir(), "absent"))},
	} {
		if _, err := readSettings(row.environ); err == nil || !strings.Contains(err.Error(), row.setting) {
			t.Errorf("readSettings of %v: %v; want an error naming %s", row.environ, err, row.setting)
		}
	}
}

// ENVOY_FANOUT_DECISION_TRACE is off or on as written: any other value is refused at start, exit 2,
// naming the setting. Its context has ended before it starts, so a program that took the value
// would drain at once and exit 0.
func TestTheDecisionTraceSettingRefusesAValueOtherThanOffOrOn(t *testing.T) {
	for _, value := range []string{"", "ON", "Off", "true", "1", " on", "on "} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var stdout, stderr bytes.Buffer
		code := run(ctx, nil, append(prototypeEnvironment(t), decisionTraceSetting+"="+value), &stdout, &stderr)
		refused, ok := logtest.LineWhere(logtest.JSONLines(t, stderr.String()), func(line map[string]any) bool {
			return line["msg"] == "fan-out prototype settings refused"
		})
		message, _ := refused["error"].(string)
		if code != 2 || !ok || !strings.Contains(message, decisionTraceSetting) {
			t.Fatalf("the program with %s=%q exited %d, logging:\n%s\nwant exit 2 and a refusal naming that setting", decisionTraceSetting, value, code, stderr.String())
		}
	}
}

// The program exports envoy_unreadable_subject_total at 0 for each stream fan-out's expect-empty
// guard reads, under writer fanout, from its start: its started line, logged before its arm
// contends for anything, carries the series of envoy_fanout's stream, ENVOY_NOTIFICATIONS,
// ENVOY_MAILBOXES and ENVOY_CONTROL at 0, in either layout. Its context has ended before it
// starts, so it drains at once and contends for nothing.
func TestTheProgramExportsEachGuardedStreamsUnreadableSeriesAtZeroAtStart(t *testing.T) {
	want := map[string]any{"KV_" + topology.FanoutStateBucket: float64(0), bus.Stream: float64(0), native.MailboxStream: float64(0), topology.ControlStream: float64(0)}
	for _, layout := range []string{layoutScan, layoutRouter} {
		t.Run(layout, func(t *testing.T) {
			environ := prototypeEnvironment(t)
			environ[0] = layoutSetting + "=" + layout
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, nil, environ, &stdout, &stderr)
			started, ok := logtest.LineWhere(logtest.JSONLines(t, stderr.String()), func(line map[string]any) bool {
				return line["msg"] == "fan-out prototype started"
			})
			if !ok {
				t.Fatalf("the program logged no start (exit %d):\n%s", code, stderr.String())
			}
			series, _ := started[unreadableTotal].(map[string]any)
			if !maps.Equal(series, want) {
				t.Fatalf("the program's started line carries %s %v, want %v", unreadableTotal, started[unreadableTotal], want)
			}
		})
	}
}
