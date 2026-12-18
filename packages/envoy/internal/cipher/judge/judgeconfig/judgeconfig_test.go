package judgeconfig

import (
	"strings"
	"testing"
)

// replayEnv is every setting replay needs, set.
func replayEnv() map[string]string {
	return map[string]string{
		ModelURLSetting: "https://model.example", ModelSetting: "claude-example", ModelAudienceSetting: "https://model.example",
		DispatchURLSetting: "https://dispatch.example", DispatchTokenFileSetting: "/var/run/dispatch/token",
		BrokerURLSetting: "https://broker.example", ReviewTokenFileSetting: "/var/run/review/token",
	}
}

// TestLoadReplayReadsEachSetting: replay's settings are read as given, the protocol defaulting to
// anthropic-messages; a missing setting, a URL of no scheme, a protocol outside the four and an
// account that is no user-managed service account are each refused, naming the setting.
func TestLoadReplayReadsEachSetting(t *testing.T) {
	t.Parallel()
	got, err := LoadReplay(func(name string) string { return replayEnv()[name] })
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelProtocol != DefaultModelProtocol || got.BrokerURL != "https://broker.example" || got.ReviewTokenFile != "/var/run/review/token" || got.ModelAccount != "" {
		t.Errorf("LoadReplay = %+v; want each setting as given and the default protocol", got)
	}
	// Replay reads no judge token: it reads each key's scope and the grant log with the review
	// token, so it runs beside a broker whose in-process judge is on (R14).
	if env := replayEnv(); env[BrokerTokenFileSetting] != "" {
		t.Fatalf("replayEnv sets %s; replay needs no judge credential", BrokerTokenFileSetting)
	}
	for _, row := range []struct {
		name, setting, value, refusal string
	}{
		{"a missing review token", ReviewTokenFileSetting, "", "missing " + ReviewTokenFileSetting},
		{"a missing broker", BrokerURLSetting, " ", "missing " + BrokerURLSetting},
		{"a broker of no scheme", BrokerURLSetting, "broker.example:443", BrokerURLSetting + " must be an absolute http(s) URL"},
		{"another protocol", ModelProtocolSetting, "smoke-signals", ModelProtocolSetting + " must be one of"},
		{"an account that is no service account", ModelAccountSetting, "person@example.com", ModelAccountSetting + " must name one user-managed Google service account"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := replayEnv()
			env[row.setting] = row.value
			if _, err := LoadReplay(func(name string) string { return env[name] }); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("LoadReplay = %v; want a refusal saying %q", err, row.refusal)
			}
		})
	}
}

// serveEnv is every setting serve needs, set.
func serveEnv() map[string]string {
	env := replayEnv()
	delete(env, ReviewTokenFileSetting)
	env[BrokerTokenFileSetting] = "/var/run/judge/token"
	env[AdmittedFileSetting] = "/etc/judge/admitted.json"
	return env
}

// TestLoadServeReadsEachSetting: serve's settings are read as given, the admitted-keys file among
// them and the review token not; BROKER_JUDGE_TEST_SKIP_CHECKS is false unset and reads true and
// false; a missing admitted-keys file, a skip-checks value that is no boolean and a broker of no
// scheme are each refused, naming the setting.
func TestLoadServeReadsEachSetting(t *testing.T) {
	t.Parallel()
	got, err := LoadServe(func(name string) string { return serveEnv()[name] })
	if err != nil {
		t.Fatal(err)
	}
	if got.AdmittedFile != "/etc/judge/admitted.json" || got.BrokerTokenFile != "/var/run/judge/token" || got.SkipChecks || got.BrokerURL != "https://broker.example" || got.ModelProtocol != DefaultModelProtocol {
		t.Errorf("LoadServe = %+v; want each setting as given, skip-checks off and the default protocol", got)
	}
	for _, row := range []struct {
		value string
		want  bool
	}{{"true", true}, {" 1 ", true}, {"false", false}} {
		env := serveEnv()
		env[SkipChecksSetting] = row.value
		if got, err := LoadServe(func(name string) string { return env[name] }); err != nil || got.SkipChecks != row.want {
			t.Errorf("LoadServe with %s=%q = %v, %v; want skip-checks %v", SkipChecksSetting, row.value, got.SkipChecks, err, row.want)
		}
	}
	for _, row := range []struct {
		name, setting, value, refusal string
	}{
		{"a missing admitted-keys file", AdmittedFileSetting, "", "cipher-judge serve needs"},
		{"a missing judge token", BrokerTokenFileSetting, "", "missing " + BrokerTokenFileSetting},
		{"a skip-checks value that is no boolean", SkipChecksSetting, "sometimes", SkipChecksSetting + " must be true or false"},
		{"a broker of no scheme", BrokerURLSetting, "broker.example:443", BrokerURLSetting + " must be an absolute http(s) URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := serveEnv()
			env[row.setting] = row.value
			_, err := LoadServe(func(name string) string { return env[name] })
			if err == nil || !strings.Contains(err.Error(), row.refusal) || !strings.Contains(err.Error(), row.setting) {
				t.Errorf("LoadServe = %v; want a refusal saying %q and naming %s", err, row.refusal, row.setting)
			}
		})
	}
}
