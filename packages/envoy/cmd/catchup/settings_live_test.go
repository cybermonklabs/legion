//go:build natslive

package main

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// startBound is how long a start that its settings do not refuse runs before the test stops it.
// A refusal comes before the program listens or dials, far within it; a start its settings let
// through stops sooner, at the health port validSettings holds.
const startBound = 30 * time.Second

// unset is a malformed case that leaves its setting out of the environment.
const unset = "\x00unset"

// pastEveryWindow is the longest Go duration in whole seconds: Q + 2S + D + 1 minute with Q or D
// at it, or a context operation's wait beside two landing waits at it, passes time.Duration's range.
const pastEveryWindow = "2562047h47m16s"

// credentialHealthURL is a Dispatch health address that carries a user and a password, which the
// setting refuses without logging them. It is built, not written out, because the repository's
// pre-push check refuses a URL literal that holds a password.
var credentialHealthURL = (&url.URL{Scheme: "http", User: url.UserPassword("operator", "hunter2"), Host: "dispatch.internal.example", Path: "/healthz"}).String()

// malformed is each row's cases that stop the start naming the row: values its rule refuses, and
// for a required row its absence.
var malformed = map[string][]string{
	catchup.NATSURLsSetting:           {unset, "", " , ", "nats://127.0.0.1:99999", "http://127.0.0.1:4222", "nats://user@127.0.0.1:4222/@path"},
	catchup.IdentitySetting:           {unset, "", "catchup.rig", "catchup-*", "catchup rig"},
	catchup.NATSTokenFileSetting:      {unset, "", "/nonexistent/catchup-token", "<an empty file>"},
	catchup.HealthPortSetting:         {"", "0", "65536", "99999", "-1", "http"},
	catchup.ContextCapSetting:         {unset, "", "0", "1", "-2", "two", "+3", " 4", "65"},
	catchup.ReadBoundSetting:          {"", "5", "slow", "999ms", pastEveryWindow},
	catchup.MaxQueueAgeSetting:        {"", "300", "long", "999ms", pastEveryWindow},
	catchup.ResponseThresholdSetting:  {"", "1800", "never", "999ms", "21m"},
	catchup.PageBytesSetting:          {"", "0", "-1", "lots", "1e6"},
	catchup.DrainLimitSetting:         {"", "30", "forever", "999ms", "44s"},
	bus.SenderMessagesPerMinuteEnvVar: {"-1", "60001", "many", "1.5"},
	bus.SenderMessageBurstEnvVar:      {"0", "-3", "burst"},
	catchup.LandingWaitSetting:        {"", "0s", "-1s", "soon", pastEveryWindow},
	catchup.RequestTimeSetting:        {"", "0s", "-1s", "soon", "29s", "39s", "61s", pastEveryWindow},
	catchup.DispatchHealthURLSetting:  {"", "dispatch.internal.example:8766/healthz", "ftp://dispatch.internal.example/healthz", "http:///healthz", "http://:8766/healthz", "http://dispatch.internal.example:0/healthz", "http://dispatch.internal.example:65536/healthz", credentialHealthURL},
	catchup.FollowsRateSetting:        {"0", "-1", "two"},
}

