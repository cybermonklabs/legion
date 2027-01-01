package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type storeVarsChildInput struct {
	Environ       []string `json:"environ"`
	CACertificate string   `json:"ca_certificate"`
}

type storeVarsChildOutput struct {
	Bundle string            `json:"bundle"`
	Vars   map[string]string `json:"vars"`
	Error  string            `json:"error"`
}

func TestProxyTrustStoreVarsChild(t *testing.T) {
	t.Parallel()
	inputPath := os.Getenv("AGENT_SECRETS_STORE_VARS_CHILD_INPUT")
	if inputPath == "" {
		t.Fatal("subprocess of runStoreVarsChild")
	}
	data, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatalf("read the input: %v", err)
	}
	var in storeVarsChildInput
	if err := json.Unmarshal(data, &in); err != nil {
		t.Fatalf("parse the input: %v", err)
	}
	release := testRelease("AIRLOCK_ME", []string{"api.example.com"}, nil)
	release.CACertificate = in.CACertificate
	var out storeVarsChildOutput
	files, err := prepareAirlock(in.Environ, release, "grant-one", nil)
	if err == nil {
		out.Bundle = files.bundle
		out.Vars, err = airlockVars(in.Environ, releasedOf(t, in.Environ, nil, release), release, files)
	}
	if err != nil {
		out.Error = err.Error()
	}
	answer, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("encode the output: %v", err)
	}
	if err := os.WriteFile(os.Getenv("AGENT_SECRETS_STORE_VARS_CHILD_OUTPUT"), answer, 0o600); err != nil {
		t.Fatalf("write the output: %v", err)
	}
}

func runStoreVarsChild(t *testing.T, caPEM string, environ []string) storeVarsChildOutput {
	t.Helper()
	scratch := t.TempDir()
	input, err := json.Marshal(storeVarsChildInput{Environ: environ, CACertificate: caPEM})
	if err != nil {
		t.Fatal(err)
	}
	inputPath, outputPath := filepath.Join(scratch, "input.json"), filepath.Join(scratch, "output.json")
	if err := os.WriteFile(inputPath, input, 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "SSL_CERT_FILE=") && !strings.HasPrefix(e, "SSL_CERT_DIR=") {
			env = append(env, e)
		}
	}
	cmd := exec.Command(self, "-test.run", "^TestProxyTrustStoreVarsChild$", "-test.count", "1")
	cmd.Env = append(append(env, environ...),
		"AGENT_SECRETS_STORE_VARS_CHILD_INPUT="+inputPath,
		"AGENT_SECRETS_STORE_VARS_CHILD_OUTPUT="+outputPath)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the child process: %v\n%s", err, combined)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("the child process wrote no answer: %v", err)
	}
	var out storeVarsChildOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse the child's answer %q: %v", data, err)
	}
	if out.Error != "" {
		t.Fatalf("the child process: %s", out.Error)
	}
	return out
}

func TestPrepareAirlockReadsTheStoreWithNoVariableWhereEveryClientSettingIsSet(t *testing.T) {
	t.Parallel()
	root := proxyTestRoot(t, "test proxy root for the store with every setting")
	system := ""
	for _, path := range systemTrustFiles {
		if data, err := os.ReadFile(path); err == nil {
			system = string(data)
			break
		}
	}
	if strings.Contains(system, strings.TrimSpace(root)) {
		t.Fatalf("the system bundle already holds the root made for this test")
	}
	environ := append([]string{"XDG_RUNTIME_DIR=" + t.TempDir()}, proxyStoreSettings(t, writeLoginFile(t, "system-and-root.pem", system+root))...)
	out := runStoreVarsChild(t, root, environ)
	t.Logf("the child answered: %+v", out)
	if out.Bundle == "" {
		t.Fatalf("prepareAirlock wrote no bundle, though the system bundle lacks the root and only the command's settings name it; git and wget read the system bundle alone")
	}
	for _, key := range []string{"GIT_SSL_CAINFO", "CURL_CA_BUNDLE", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS"} {
		if out.Vars[key] != out.Bundle {
			t.Errorf("the command's %s is %q, want the bundle %q", key, out.Vars[key], out.Bundle)
		}
	}
	if out.Vars["WGETRC"] == "" {
		t.Errorf("the command's WGETRC is not set; wget reads the bundle from no other place")
	}
}
