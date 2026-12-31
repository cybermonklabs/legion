package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

type commandBroker struct {
	srv   *httptest.Server
	knows releaseBodyFields

	mu        sync.Mutex
	calls     int
	requests  []map[string]any
	objects   []record.RequestObject
	bodies    []string
	values    map[string]string
	leftOut   map[string]map[string][]string
	ends      map[string]time.Time
	targets   map[string][]string
	confirms  bool
	confirmed []string
}

type releaseBodyFields int

const (
	knowsEveryField releaseBodyFields = iota
	knowsNoField
	knowsCommand
)

func newCommandBroker(t *testing.T, knows releaseBodyFields) *commandBroker {
	t.Helper()
	b := &commandBroker{knows: knows, targets: map[string][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		compact, _ := body["request"].(string)
		obj, err := record.VerifyRequestObject(compact, b.srv.URL, time.Minute, time.Now())
		b.mu.Lock()
		b.requests = append(b.requests, body)
		if err == nil {
			b.objects = append(b.objects, obj)
			if len(obj.Details) == 1 {
				b.targets[obj.Details[0].Identifier] = obj.Details[0].Locations
			}
		}
		b.mu.Unlock()
		if err != nil || len(obj.Details) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := obj.Details[0].Identifier
		writeJSON(w, map[string]any{
			"request_id": "req-" + name, "state": "granted",
			"secrets":  []map[string]string{{"name": name, "decision": "automatic"}},
			"grant_id": name, "record_id": nil, "approver": nil, "lifetime_seconds": nil,
		})
	})
	mux.HandleFunc("POST /v1/grants/{id}/values", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.bodies = append(b.bodies, string(raw))
		b.mu.Unlock()
		if len(raw) > 1<<20 {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			writeJSON(w, map[string]string{"code": "REQUEST_TOO_LARGE", "error": "request body exceeds 1048576 bytes"})
			return
		}
		var every struct {
			Command []string `json:"command"`
			Reason  string   `json:"reason"`
		}
		var none struct{}
		var commandOnly struct {
			Command []string `json:"command"`
		}
		into := map[releaseBodyFields]any{knowsEveryField: &every, knowsNoField: &none, knowsCommand: &commandOnly}[b.knows]
		if len(raw) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(into); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"code": "INVALID_NARROWING", "error": "body must be one valid JSON object: " + err.Error()})
				return
			}
		}
		name := r.PathValue("id")
		if name == "REFUSED_APP" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"code": "INVALID_NARROWING", "error": "the release cannot be read"})
			return
		}
		b.mu.Lock()
		value, named := b.values[name]
		leftOut := b.leftOut
		ends := b.ends
		locations := b.targets[name]
		if b.confirms {
			locations = b.confirmed
		}
		b.mu.Unlock()
		if !named {
			value = name + "-v1"
		}
		answer := map[string]any{"values": map[string]string{name: value}, "expires_at": nil}
		if leftOut != nil {
			answer["github_left_out"] = leftOut
		}
		if ends != nil {
			answer["value_expires_at"] = ends
		}
		if len(locations) > 0 {
			answer["locations"] = locations
		}
		writeJSON(w, answer)
	})
	b.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.calls++
		b.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	b.srv.Start()
	t.Cleanup(b.srv.Close)
	return b
}

func (b *commandBroker) answers(values map[string]string, leftOut map[string]map[string][]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.values, b.leftOut = values, leftOut
}

func (b *commandBroker) endsValues(ends map[string]time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ends = ends
}

func (b *commandBroker) confirmsTarget(locations []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.confirms, b.confirmed = true, locations
}

func (b *commandBroker) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	bodies := make([]string, len(b.bodies))
	for i, body := range b.bodies {
		bodies[i] = strings.TrimSpace(body)
	}
	b.bodies = nil
	return bodies
}

