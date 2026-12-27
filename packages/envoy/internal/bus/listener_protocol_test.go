package bus

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var gateBuildTokenPattern = regexp.MustCompile(`^legion@[0-9a-f]{40}$`)

func gateBuildToken(name string) string {
	words := strings.Split(name, " ")
	var token string
	if len(words) > 1 && words[len(words)-1] == "privacy-required" {
		token = words[len(words)-2]
	} else if len(words) > 0 {
		token = words[len(words)-1]
	}
	if gateBuildTokenPattern.MatchString(token) {
		return token
	}
	return ""
}

//nolint:paralleltest // swaps package-level connectionBuild.
func TestListenerProtocolConnectionName(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("stamped build keeps marker before build and privacy-required last", func(t *testing.T) {
		const build = "legion@0123456789abcdef0123456789abcdef01234567"
		previous := connectionBuild
		connectionBuild = func() string { return build }
		t.Cleanup(func() { connectionBuild = previous })

		srv, uri := testnats.Start(t)
		listener, err := Connect([]string{uri}, WithName("envoy-listener pod-1"), WithListenerProtocol(ListenerProtocolFloor))
		if err != nil {
			t.Fatalf("connect listener: %v", err)
		}
		t.Cleanup(listener.Close)
		required, err := Connect([]string{uri}, WithName("envoy-listener pod-1"+PrivacyRequiredSuffix), WithListenerProtocol(ListenerProtocolFloor))
		if err != nil {
			t.Fatalf("connect privacy-required listener: %v", err)
		}
		t.Cleanup(required.Close)
		probe, err := Dial("dispatch-floor-probe", []string{uri}, noEnv, WithListenerProtocol(ListenerProtocolBelowFloor))
		if err != nil {
			t.Fatalf("dial below-floor probe: %v", err)
		}
		t.Cleanup(probe.Close)

		wantListener := "envoy-listener pod-1 listener-protocol@1 " + build
		wantRequired := "envoy-listener pod-1 listener-protocol@1 " + build + " privacy-required"
		wantProbe := "dispatch-floor-probe listener-protocol@0 " + build
		want := []string{wantListener, wantRequired, wantProbe}

		testwait.UntilPolling(t, 50*time.Millisecond, "the server to list every marked connection", func() (string, bool) {
			names := serverConnectionNames(t, srv)
			missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(names, name) })
			return fmt.Sprintf("the server lists %q, missing %q", names, missing), len(missing) == 0
		})

		for _, tc := range []struct {
			name        string
			wantVersion int
			wantPrivacy bool
		}{
			{wantListener, ListenerProtocolFloor, false},
			{wantRequired, ListenerProtocolFloor, true},
			{wantProbe, ListenerProtocolBelowFloor, false},
		} {
			if got := gateBuildToken(tc.name); got != build {
				t.Fatalf("gateBuildToken(%q) = %q, want %q", tc.name, got, build)
			}
			if got := strings.HasSuffix(tc.name, PrivacyRequiredSuffix); got != tc.wantPrivacy {
				t.Fatalf("HasSuffix(%q, PrivacyRequiredSuffix) = %v, want %v", tc.name, got, tc.wantPrivacy)
			}
			version, found, err := ParseListenerProtocol(tc.name)
			if err != nil || !found || version != tc.wantVersion {
				t.Fatalf("ParseListenerProtocol(%q) = (%d, %v, %v), want (%d, true, nil)", tc.name, version, found, err, tc.wantVersion)
			}
		}
	})

	t.Run("unstamped build keeps marker and privacy-required last", func(t *testing.T) {
		previous := connectionBuild
		connectionBuild = func() string { return "" }
		t.Cleanup(func() { connectionBuild = previous })

		srv, uri := testnats.Start(t)
		listener, err := Connect([]string{uri}, WithName("envoy-listener pod-1"), WithListenerProtocol(ListenerProtocolFloor))
		if err != nil {
			t.Fatalf("connect listener: %v", err)
		}
		t.Cleanup(listener.Close)
		required, err := Connect([]string{uri}, WithName("envoy-listener pod-1"+PrivacyRequiredSuffix), WithListenerProtocol(ListenerProtocolFloor))
		if err != nil {
			t.Fatalf("connect privacy-required listener: %v", err)
		}
		t.Cleanup(required.Close)
		probe, err := Dial("dispatch-floor-probe", []string{uri}, noEnv, WithListenerProtocol(ListenerProtocolBelowFloor))
		if err != nil {
			t.Fatalf("dial below-floor probe: %v", err)
		}
		t.Cleanup(probe.Close)

		want := []string{
			"envoy-listener pod-1 listener-protocol@1",
			"envoy-listener pod-1 listener-protocol@1 privacy-required",
			"dispatch-floor-probe listener-protocol@0",
		}
		testwait.UntilPolling(t, 50*time.Millisecond, "the server to list every unstamped marked connection", func() (string, bool) {
			names := serverConnectionNames(t, srv)
			missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(names, name) })
			return fmt.Sprintf("the server lists %q, missing %q", names, missing), len(missing) == 0
		})
	})
}

