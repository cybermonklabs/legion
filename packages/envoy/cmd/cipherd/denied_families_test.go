//go:build unix

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func protectedCaptures() []string {
	var captures []string
	for _, family := range natsgrant.ProtectedFamilies() {
		captures = append(captures, family.Capture)
	}
	slices.Sort(captures)
	return captures
}

func TestDeniedFamiliesRecord(t *testing.T) {
	const notice = "notifications.envoy.notice.>"
	for _, c := range []struct {
		name   string
		narrow bool
		want   []string
	}{
		{"this binary's own grants", false, protectedCaptures()},
		{"a grant whose deny of one family is narrower", true, slices.DeleteFunc(protectedCaptures(), func(capture string) bool { return capture == notice })},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.narrow {
				inputs := deniedFamiliesInputs
				t.Cleanup(func() { deniedFamiliesInputs = inputs })
				deniedFamiliesInputs = func() ([]natsgrant.ProtectedFamily, []natsgrant.Builder) {
					families, builders := inputs()
					for _, builder := range builders {
						if index := slices.Index(builder.Grant.PublishDeny, notice); index >= 0 {
							builder.Grant.PublishDeny[index] = "notifications.envoy.notice._.*"
						}
					}
					return families, builders
				}
			}
			synctest.Test(t, func(t *testing.T) {
				var log logtest.Buffer
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				go recordDeniedFamilies(ctx, clock.Real(), slog.New(logging.NewCloudHandler(&log)))
				read := 0
				for minute := range 3 {
					synctest.Wait()
					written := log.String()
					if records := recordsWith(written, "auth service denied families", nil); len(records) != minute+1 {
						t.Fatalf("%d records at minute %d, want one at the start and one each minute", len(records), minute)
					}
					older := strings.Repeat(`{"message":"auth service denied families","denied_families":["old"]}`+"\n", minute)
					if got := natsgrant.ParseDeniedFamilies([]byte(older + written[read:])); !slices.Equal(got, c.want) {
						t.Fatalf("the record at minute %d names %q, want %q", minute, got, c.want)
					}
					read = len(written)
					testwait.Idle(t, time.Minute-time.Nanosecond, "the recorder's own timer writes the next record a nanosecond after this span")
					if early := log.String()[read:]; early != "" {
						t.Fatalf("the recorder wrote %q between minute %d and the next, want nothing", early, minute)
					}
					testwait.Idle(t, time.Nanosecond, "the recorder's own timer writes the next record at the end of this span")
				}
			})
		})
	}

	t.Run("the line", func(t *testing.T) {
		for _, c := range []struct {
			denied []string
			want   string
		}{
			{[]string{"notifications.envoy.b.*", "notifications.envoy.a.>"}, `"severity":"INFO","message":"auth service denied families","denied_families":["notifications.envoy.a.>","notifications.envoy.b.*"]}` + "\n"},
			{nil, `"severity":"INFO","message":"auth service denied families","denied_families":[]}` + "\n"},
		} {
			var log bytes.Buffer
			writeDeniedFamilies(slog.New(logging.NewCloudHandler(&log)), c.denied)
			if stamp, rest, _ := strings.Cut(log.String(), ","); !strings.HasPrefix(stamp, `{"time":"`) || rest != c.want {
				t.Errorf("the line is %s, want its time and then %s", log.String(), c.want)
			}
		}
	})

	t.Run("the parser", func(t *testing.T) {
		const (
			older = `{"time":"2026-01-02T03:04:05Z","severity":"INFO","message":"auth service denied families","denied_families":["a","b"]}` + "\n"
			newer = `{"time":"2026-01-02T03:05:05Z","severity":"INFO","message":"auth service denied families","denied_families":["a"]}` + "\n"
			none  = `{"time":"2026-01-02T03:06:05Z","severity":"INFO","message":"auth service denied families","denied_families":[]}` + "\n"
			other = "a line that is no JSON\n" + `{"message":"NATS auth service","denied_families":["c"]}` + "\n" +
				`{"msg":"auth service denied families","denied_families":["d"]}` + "\n" +
				`{"message":"broker: request","text":"auth service denied families"}` + "\n"
		)
		for _, c := range []struct {
			name, log string
			want      []string
		}{
			{"one record among other lines", other + older + other, []string{"a", "b"}},
			{"the newer of two", older + other + newer + other, []string{"a"}},
			{"a newer record that denies none", older + none, []string{}},
			{"a last line cut short", older + newer[:len(newer)/2], []string{"a", "b"}},
			{"no record", other, []string{}},
			{"no log", "", []string{}},
		} {
			if got := natsgrant.ParseDeniedFamilies([]byte(c.log)); got == nil || !slices.Equal(got, c.want) {
				t.Errorf("%s: %q, want %q", c.name, got, c.want)
			}
		}
	})

	t.Run("a broker that runs the auth service", func(t *testing.T) {
		keys := testnats.NewCalloutKeys(t)
		a, b := oidctest.New(t), oidctest.New(t)
		a.PublishKey(t, "example-a")
		b.PublishKey(t, "example-b")
		broker := startBroker(t, brokerOptions{Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b),
			append(calloutSeedEnv(t, keys),
				"BROKER_NATS_URLS="+testnats.StartWithCallout(t, keys),
				"BROKER_NATS_SERVICES=daemon/-/*=system:serviceaccount:example-ns:example-daemon",
				"BROKER_NATS_K8S_AUDIENCE="+namedNATSAudience,
			)...)})
		broker.AwaitRecord(t, natsgrant.DeniedFamiliesRecordMessage, nil)
		if got := natsgrant.ParseDeniedFamilies([]byte(broker.Log())); !slices.Equal(got, protectedCaptures()) {
			t.Errorf("the broker's log names %q, want %q", got, protectedCaptures())
		}
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+broker.Addr+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
			t.Errorf("GET /healthz answered %d %s, want 200 with the status alone", response.StatusCode, body)
		}
	})
}