func (b *commandBroker) takeRequests() (calls int, bodies []map[string]any, objects []record.RequestObject) {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls, bodies, objects = b.calls, b.requests, b.objects
	b.calls, b.requests, b.objects = 0, nil, nil
	return calls, bodies, objects
}

// If this test fails because it is brittle, delete it.
func TestExecSendsItsCommandWithTheRelease(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	b := newCommandBroker(t, knowsEveryField)
	keyDir := newKeyDir(t)
	for _, row := range []struct {
		name  string
		flags []string
		body  string
	}{
		{"alone", nil, `{"command":["sh","-c","echo \"ran $APP\""]}`},
		{"with its reason", []string{"--reason", "rotate the key"}, `{"command":["sh","-c","echo \"ran $APP\""],"reason":"rotate the key"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := append(append([]string{"APP"}, row.flags...), "--", "sh", "-c", `echo "ran $APP"`)
			stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, args...)
			if exit != 0 || stdout != "ran APP-v1\n" {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 running with the value", exit, stdout, stderr)
			}
			if bodies := b.take(); !reflect.DeepEqual(bodies, []string{row.body}) {
				t.Fatalf("release bodies = %q, want one release carrying %q", bodies, row.body)
			}
		})
	}
}

func TestDirectDispatchGrantDoesNotRunWithoutReleaseAudit(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker := newCommandBroker(t, knowsCommand)
	dispatch := filepath.Join(t.TempDir(), "dispatch")
	if err := os.WriteFile(dispatch, []byte("#!/bin/sh\nprintf ran\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentSecrets(t, binary, broker.srv.URL, newKeyDir(t),
		[]string{"DISPATCH_URL=https://dispatch.example"}, "APP=DISPATCH_TOKEN",
		"--reason", "verify the fixture's Dispatch identity", "--wait", "0s", "--", dispatch, "whoami")
	if code != exitUsageError || stdout != "" || !strings.Contains(stderr, "did not accept the release audit") {
		t.Fatalf("direct Dispatch release exited %d, stdout %q, stderr %q; want refusal before the child starts", code, stdout, stderr)
	}
}

// If this test fails because it is brittle, delete it.
func TestExecReleasesFromAnOlderBrokerWithoutTheCommand(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	const command = `"command":["sh","-c","echo \"ran $APP\""]`
	for _, row := range []struct {
		name   string
		knows  releaseBodyFields
		flags  []string
		bodies []string
	}{
		{"alone", knowsNoField, nil, []string{`{` + command + `}`, ``}},
		{"with its reason", knowsNoField, []string{"--reason", "rotate the key"}, []string{`{` + command + `,"reason":"rotate the key"}`, ``}},
		{"with its reason, to a broker that reads the command", knowsCommand, []string{"--reason", "rotate the key"}, []string{`{` + command + `,"reason":"rotate the key"}`, ``}},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := newCommandBroker(t, row.knows)
			args := append(append([]string{"APP"}, row.flags...), "--", "sh", "-c", `echo "ran $APP"`)
			stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, args...)
			if exit != 0 || stdout != "ran APP-v1\n" {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 running with the value", exit, stdout, stderr)
			}
			if bodies := b.take(); !reflect.DeepEqual(bodies, row.bodies) {
				t.Fatalf("release bodies = %q, want %q: the release, then the same without its command and reason", bodies, row.bodies)
			}
		})
	}

	t.Run("a refusal of the release itself", func(t *testing.T) {
		b := newCommandBroker(t, knowsEveryField)
		stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, "REFUSED_APP", "--", "sh", "-c", "echo ran-the-child")
		if exit != 1 || strings.Contains(stdout, "ran-the-child") || !strings.Contains(stderr, "the release cannot be read") {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming the broker's refusal and nothing run", exit, stdout, stderr)
		}
		if bodies := b.take(); len(bodies) != 1 {
			t.Fatalf("release bodies = %q, want the one release the broker refused", bodies)
		}
	})
}

func TestExecReleasesACommandOverTheBodyCap(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	b := newCommandBroker(t, knowsEveryField)
	keyDir := newKeyDir(t)
	wide := strings.Repeat("é", 500)
	args := []string{"APP", "--", "sh", "-c", `echo "ran $APP $#"`, wide}
	for range 9000 {
		args = append(args, strings.Repeat("x", 120))
	}
	stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, args...)
	if exit != 0 || stdout != "ran APP-v1 9000\n" {
		t.Fatalf("exit %d, stdout %q, stderr %.300q; want exit 0 and the command run with all 9,000 of its arguments", exit, stdout, stderr)
	}
	bodies := b.take()
	if len(bodies) != 1 {
		t.Fatalf("the broker was sent %d releases, want 1", len(bodies))
	}
	var sent struct {
		Command []string `json:"command"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
		t.Fatalf("decode the release body: %v", err)
	}
	if len(sent.Command) != 32 || sent.Command[3] != strings.Repeat("é", 128) || sent.Command[4] != strings.Repeat("x", 120) {
		t.Fatalf("the release named %d arguments (the 4th %d bytes), want 32, the 4th cut to 128 whole characters", len(sent.Command), len(sent.Command[min(3, len(sent.Command)-1)]))
	}
}

func TestLeftOutPermissionsAreNamedOnStderr(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	b := newCommandBroker(t, knowsEveryField)
	keyDir := newKeyDir(t)
	const token = "ghs_leftOutTokenNeverPrinted0123"
	release := `{"installations":{"acme-org":{"installation_id":7,"token":"` + token + `","expires_at":"2100-01-01T00:00:00Z"}}}`
	b.answers(map[string]string{"APP": release}, map[string]map[string][]string{
		"APP": {"example-org": {"members"}, "acme-org": {"issues", "statuses:write"}},
	})
	stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, "APP", "--", "sh", "-c", `printf %s "$APP"`)
	if exit != 0 || stdout != release {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and the child's APP the release as it came", exit, stdout, stderr)
	}
	want := "agent-secrets: the profile APP left out issues, statuses:write for acme-org, since the installation there does not hold them\n" +
		"agent-secrets: the profile APP left out members for example-org, since the installation there does not hold them\n"
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want the lines %q", stderr, want)
	}
	if strings.Contains(stderr, token) {
		t.Fatalf("stderr = %q holds the token", stderr)
	}

	b.answers(nil, nil)
	stdout, stderr, exit = runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, "APP", "--", "sh", "-c", `printf %s "$APP"`)
	if exit != 0 || stdout != "APP-v1" || strings.Contains(stderr, "left out") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0, the value, and no left-out line", exit, stdout, stderr)
	}
}