func TestParseListenerProtocol(t *testing.T) {
	t.Parallel()
	if ListenerProtocolBelowFloor >= ListenerProtocolFloor {
		t.Fatalf("ListenerProtocolBelowFloor (%d) must be below ListenerProtocolFloor (%d)", ListenerProtocolBelowFloor, ListenerProtocolFloor)
	}

	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name        string
		input       string
		wantVersion int
		wantFound   bool
		wantErr     bool
	}{
		{"empty", "", 0, false, false},
		{"unmarked service", "dispatch", 0, false, false},
		{"unmarked service with build", "dispatch " + build, 0, false, false},
		{"unmarked listener with build", "envoy-listener pod-1 " + build, 0, false, false},
		{"unmarked listener with build and privacy-required", "envoy-listener pod-1 " + build + PrivacyRequiredSuffix, 0, false, false},
		{"unmarked plugin", "omp-ses_1 @sjawhar/pi-envoy@21.0.0", 0, false, false},
		{"unmarked non-ASCII UTF-8", "envoy-listener café", 0, false, false},
		{"marked at floor without build", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor), ListenerProtocolFloor, true, false},
		{"marked at floor with build", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor) + " " + build, ListenerProtocolFloor, true, false},
		{"marked at floor with build and privacy-required", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor) + " " + build + PrivacyRequiredSuffix, ListenerProtocolFloor, true, false},
		{"marked at floor with privacy-required and no build", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor) + PrivacyRequiredSuffix, ListenerProtocolFloor, true, false},
		{"marked above floor", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor+1) + " " + build, ListenerProtocolFloor + 1, true, false},
		{"marked multi-digit above floor", "envoy-listener pod-1 " + ListenerProtocolMarker(10), 10, true, false},
		{"marked below floor without build", "dispatch-floor-probe " + ListenerProtocolMarker(ListenerProtocolBelowFloor), ListenerProtocolBelowFloor, true, false},
		{"marked below floor with build", "dispatch-floor-probe " + ListenerProtocolMarker(ListenerProtocolBelowFloor) + " " + build, ListenerProtocolBelowFloor, true, false},
		{"empty version", "envoy-listener pod-1 " + ListenerProtocolPrefix, 0, false, true},
		{"non-numeric version", "envoy-listener pod-1 " + ListenerProtocolPrefix + "abc " + build, 0, false, true},
		{"negative version", "envoy-listener pod-1 " + ListenerProtocolPrefix + "-1", 0, false, true},
		{"plus sign version", "envoy-listener pod-1 " + ListenerProtocolPrefix + "+1", 0, false, true},
		{"leading zero version", "envoy-listener pod-1 " + ListenerProtocolPrefix + "01", 0, false, true},
		{"overflow version", "envoy-listener pod-1 " + ListenerProtocolPrefix + "999999999999999999999999999", 0, false, true},
		{"duplicate distinct markers", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolBelowFloor) + " " + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"duplicate equal markers", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor) + " " + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"newline control char", "envoy-listener pod-1 " + ListenerProtocolMarker(ListenerProtocolFloor) + "\n", 0, false, true},
		{"tab control char", "envoy-listener\tpod-1\t" + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"nul control char", "envoy-listener pod-1\x00" + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"del control char", "envoy-listener pod-1\x7f" + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"invalid UTF-8", "envoy-listener \xff " + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
		{"UTF-8 replacement rune", "envoy-listener \ufffd " + ListenerProtocolMarker(ListenerProtocolFloor), 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			version, found, err := ParseListenerProtocol(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseListenerProtocol(%q) = (%d, %v, nil), want error", tc.input, version, found)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseListenerProtocol(%q) error = %v, want nil", tc.input, err)
			}
			if found != tc.wantFound || version != tc.wantVersion {
				t.Fatalf("ParseListenerProtocol(%q) = (%d, %v), want (%d, %v)", tc.input, version, found, tc.wantVersion, tc.wantFound)
			}
		})
	}
}

