//go:build basebuild

package main

import (
	"debug/buildinfo"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

type delegationBaseBinaryIdentity struct {
	Binary      string `json:"binary"`
	SHA256      string `json:"binary_sha256"`
	VCSRevision string `json:"vcs_revision"`
	VCSModified string `json:"vcs_modified"`
	GoVersion   string `json:"go_version"`
}

func delegationBaseListenerIdentity(t *testing.T, binary string) delegationBaseBinaryIdentity {
	t.Helper()
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the base listener's actual Go build information: %v", err)
	}
	identity := delegationBaseBinaryIdentity{Binary: binary, GoVersion: info.GoVersion}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			identity.VCSRevision = setting.Value
		case "vcs.modified":
			identity.VCSModified = setting.Value
		}
	}
	if identity.VCSRevision != delegationBaseCommit || identity.VCSModified != "false" {
		t.Fatalf("base listener records vcs.revision=%q vcs.modified=%q, want unmodified source %s; build it with -buildvcs=true from RT_SECOND_ROOT",
			identity.VCSRevision, identity.VCSModified, delegationBaseCommit)
	}
	identity.SHA256, err = fileSHA256(binary)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

type delegationBaseEvidence struct {
	dir     string
	secrets []string
	logs    map[string]*cmdtest.Process
}

func newDelegationBaseEvidence(t *testing.T) *delegationBaseEvidence {
	t.Helper()
	evidence := &delegationBaseEvidence{dir: evidenceDirectory(t), logs: map[string]*cmdtest.Process{}}
	// Capture after the child cleanups so a refusal that exits late keeps its last log line too.
	t.Cleanup(func() {
		for name, process := range evidence.logs {
			evidence.write(t, name+".log", []byte(process.Output.String()))
		}
	})
	return evidence
}

func (e *delegationBaseEvidence) process(name string, process *cmdtest.Process) {
	e.logs[name] = process
}

func (e *delegationBaseEvidence) json(t *testing.T, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", name, e.sanitize(string(data)))
	e.write(t, name, append(data, '\n'))
}

func (e *delegationBaseEvidence) refusal(t *testing.T, name, method, path, tokenDigest string, answer httpAnswer) {
	t.Helper()
	// A regression may answer successfully; never archive its unrestricted response body.
	var refusal struct {
		Code        string `json:"code,omitempty"`
		Error       string `json:"error,omitempty"`
		Description string `json:"error_description,omitempty"`
	}
	_ = json.Unmarshal(answer.body, &refusal)
	body, err := json.Marshal(refusal)
	if err != nil {
		t.Fatal(err)
	}
	e.write(t, name+".http", rawAnswer(httpAnswer{
		status: answer.status,
		header: http.Header{"Content-Type": {answer.header.Get("Content-Type")}},
		body:   body,
	}))
	e.json(t, name+".json", map[string]any{
		"method": method, "path": path, "status": answer.status,
		"delegated_token_sha256": tokenDigest, "refusal": refusal,
	})
}

var (
	delegationBaseJWT        = regexp.MustCompile(`[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`)
	delegationBasePrivateKey = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?-----END [^-]*PRIVATE KEY-----`)
)

func (e *delegationBaseEvidence) sanitize(text string) string {
	for _, secret := range e.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	text = delegationBasePrivateKey.ReplaceAllString(text, "[redacted private key]")
	return delegationBaseJWT.ReplaceAllString(text, "[redacted signed token or proof]")
}

func (e *delegationBaseEvidence) write(t *testing.T, name string, data []byte) {
	t.Helper()
	if e.dir != "" {
		if err := os.WriteFile(filepath.Join(e.dir, name), []byte(e.sanitize(string(data))), 0o600); err != nil {
			t.Errorf("write sanitized old-executable evidence %s: %v", name, err)
		}
	}
}