// Every row of the table has a malformed case, and each case stops the start before it listens or
// dials, exiting 2 with a log line that names the row's setting. The table's own rows decide what
// the test walks, so a row added with no case fails here by name.
func TestEverySettingRefusesAMalformedValueByName(t *testing.T) {
	rows := map[string]bool{}
	for _, row := range catchup.Settings() {
		rows[row.Name] = true
		cases, ok := malformed[row.Name]
		if !ok || len(cases) == 0 {
			t.Errorf("the setting %s has no malformed case that stops the start", row.Name)
			continue
		}
		for _, value := range cases {
			label := value
			if value == unset {
				label = "unset"
			}
			t.Run(row.Name+"="+label, func(t *testing.T) {
				environ := validSettings(t)
				switch {
				case value == unset:
					delete(environ, row.Name)
				case value == "<an empty file>":
					environ[row.Name] = writeFile(t, "empty-token", "")
				case row.Name == bus.SenderMessageBurstEnvVar:
					environ[bus.SenderMessagesPerMinuteEnvVar] = "60"
					environ[row.Name] = value
				default:
					environ[row.Name] = value
				}
				code, logged := start(t, environ)
				if code != 2 || !strings.Contains(logged, row.Name) {
					t.Errorf("the start with %s %s exited %d, logging %q; want 2 and a line naming %s", row.Name, label, code, logged, row.Name)
				}
				if path := environ[row.Name]; row.Name == catchup.NATSTokenFileSetting && path != "" && strings.Contains(logged, path) {
					t.Errorf("the refusal of %s %s printed the file's path %s: %q", row.Name, label, path, logged)
				}
				if row.Name == catchup.DispatchHealthURLSetting && strings.Contains(logged, "hunter2") {
					t.Errorf("the refusal of %s %s printed the address's password: %q", row.Name, label, logged)
				}
			})
		}
	}
	for name := range malformed {
		if !rows[name] {
			t.Errorf("malformed names %s, which is no row of the table", name)
		}
	}
	t.Run("a burst beside no rate", func(t *testing.T) {
		environ := validSettings(t)
		environ[bus.SenderMessageBurstEnvVar] = "5"
		if code, logged := start(t, environ); code != 2 || !strings.Contains(logged, bus.SenderMessageBurstEnvVar) {
			t.Errorf("the start with a burst and no rate exited %d, logging %q; want 2 and a line naming %s", code, logged, bus.SenderMessageBurstEnvVar)
		}
	})
}

func TestTheQueueBoundsRefuseAResponseThresholdAtTheirSum(t *testing.T) {
	environ := validSettings(t)
	environ[catchup.MaxQueueAgeSetting] = "2m"
	environ[catchup.ReadBoundSetting] = "4m"
	environ[catchup.ResponseThresholdSetting] = "17m"
	code, logged := start(t, environ)
	if code != 2 {
		t.Errorf("the start with R at Q + 2S + D + 1m exited %d, logging %q; want 2", code, logged)
	}
	for _, name := range []string{catchup.MaxQueueAgeSetting, catchup.ReadBoundSetting, catchup.ResponseThresholdSetting} {
		if !strings.Contains(logged, name) {
			t.Errorf("the refusal of R at Q + 2S + D + 1m logged %q, which does not name %s", logged, name)
		}
	}

	environ[catchup.ResponseThresholdSetting] = "17m1s"
	if values, err := catchup.ReadSettings(environList(environ)); err != nil || values.ResponseThreshold != 17*time.Minute+time.Second {
		t.Errorf("the settings with R a second above Q + 2S + D + 1m read as %+v (%v), want R 17m1s", values, err)
	}

	values, err := catchup.ReadSettings(environList(validSettings(t)))
	if err != nil {
		t.Fatalf("the settings with every default: %v", err)
	}
	if values.MaxQueueAge != 5*time.Minute || values.ReadBound != 5*time.Minute || values.ResponseThreshold != 30*time.Minute {
		t.Errorf("the defaults read as Q %s, D %s, R %s; want 5m, 5m and 30m", values.MaxQueueAge, values.ReadBound, values.ResponseThreshold)
	}
}

