package config

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var liveSpendAttributes = []struct{ lane, value string }{
	{"legion-smoke", "acme.project=legion,acme.lane=legion-smoke,acme.credential=gateway,acme.person=sami@example.com"},
}

var spendAttributesReaders = []struct {
	key     string
	file    func(value string) string
	env     func(cfg Config) map[string]string
	refusal func(reason string) string
}{
	{
		key: "runtime.actors.env",
		file: func(value string) string {
			const routeLine = "      LEGION_MODEL_ROUTE: gateway\n"
			return strings.Replace(actorsBase, routeLine, routeLine+"      "+runtime.SpendAttributesVariable+": "+strconv.Quote(value)+"\n", 1)
		},
		env: func(cfg Config) map[string]string { return cfg.Runtime.Actors.Env },
		refusal: func(reason string) string {
			return "runtime.actors.env sets OTEL_RESOURCE_ATTRIBUTES to a value the agent's OpenTelemetry detector would throw on," +
				" which costs the launch every attribute of the variable, the operator's own among them: " + reason
		},
	},
	{
		key: "runtime.tmux.pane_env",
		file: func(value string) string {
			return minimalFile + "runtime:\n  tmux:\n    pane_env:\n      " + runtime.SpendAttributesVariable + ": " + strconv.Quote(value) + "\n"
		},
		env: func(cfg Config) map[string]string { return cfg.Runtime.Tmux.PaneEnv },
		refusal: func(reason string) string {
			return "runtime.tmux.pane_env names OTEL_RESOURCE_ATTRIBUTES with a value the agent's OpenTelemetry detector would throw on," +
				" which costs the launch every attribute of the variable, the operator's own among them: " + reason
		},
	},
}

func TestBothReadersAcceptTheLiveSpendAttributes(t *testing.T) {
	for _, reader := range spendAttributesReaders {
		for _, live := range liveSpendAttributes {
			t.Run(reader.key+" "+live.lane, func(t *testing.T) {
				value := live.value
				cfg, err := LoadForValidation(writeConfigFile(t, reader.file(value)), noEnv)
				if err != nil {
					t.Fatalf("LoadForValidation: %v", err)
				}
				if got := reader.env(cfg)[runtime.SpendAttributesVariable]; got != value {
					t.Errorf("%s %s = %q, want the operator's value as written, %q", reader.key, runtime.SpendAttributesVariable, got, value)
				}
			})
		}
	}
}

func TestBothReadersRefuseWhatTheDetectorWouldThrowOn(t *testing.T) {
	long := strings.Repeat("a", 256)
	for _, tc := range []struct {
		name, value, reason string
		absent              []string
	}{
		{
			name:   "a member with two =",
			value:  "acme.project=legion,acme.lane=legion=infra,acme.credential=gateway",
			reason: `its member 2 does not split on = into exactly one key and one value`,
			absent: []string{"acme.project", "acme.lane", "legion=infra", "acme.credential", "gateway"},
		},
		{
			name:   "a member with a bare %",
			value:  "acme.project=legion,acme.note=100%done,acme.credential=gateway",
			reason: `its member 2 has a value with a malformed percent escape`,
			absent: []string{"acme.project", "acme.note", "100%done", "acme.credential", "gateway"},
		},
		{
			name:   "a value over 255 characters once decoded",
			value:  "acme.project=legion,acme.note=" + long + ",acme.credential=gateway",
			reason: `its member 2 has a value of 256 characters once percent-decoded, over the detector's 255`,
			absent: []string{"acme.project", "acme.note", long, "acme.credential", "gateway"},
		},
		{
			name:   "a member with an empty key",
			value:  "acme.project=legion,=gateway,acme.lane=legion-infra",
			reason: `its member 2 has an empty key`,
			absent: []string{"acme.project", "gateway", "acme.lane", "legion-infra"},
		},
		{
			name:   "a member naming the issue the runtime writes itself",
			value:  "acme.project=legion,legion.issue=SHOP-1,acme.credential=gateway",
			reason: `its member 2 names legion.issue, which the runtime writes into every launch itself`,
			absent: []string{"acme.project", "SHOP-1", "acme.credential", "gateway"},
		},
		{
			name:   "a member naming the repository the runtime writes itself",
			value:  "acme.project=legion,legion.repository=acme%2Fwidgets,acme.credential=gateway",
			reason: `its member 2 names legion.repository, which the runtime writes into every launch that works in a repository`,
			absent: []string{"acme.project", "acme%2Fwidgets", "acme/widgets", "acme.credential", "gateway"},
		},
		{
			name:   "a member after an empty one",
			value:  "acme.project=legion,,acme.lane=legion=infra",
			reason: `its member 3 does not split on = into exactly one key and one value`,
			absent: []string{"acme.project", "acme.lane", "legion=infra"},
		},
	} {
		for _, reader := range spendAttributesReaders {
			t.Run(reader.key+" "+tc.name, func(t *testing.T) {
				want := reader.refusal(tc.reason)
				_, err := LoadForValidation(writeConfigFile(t, reader.file(tc.value)), noEnv)
				if err == nil || err.Error() != want {
					t.Fatalf("LoadForValidation = %v, want\n%q", err, want)
				}
				for _, member := range tc.absent {
					if strings.Contains(err.Error(), member) {
						t.Errorf("the refusal %q holds %q, a member of the value beside the one it refuses", err, member)
					}
				}
			})
		}
	}
}
