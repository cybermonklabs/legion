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
		BrokerURLSetting: "https://broker.example", BrokerTokenFileSetting: "/var/run/judge/token",
		ReviewTokenFileSetting: "/var/run/review/token",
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