// The program reads no setting of S, the bound on a replica's clock against the NATS servers': S is
// the contracts' ClockSkewBound, 5 minutes, whatever ENVOY_CATCHUP_CLOCK_SKEW holds. Beside an
// ENVOY_CATCHUP_CLOCK_SKEW of 1m and Q and D of 5 minutes, an R of 21 minutes is Q + 2S + D +
// 1 minute, so the built program exits 2 naming R's setting before it listens; one a second above
// it starts and is healthy once its stores exist.
func TestAClockSkewSettingMovesNoBound(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	environ := func(threshold string) []string {
		return catchuptest.Environ(t, cluster, "ENVOY_CATCHUP_CLOCK_SKEW=1m", catchup.MaxQueueAgeSetting+"=5m",
			catchup.ReadBoundSetting+"=5m", catchup.ResponseThresholdSetting+"="+threshold)
	}

	cmd := exec.Command(binary)
	cmd.Env = append(environ("21m"), catchup.HealthPortSetting+"="+strconv.Itoa(freePort(t)))
	refused := cmdtest.Start(t, name, cmd)
	const listening = `"msg":"catch-up started"`
	if testwait.Until(t, name+" under R 21m to exit or to listen on its health port", func() (bool, bool) {
		select {
		case <-refused.Exited:
			return strings.Contains(refused.Output.String(), listening), true
		default:
			started := strings.Contains(refused.Output.String(), listening)
			return started, started
		}
	}) {
		t.Fatalf("%s under ENVOY_CATCHUP_CLOCK_SKEW 1m, Q and D 5m and R 21m took its settings, logging:\n%s\nwant exit 2 naming %s, since Q + 2 × 5m + D + 1m is 21m", name, refused.Output.String(), catchup.ResponseThresholdSetting)
	}
	if code, logged := refused.Cmd.ProcessState.ExitCode(), refused.Output.String(); code != 2 || !errorNames(t, logged, catchup.ResponseThresholdSetting) {
		t.Errorf("%s under ENVOY_CATCHUP_CLOCK_SKEW 1m, Q and D 5m and R 21m exited %d, logging:\n%s\nwant 2 and an error line naming %s", name, code, logged, catchup.ResponseThresholdSetting)
	}

	catchuptest.CreateStores(t, cluster)
	p := startProgram(t, binary, environ("21m1s"))
	healthy, running := p.waitHealth(t, name+" under R 21m1s to report it is healthy, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("%s under R 21m1s ended or reports %+v, logging:\n%s\nwant it healthy", name, healthy, p.Output.String())
	}
	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("%s ended %v after its SIGTERM, logging:\n%s\nwant exit 0", name, status, p.Output.String())
	}
}

// The context cap is a whole number from 2 to 64, the largest cap at which the slot record's
// largest legal case is asserted: 64 reads and the service takes it, 1 and 65 are refused naming
// the setting by the settings reader and by New, and 64 is at most native.SessionContextsMaxIDs, the
// most context ids one Envoy-Session-Contexts value holds, so one cap serves catch-up and fan-out.
func TestTheContextCapIsTwoToSixtyFour(t *testing.T) {
	const most = 64
	if most > native.SessionContextsMaxIDs {
		t.Errorf("the context cap's bound %d is past native.SessionContextsMaxIDs = %d", most, native.SessionContextsMaxIDs)
	}
	environ := validSettings(t)
	environ[catchup.ContextCapSetting] = strconv.Itoa(most)
	values, err := catchup.ReadSettings(environList(environ))
	if err != nil || values.ContextCap != most {
		t.Fatalf("a context cap of %d read as %d (%v), want %d", most, values.ContextCap, err, most)
	}
	if _, err := catchup.New(serviceConfig(values, nil)); err != nil {
		t.Fatalf("the service refused a context cap of %d: %v", most, err)
	}
	for _, refused := range []int{1, most + 1} {
		environ[catchup.ContextCapSetting] = strconv.Itoa(refused)
		if _, err := catchup.ReadSettings(environList(environ)); err == nil || !strings.Contains(err.Error(), catchup.ContextCapSetting) {
			t.Errorf("the settings reader took a context cap of %d with %v, want a refusal naming %s", refused, err, catchup.ContextCapSetting)
		}
		over := values
		over.ContextCap = refused
		if _, err := catchup.New(serviceConfig(over, nil)); err == nil || !strings.Contains(err.Error(), catchup.ContextCapSetting) {
			t.Errorf("the service took a context cap of %d with %v, want a refusal naming %s", refused, err, catchup.ContextCapSetting)
		}
	}
}

// validSettings is the program's environment with every required setting valid and every other
// left at its default but the health port: the NATS servers' address and the health port are each
// a loopback port the test holds bound (testport.Refused), so a start its settings let through
// fails at its health listener at once, rather than serving or dialling anything.
func validSettings(t *testing.T) map[string]string {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatalf("read the held health port: %v", err)
	}
	return map[string]string{
		catchup.NATSURLsSetting:      "nats://" + testport.Refused(t),
		catchup.IdentitySetting:      "catchup-test",
		catchup.NATSTokenFileSetting: writeFile(t, "token", "a.projected.token"),
		catchup.HealthPortSetting:    port,
		catchup.ContextCapSetting:    "2",
	}
}

