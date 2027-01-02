package dispatchsettings

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexRoleBrokerMatchesTheBunRecording(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "codexrole_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string            `json:"name"`
		Files   []testFile        `json:"files"`
		Env     map[string]string `json:"env"`
		Session *string           `json:"session"`
		Want    any               `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			root := testRoot(t)
			writeTestFiles(t, root, c.Files)
			env := map[string]string{}
			for name, value := range c.Env {
				env[name] = strings.ReplaceAll(value, "${ROOT}", root)
			}
			session := ""
			if c.Session != nil {
				session = *c.Session
			}
			broker, refusal := codexRoleBroker(testEnv(env), session)
			var got any
			if refusal != "" {
				got = map[string]any{"error": refusal}
			} else {
				overrides := map[string]any{}
				for name, value := range broker.Overrides {
					if value == nil {
						overrides[name] = nil
					} else {
						overrides[name] = *value
					}
				}
				var thread any
				if broker.Thread != "" {
					thread = broker.Thread
				}
				got = map[string]any{"thread": thread, "env": overrides}
			}
			if got, want := normalJSON(t, got, root), normalJSON(t, c.Want, root); got != want {
				t.Errorf("codexRoleBroker:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestCodexRoleOverridesReachTheMergedEnvironment(t *testing.T) {
	root := testRoot(t)
	receipt := filepath.Join(root, "receipt.json")
	if err := os.WriteFile(receipt, []byte(`{"session":"01900000-0000-7000-b000-000000000001","generation":5,"registrar":" account:x "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := testEnv(map[string]string{
		"LEGION_CODEX_PANE_RECEIPT":  receipt,
		"LEGION_GENERATION":          "5",
		"CIPHER_TOKEN_FILE":          "/cipher",
		"DISPATCH_BROKER_TOKEN_FILE": "/token",
		"KEPT":                       "yes",
	})
	broker, refusal := codexRoleBroker(env, "01900000-0000-7000-b000-000000000001")
	if refusal != "" {
		t.Fatal(refusal)
	}
	merged := env.with(broker.Overrides)
	for name, want := range map[string]string{"KEPT": "yes", "DISPATCH_TOKEN_BROKER": "1", "PERSON_SIGNIN_TRADE": "off", "AGENT_SECRETS_MACHINE_IDENTITY": "pane", "AGENT_SECRETS_PANE_REGISTRAR": "account:x"} {
		if got, ok := merged.lookup(name); !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"CIPHER_TOKEN_FILE", "DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE"} {
		if value, ok := merged.lookup(name); ok {
			t.Errorf("%s = %q, want it deleted", name, value)
		}
	}
	for _, entry := range merged.environ() {
		if strings.HasPrefix(entry, "CIPHER_TOKEN_FILE=") || strings.HasPrefix(entry, "DISPATCH_BROKER_TOKEN_FILE=") {
			t.Errorf("the merged environment still holds %s", entry)
		}
	}
}

func TestJSNumber(t *testing.T) {
	for input, want := range map[string]float64{
		"5": 5, " 5\n": 5, "+5": 5, "-5": -5, "5.": 5, ".5": 0.5, "5e0": 5, "5E+1": 50, "0x1f": 31, "0X1F": 31,
		"0o17": 15, "0b101": 5, "": 0, "  ": 0, "1e-400": 0, "007": 7,
	} {
		if got := jsNumber(input); got != want {
			t.Errorf("jsNumber(%q) = %v, want %v", input, got, want)
		}
	}
	for _, input := range []string{"abc", "5x", "0x", "0b2", "-0x5", "1_000", "Inf", "NaN", "5..", "e5", "0x1p3"} {
		if got := jsNumber(input); !math.IsNaN(got) {
			t.Errorf("jsNumber(%q) = %v, want NaN", input, got)
		}
	}
	if !math.IsInf(jsNumber("Infinity"), 1) || !math.IsInf(jsNumber("-Infinity"), -1) || !math.IsInf(jsNumber("1e400"), 1) {
		t.Error("jsNumber does not give Infinity")
	}
	for value, want := range map[float64]bool{5: true, 5.5: false, 1<<53 - 1: true, 1 << 53: false, math.Inf(1): false, math.NaN(): false} {
		if got := isSafeInteger(value); got != want {
			t.Errorf("isSafeInteger(%v) = %v, want %v", value, got, want)
		}
	}
}