func TestAMintedValuesEndIsNamedOnStderr(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	b := newCommandBroker(t, knowsEveryField)
	keyDir := newKeyDir(t)
	const token = "tskey-api-" + "neverPrinted0123"
	b.answers(map[string]string{"TAILNET_READ": token}, nil)
	b.endsValues(map[string]time.Time{"TAILNET_READ": time.Date(2100, 1, 1, 2, 30, 0, 0, time.FixedZone("", 2*60*60))})
	run := func() string {
		t.Helper()
		stdout, stderr, exit := runAgentSecrets(t, binary, b.srv.URL, keyDir, nil, "TAILNET_READ", "--", "sh", "-c", `printf %s "$TAILNET_READ"`)
		if exit != 0 || stdout != token || strings.Contains(stderr, token) {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and the token in the child's variable alone", exit, stdout, stderr)
		}
		return stderr
	}
	if stderr := run(); !strings.Contains(stderr, "TAILNET_READ expires at 2100-01-01T00:30:00Z\n") {
		t.Errorf("stderr = %q, want the value's own end named in UTC", stderr)
	}

	b.endsValues(nil)
	if stderr := run(); strings.Contains(stderr, "expires at") {
		t.Errorf("stderr = %q, want no end for a value whose end the broker does not name", stderr)
	}
}