// writeFile writes contents to a file of the test's own and answers its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// environList is environ as os.Environ writes the environment.
func environList(environ map[string]string) []string {
	list := make([]string, 0, len(environ))
	for name, value := range environ {
		list = append(list, name+"="+value)
	}
	return list
}

// start runs the program with environ and no argument, stopping it after startBound, and answers
// its exit code and what it logged.
func start(t *testing.T, environ map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startBound)
	defer cancel()
	var stdout, stderr strings.Builder
	code := run(ctx, nil, environList(environ), &stdout, &stderr)
	return code, stderr.String()
}

func TestRequestTimeBoundsAreCheckedByTheReaderAndConstructor(t *testing.T) {
	environ := validSettings(t)
	values, err := catchup.ReadSettings(environList(environ))
	if err != nil || values.RequestTime != 40*time.Second || values.DrainLimit != 45*time.Second {
		t.Fatalf("default request_time = %s and drain limit = %s, %v, want 40s and 45s", values.RequestTime, values.DrainLimit, err)
	}
	for _, row := range []struct{ request, drain time.Duration }{
		{40 * time.Second, 45 * time.Second},
		{60 * time.Second, 65 * time.Second},
	} {
		environ[catchup.RequestTimeSetting] = row.request.String()
		environ[catchup.DrainLimitSetting] = row.drain.String()
		if _, err := catchup.ReadSettings(environList(environ)); err != nil {
			t.Errorf("reader refused request_time %s beside drain limit %s: %v", row.request, row.drain, err)
		}
		valid := values
		valid.RequestTime, valid.DrainLimit = row.request, row.drain
		if _, err := catchup.New(serviceConfig(valid, nil)); err != nil {
			t.Errorf("constructor refused request_time %s beside drain limit %s: %v", row.request, row.drain, err)
		}
	}
	for _, row := range []struct{ request, landing, drain time.Duration }{
		{61 * time.Second, 10 * time.Second, 66 * time.Second},
		{39 * time.Second, 10 * time.Second, 45 * time.Second},
		{29 * time.Second, 10 * time.Second, 45 * time.Second},
		{40 * time.Second, 40 * time.Second, 45 * time.Second},
		{39 * time.Second, 40 * time.Second, 45 * time.Second},
	} {
		environ[catchup.RequestTimeSetting] = row.request.String()
		environ[catchup.LandingWaitSetting] = row.landing.String()
		environ[catchup.DrainLimitSetting] = row.drain.String()
		if _, err := catchup.ReadSettings(environList(environ)); err == nil || !strings.Contains(err.Error(), catchup.RequestTimeSetting) {
			t.Errorf("reader took request_time %s beside landing_wait %s and drain limit %s: %v", row.request, row.landing, row.drain, err)
		}
		invalid := values
		invalid.RequestTime, invalid.LandingWait, invalid.DrainLimit = row.request, row.landing, row.drain
		if _, err := catchup.New(serviceConfig(invalid, nil)); err == nil || !strings.Contains(err.Error(), catchup.RequestTimeSetting) {
			t.Errorf("constructor took request_time %s beside landing_wait %s and drain limit %s: %v", row.request, row.landing, row.drain, err)
		}
	}
	namesBoth := func(err error) bool {
		return strings.Contains(err.Error(), catchup.DrainLimitSetting) && strings.Contains(err.Error(), catchup.RequestTimeSetting)
	}
	for _, row := range []struct{ request, drain time.Duration }{
		{40 * time.Second, 44 * time.Second},
		{41 * time.Second, 45 * time.Second},
		{60 * time.Second, 45 * time.Second},
	} {
		environ := validSettings(t)
		environ[catchup.RequestTimeSetting] = row.request.String()
		environ[catchup.DrainLimitSetting] = row.drain.String()
		if _, err := catchup.ReadSettings(environList(environ)); err == nil || !namesBoth(err) {
			t.Errorf("reader took drain limit %s beside request_time %s: %v, want a refusal naming %s and %s", row.drain, row.request, err, catchup.DrainLimitSetting, catchup.RequestTimeSetting)
		}
		invalid := values
		invalid.RequestTime, invalid.DrainLimit = row.request, row.drain
		if _, err := catchup.New(serviceConfig(invalid, nil)); err == nil || !namesBoth(err) {
			t.Errorf("constructor took drain limit %s beside request_time %s: %v, want a refusal naming %s and %s", row.drain, row.request, err, catchup.DrainLimitSetting, catchup.RequestTimeSetting)
		}
	}
}

