package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener serves sessions alone: webhook intake's receiver serves the webhook routes, and its
// processor writes the CI store and publishes each settlement. These tests start the built
// listener at the settings that mounted the routes and opened the store, and read what it serves
// and what it leaves on NATS.

// intakeApartSecret is the value of each webhook secret these tests set. Nothing is signed with it:
// a start that reads a webhook route's settings requires the route's secret.
const intakeApartSecret = "intake-apart-secret"

// webhookRouteSettings are the settings that mounted both webhook routes on the listener, opened
// its CI store and ran its CI summary loop: ENVOY_WEBHOOKS naming GitHub and Slack, the secret
// GitHub's deliveries are signed with, the verdict App the GitHub route reads, and the secret
// Slack's are signed with.
var webhookRouteSettings = []string{
	"ENVOY_WEBHOOKS=github,slack",
	"ENVOY_GITHUB_WEBHOOK_SECRET=" + intakeApartSecret,
	"ENVOY_VERDICT_APP_ID=1",
	"ENVOY_SLACK_SIGNING_SECRET=" + intakeApartSecret,
}

// listenerListening is the record the listener writes once it serves its port.
const listenerListening = `"msg":"envoy-listener listening"`

// reachedOrExited waits for the listener to log line, which says its start got that far, or to
// exit, and reports whether it exited without logging line.
func reachedOrExited(t *testing.T, listener *listenerProcess, line string) bool {
	t.Helper()
	exited := false
	testwait.Until(t, "the listener to log "+line+" or to exit", func() (string, bool) {
		output := listener.Output.String()
		if strings.Contains(output, line) {
			return output, true
		}
		select {
		case <-listener.Exited:
			// Exited closes only once the output is whole, so this read is final.
			exited = !strings.Contains(listener.Output.String(), line)
			return output, true
		default:
			return output, false
		}
	})
	return exited
}

// The listener serves no webhook route: /webhook/github and /webhook/slack answer 404 on it,
// whatever its settings. One start is at the settings that mounted both routes
// (webhookRouteSettings): it either refuses its start, exiting non-zero before it serves, which
// TestTheListenerRefusesTheWebhookSettingAtItsStart holds to its line, or serves and answers 404
// on each path. The other is at no webhook setting, and serves and answers 404 on each path. Each
// delivery is posted unsigned, which a mounted route answers 400, 401 or, while the bus opens, 503,
// and never 404. The control is /livez, which every serving listener answers 204, so a 404 is each
// path's own answer.
func TestTheListenerServesNoWebhookRoute(t *testing.T) {
	t.Parallel()
	binary := promptListenerBinary(t)
	for _, row := range []struct {
		name, machineID string
		settings        []string
		mayRefuse       bool
	}{
		{"at the settings that mounted both webhook routes", "no-webhook-route-settings", webhookRouteSettings, true},
		{"at no webhook setting", "no-webhook-route-unset", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := startListenerProcess(t, binary, testnats.URL(t), row.machineID, row.settings...)
			if reachedOrExited(t, listener, listenerListening) {
				output := listener.Output.String()
				if !row.mayRefuse {
					t.Fatalf("the listener exited before it served, with %s:\n%s", listener.Cmd.ProcessState, output)
				}
				if listener.Cmd.ProcessState.ExitCode() == 0 {
					t.Fatalf("the listener exited 0 before it served, which is no refusal of its start:\n%s", output)
				}
				return
			}
			if status, answer := callListener(t, listener.port, http.MethodGet, "/livez", ""); status != http.StatusNoContent {
				t.Fatalf("GET /livez answered %d %q, want 204: the listener does not serve, so no 404 below is a path's own\n%s", status, answer, listener.Output.String())
			}
			for _, path := range []string{"/webhook/github", "/webhook/slack"} {
				if status, answer := callListener(t, listener.port, http.MethodPost, path, "{}"); status != http.StatusNotFound {
					t.Errorf("POST %s answered %d %q, want 404: the listener serves the webhook route", path, status, strings.TrimSpace(answer))
				}
			}
		})
	}
}

// intakeTookTheRoutes reports whether line is the refusal of ENVOY_WEBHOOKS: it names the setting,
// and webhook intake, which serves the routes the setting mounted.
func intakeTookTheRoutes(line string) bool {
	return strings.Contains(line, "ENVOY_WEBHOOKS") && strings.Contains(strings.ToLower(line), "intake")
}