type instantDialClock struct{ clock.Clock }

func (instantDialClock) Sleep(context.Context, time.Duration) error { return nil }

func TestDialWithOneTryConnectsOnceWhenRefused(t *testing.T) {
	t.Parallel()
	seed, pub := testnats.User(t)
	srv, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(testnats.StaticUser{
		NKey:      pub,
		Publish:   []string{">"},
		Subscribe: []string{">"},
	}), []string{"-js"}, false)
	noEnv := func(string) (string, bool) { return "", false }
	clk := instantDialClock{clock.Real()}

	countPrefix := func(prefix string) int {
		n := 0
		for _, c := range srv.Connections(t) {
			if strings.HasPrefix(c.Name, prefix) {
				n++
			}
		}
		return n
	}

	t.Run("refused dial with WithOneTry connects once", func(t *testing.T) {
		nc, err := Dial("one-try-probe", []string{uri}, noEnv, WithOneTry(), WithListenerProtocol(ListenerProtocolBelowFloor), WithDialClock(clk))
		if nc != nil {
			nc.Close()
		}
		if !errors.Is(err, nats.ErrAuthorization) {
			t.Fatalf("Dial with WithOneTry err = %v, want ErrAuthorization", err)
		}
		if got := countPrefix("one-try-probe "); got != 1 {
			t.Fatalf("server recorded %d refused connections for one-try-probe, want 1", got)
		}
	})

	t.Run("control: refused dial without WithOneTry retries", func(t *testing.T) {
		nc, err := Dial("multi-try-probe", []string{uri}, noEnv, WithListenerProtocol(ListenerProtocolBelowFloor), WithDialClock(clk))
		if nc != nil {
			nc.Close()
		}
		if !errors.Is(err, nats.ErrAuthorization) {
			t.Fatalf("Dial without WithOneTry err = %v, want ErrAuthorization", err)
		}
		if got := countPrefix("multi-try-probe "); got != connectTries {
			t.Fatalf("server recorded %d refused connections for multi-try-probe, want %d", got, connectTries)
		}
	})

	t.Run("admitted dial with WithOneTry disables reconnect", func(t *testing.T) {
		env := func(key string) (string, bool) {
			if key == NkeySeedEnvVar {
				return seed, true
			}
			return "", false
		}
		nc, err := Dial("one-try-admitted", []string{uri}, env, WithOneTry(), WithDialClock(clk))
		if err != nil {
			t.Fatalf("admitted Dial with WithOneTry: %v", err)
		}
		defer nc.Close()
		if nc.Opts.AllowReconnect {
			t.Fatal("WithOneTry left AllowReconnect enabled")
		}
	})
}