func TestTheProductionReadBoundRefusesTwentySecondsAndAcceptsTwentyOne(t *testing.T) {
	plain := cmdtest.Build(t, name)
	for _, value := range []string{"1s", "20s"} {
		t.Run("refuses_"+value, func(t *testing.T) {
			environ := validSettings(t)
			environ[catchup.ReadBoundSetting] = value
			environ[TestTimeDivisorEnv] = "100"
			if code, logged := runProgram(t, plain, environList(environ)); code != 2 || !errorNames(t, logged, catchup.ReadBoundSetting) {
				t.Fatalf("production read bound %s exited %d, logging:\n%s\nwant settings exit 2 naming %s", value, code, logged, catchup.ReadBoundSetting)
			}
		})
	}
	environ := validSettings(t)
	delete(environ, catchup.HealthPortSetting)
	environ[catchup.ReadBoundSetting] = "21s"
	p := startProgram(t, plain, environList(environ))
	if code, _ := p.health(t, "/healthz"); code != http.StatusOK {
		t.Fatalf("production with read bound 21s answers /healthz %d, want 200", code)
	}
	p.signal(t, syscall.SIGTERM)
	_, status := p.exited(t, "SIGTERM after accepting read bound 21s")
	if status.ExitStatus() != 0 {
		t.Fatalf("production with read bound 21s exited %v:\n%s", status, p.Output.String())
	}
}

func TestTheNatsliveBuildKeepsTheOneSecondReadBound(t *testing.T) {
	tagged := cmdtest.Build(t, name, "natslive")
	environ := validSettings(t)
	delete(environ, catchup.HealthPortSetting)
	environ[catchup.ReadBoundSetting] = "1s"
	p := startProgram(t, tagged, environList(environ))
	if code, _ := p.health(t, "/healthz"); code != http.StatusOK {
		t.Fatalf("natslive with read bound 1s answers /healthz %d, want 200", code)
	}
	p.signal(t, syscall.SIGTERM)
	_, status := p.exited(t, "SIGTERM after accepting test read bound 1s")
	if status.ExitStatus() != 0 {
		t.Fatalf("natslive with read bound 1s exited %v:\n%s", status, p.Output.String())
	}
}

func TestTheProductionResponseThresholdIsAtMostOneHour(t *testing.T) {
	binary := cmdtest.Build(t, name)
	for _, row := range []struct{ queue, reads, threshold string }{
		{"5m", "5m", "1h1s"},
		{"50m", "20m", "90m"},
	} {
		t.Run("refuses_"+row.threshold, func(t *testing.T) {
			environ := validSettings(t)
			environ[catchup.MaxQueueAgeSetting] = row.queue
			environ[catchup.ReadBoundSetting] = row.reads
			environ[catchup.ResponseThresholdSetting] = row.threshold
			code, logged := runProgram(t, binary, environList(environ))
			if code != 2 || !errorNames(t, logged, catchup.ResponseThresholdSetting) {
				t.Fatalf("production with Q %s, D %s and R %s exited %d, logging:\n%s\nwant settings exit 2 naming %s", row.queue, row.reads, row.threshold, code, logged, catchup.ResponseThresholdSetting)
			}
		})
	}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: time.Hour})
	catchuptest.CreateStores(t, cluster)
	p := startProgram(t, binary, catchuptest.Environ(t, cluster, catchup.ResponseThresholdSetting+"=1h"))
	health, running := p.waitHealth(t, name+" under R 1h to become healthy or refuse to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("production with R 1h and the defaults ended or reports %+v, logging:\n%s\nwant it healthy", health, p.Output.String())
	}
	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "SIGTERM after accepting R 1h"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("production with R 1h ended %v after SIGTERM, logging:\n%s\nwant exit 0", status, p.Output.String())
	}
}