// The listener refuses to start beside ENVOY_WEBHOOKS: a start that names either provider, with
// the secrets that provider reads set beside it, exits non-zero before it serves, with a line that
// names ENVOY_WEBHOOKS and says webhook intake took its routes (intakeTookTheRoutes). An operator
// who carries the setting over learns at the start that its routes moved, rather than from
// deliveries no listener answers. NATS here refuses every connection, so nothing but a setting
// ends the start before it serves: a listener that takes the setting logs that it listens first,
// and the row fails there.
func TestTheListenerRefusesTheWebhookSettingAtItsStart(t *testing.T) {
	t.Parallel()
	binary := promptListenerBinary(t)
	for _, row := range []struct {
		provider string
		settings []string
	}{
		{"github", []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + intakeApartSecret, "ENVOY_VERDICT_APP_ID=1"}},
		{"slack", []string{"ENVOY_WEBHOOKS=slack", "ENVOY_SLACK_SIGNING_SECRET=" + intakeApartSecret}},
	} {
		t.Run(row.provider, func(t *testing.T) {
			t.Parallel()
			listener := startListenerProcessAsIs(t, binary, "nats://"+testport.Refused(t), "webhook-setting-"+row.provider, row.settings...)
			if !reachedOrExited(t, listener, listenerListening) {
				t.Fatalf("the listener started at %s and serves: it takes ENVOY_WEBHOOKS rather than refusing its start beside it\n%s",
					strings.Join(row.settings, " "), listener.Output.String())
			}
			output := listener.Output.String()
			if listener.Cmd.ProcessState.ExitCode() == 0 {
				t.Errorf("the refused start exited 0, want non-zero:\n%s", output)
			}
			if !slices.ContainsFunc(strings.Split(output, "\n"), intakeTookTheRoutes) {
				t.Errorf("no line of the refused start names ENVOY_WEBHOOKS and says webhook intake took its routes:\n%s", output)
			}
		})
	}
}

// The listener opens no CI store and runs no CI summary loop: webhook intake's processor is the
// store's one writer and publishes each settlement. Each row starts the listener at the settings
// that opened the store and ran the loop (webhookRouteSettings), on a server of its own, and waits
// for it to exit or to log its legacy-subjects line, which it logs just after it starts the loop
// (startLegacySubjectsLog); either way the start has left the CI store as it found it. On a server
// with no CI bucket, the start creates none. On a server whose CI bucket holds a record that any
// summary loop settles at its first pass (seedDueCIRecord), the start puts no consumer on the
// bucket's stream, which a store's watch of the bucket would be, publishes no settlement, and
// leaves the record at its first revision.
func TestTheListenerOpensNoCIStore(t *testing.T) {
	t.Parallel()
	binary := promptListenerBinary(t)
	ciBucketStream := "KV_" + bus.CIStateBucket
	legacySubjects := `"msg":"` + legacySubjectsLogLine + `"`
	t.Run("on a server with no CI bucket", func(t *testing.T) {
		t.Parallel()
		client := setupTestNATS(t)
		// present reports whether the server holds the CI store's bucket, and fails the row on a
		// read that answers neither way.
		present := func() bool {
			t.Helper()
			_, err := client.JS().StreamInfo(ciBucketStream)
			if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("read %s: %v", ciBucketStream, err)
			}
			return err == nil
		}
		if present() {
			t.Fatalf("the server holds %s before the listener starts, so this row reads nothing", ciBucketStream)
		}
		listener := startListenerProcess(t, binary, client.Conn.ConnectedUrl(), "no-ci-store-bucket", webhookRouteSettings...)
		reachedOrExited(t, listener, legacySubjects)
		if present() {
			t.Fatalf("the listener's start left %s, the CI store's bucket, on the server: it opens the CI store\n%s",
				ciBucketStream, listener.Output.String())
		}
	})
	t.Run("on a server whose CI bucket holds a due record", func(t *testing.T) {
		t.Parallel()
		client := setupTestNATS(t)
		kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))
		listener := startListenerProcess(t, binary, client.Conn.ConnectedUrl(), "no-ci-store-seeded", webhookRouteSettings...)
		reachedOrExited(t, listener, legacySubjects)
		consumers := 0
		for range client.JS().ConsumerNames(ciBucketStream) {
			consumers++
		}
		if consumers != 0 {
			t.Errorf("%s has %d consumers once the listener started: it watches the CI bucket, so it opened the CI store", ciBucketStream, consumers)
		}
		if _, settled := ciSettlement(t, client); settled {
			t.Errorf("the listener published a settlement on %s: it runs the CI summary loop", ciChecksSubject)
		}
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read the seeded CI record: %v", err)
		}
		if entry.Revision() != 1 {
			t.Errorf("the seeded CI record is at revision %d, want 1: the listener wrote it", entry.Revision())
		}
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
}
