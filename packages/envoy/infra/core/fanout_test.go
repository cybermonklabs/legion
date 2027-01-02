package core_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	fanoutservice "github.com/cybermonklabs/legion/packages/envoy/internal/fanout/service"
)

const (
	fanoutImage     = "example.invalid/envoy@sha256:5555555555555555555555555555555555555555555555555555555555555555"
	fanoutLogURL    = "nats://example-nats.envoy.svc.cluster.local:4222"
	fanoutNativeURL = "nats://example-mailboxes.envoy.svc.cluster.local:4222"
	fanoutFrom      = "2030-01-31T09:00:00Z"
)

func ptr[T any](value T) *T { return &value }

func wholeFanout() core.FanoutConfig {
	return core.FanoutConfig{
		Name: "example", Image: fanoutImage, Replicas: ptr(1), CPU: ptr("1"), Memory: ptr("2Gi"),
		InstructionsFrom: ptr(fanoutFrom), QuietCopies: ptr(64),
	}
}

func fanoutToken(t *testing.T) string {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a-service-token"), 0o600))
	return token
}

// The program itself reads the settings that a setup renders, so this test fails where the two disagree
// about a name or a form.
func TestFanoutSetups(t *testing.T) {
	t.Parallel()
	token := fanoutToken(t)
	from, err := time.Parse(time.RFC3339, fanoutFrom)
	require.NoError(t, err)
	for _, setup := range []struct {
		name        string
		config      core.FanoutConfig
		native      []string
		replicas    int
		cpu, memory string
		settings    fanoutservice.Values
	}{
		{
			name: "nothing named but the image and the servers", config: core.FanoutConfig{Name: "example", Image: fanoutImage},
			replicas: 2, cpu: "2", memory: "8Gi",
			settings: fanoutservice.Values{LogURLs: []string{fanoutLogURL}, TokenFile: token, HealthPort: 8080, QuietCopies: 1},
		},
		{
			name: "everything named", config: wholeFanout(), native: []string{fanoutNativeURL},
			replicas: 1, cpu: "1", memory: "2Gi",
			settings: fanoutservice.Values{
				LogURLs: []string{fanoutLogURL}, NativeURLs: []string{fanoutNativeURL}, TokenFile: token, HealthPort: 8080,
				InstructionsFrom: from, QuietCopies: 64,
			},
		},
	} {
		t.Run(setup.name, func(t *testing.T) {
			w, err := setup.config.Workload()
			require.NoError(t, err)
			require.Equal(t, "example-fanout", w.Name, "the name of the Deployment and of its PodMonitoring")
			require.Equal(t, fanoutImage, w.Image)
			require.Equal(t, setup.replicas, w.Replicas, "the replicas")
			require.Equal(t, []string{setup.cpu, setup.memory}, []string{w.CPU, w.Memory}, "the request and the limit of a replica")
			require.Equal(t, []int{0, 1}, []int{w.MaxUnavailable, w.MaxSurge}, "how many replicas a rollout may take away and add")
			require.Equal(t, 35, w.GraceSeconds, "the grace of a pod")
			require.Greater(t, time.Duration(w.GraceSeconds)*time.Second, fanoutservice.DrainLimit, "the grace against the program's own stop")
			require.Equal(t, 30, w.SettleSeconds, "how long a new replica is ready before it counts")
			env, err := w.Env([]string{fanoutLogURL}, setup.native, token)
			require.NoError(t, err)
			read, err := fanoutservice.ReadSettings(env)
			require.NoError(t, err)
			require.Equal(t, setup.settings, read, "the settings that the program reads")
			require.Equal(t, w.HealthPort, int(read.HealthPort), "the port of the probes and of the scrape")
		})
	}
}

func TestAFanoutSetupCanGiveEverySettingOfTheProgram(t *testing.T) {
	t.Parallel()
	w, err := wholeFanout().Workload()
	require.NoError(t, err)
	env, err := w.Env([]string{fanoutLogURL}, []string{fanoutNativeURL}, fanoutToken(t))
	require.NoError(t, err)
	var given, known []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		given = append(given, name)
	}
	for _, setting := range fanoutservice.Settings() {
		known = append(known, setting.Name)
	}
	slices.Sort(given)
	slices.Sort(known)
	require.Equal(t, known, given)
}

func TestAFanoutSetupRefusesAWrongInputByItsName(t *testing.T) {
	t.Parallel()
	type C = core.FanoutConfig
	for _, row := range []struct {
		name  string
		edit  func(*C)
		input string
		says  string
	}{
		{"no replica", func(c *C) { c.Replicas = ptr(0) }, "replicas", "replicas 0 must be between 1 and 8"},
		{"a replica without a slice", func(c *C) { c.Replicas = ptr(9) }, "replicas", "replicas 9 must be between 1 and 8"},
		{"a day without a time", func(c *C) { c.InstructionsFrom = ptr("2030-01-31") }, "instructionsFrom", `instructionsFrom "2030-01-31" must be one RFC 3339 time`},
		{"an empty time", func(c *C) { c.InstructionsFrom = ptr("") }, "instructionsFrom", `instructionsFrom "" must be one RFC 3339 time`},
		{"a seed as the time", func(c *C) { c.InstructionsFrom = ptr(readmeSeed) }, "instructionsFrom", "instructionsFrom holds an nkey seed (not echoed)"},
		{"no quiet copy", func(c *C) { c.QuietCopies = ptr(0) }, "quietCopies", "quietCopies 0 must be between 1 and 2147483647"},
		{"more quiet copies than the program takes", func(c *C) { c.QuietCopies = ptr(1 << 31) }, "quietCopies", "quietCopies 2147483648 must be between 1 and 2147483647"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := wholeFanout()
			row.edit(&c)
			_, err := c.Workload()
			requireInputError(t, err, row.input, row.says)
			require.NotContains(t, err.Error(), readmeSeed)
		})
	}
}

func TestAFanoutSetupRefusesAWrongServerByItsInput(t *testing.T) {
	t.Parallel()
	w, err := wholeFanout().Workload()
	require.NoError(t, err)
	_, err = w.Env(nil, []string{fanoutNativeURL}, "/token")
	requireInputError(t, err, "natsUrls", "natsUrls needs at least one URL")
	for _, row := range []struct{ name, url, says string }{
		{"empty", "", "[1] is empty"},
		{"a seed", "nats://" + readmeSeed + "@example.invalid:4222", "[1] holds an nkey seed (not echoed)"},
		{"a credential", "nats://someone:secret@example.invalid:4222", "[1] holds a credential (not echoed)"},
		{"two in one", "nats://a.example.invalid:4222,nats://b.example.invalid:4222", "[1]: it holds a comma"},
		{"a space", "nats://example.invalid:4222 ", "[1] holds whitespace or a control character (not echoed)"},
		{"no port number", "nats://example.invalid:port", "[1]: it does not parse as a URL"},
		{"a scheme of another kind", "wss://example.invalid", "[1]: the list mixes websocket"},
	} {
		for input, urls := range map[string][2][]string{
			"natsUrls":       {{fanoutLogURL, row.url}, nil},
			"nativeNatsUrls": {{fanoutLogURL}, {fanoutNativeURL, row.url}},
		} {
			t.Run(row.name+" in "+input, func(t *testing.T) {
				_, err := w.Env(urls[0], urls[1], "/token")
				requireInputError(t, err, input, input+row.says)
				require.NotContains(t, err.Error(), "secret")
				require.NotContains(t, err.Error(), readmeSeed)
			})
		}
	}
}
