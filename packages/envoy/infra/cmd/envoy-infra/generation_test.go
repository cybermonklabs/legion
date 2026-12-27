package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
)

const (
	generationBucket = "role-generation-test"
	generationName   = "roles/generation.json"
	generationObject = "gs://" + generationBucket + "/" + generationName
)

func runRoles(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(testwait.Context(t), args, &stdout, &stderr, noStore(t), noHub(t))
	return stdout.String(), stderr.String(), code
}

func runBinary(t *testing.T, binary string, env []string, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s %s: %v", binary, strings.Join(args, " "), err)
	}
	return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
}

func flatObject(t *testing.T, line string) map[string]string {
	t.Helper()
	text, ok := strings.CutSuffix(line, "\n")
	if !ok || strings.Contains(text, "\n") {
		t.Fatalf("show printed %q, want one line", line)
	}
	dec := json.NewDecoder(strings.NewReader(text))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("show printed %q, want one JSON object", line)
	}
	values := map[string]string{}
	for dec.More() {
		token, err := dec.Token()
		key, isKey := token.(string)
		if err != nil || !isKey {
			t.Fatalf("show printed %q, want one JSON object: %v", line, err)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("show printed %q, want one JSON object: %v", line, err)
		}
		if _, seen := values[key]; seen {
			t.Fatalf("show printed the key %q twice: %q", key, line)
		}
		values[key] = string(value)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		t.Fatalf("show printed %q, want one JSON object: %v", line, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("show printed more than one JSON object: %q", line)
	}
	return values
}

func TestRolesGenerationCommandRequiresObject(t *testing.T) {
	server := rolegenerationtest.NewServer(t)
	t.Setenv("STORAGE_EMULATOR_HOST", server.Host())
	const (
		anObject    = "gs://given-bucket/given-name"
		notAnObject = "gs://given-bucket-and-no-object"
		aRecoveryID = "GIVENRECOVERYID"
	)
	for _, c := range []struct {
		sub  string
		args []string
		flag string
	}{
		{"show", nil, "--object"},
		{"advance", []string{"--recovery-id", aRecoveryID}, "--object"},
		{"advance", []string{"--object", anObject}, "--recovery-id"},
		{"show", []string{"--object", notAnObject}, "--object"},
		{"advance", []string{"--object", anObject, "--recovery-id", aRecoveryID, "--create-at", "67108864"}, "--create-at"},
	} {
		line := strings.Join(append([]string{c.sub}, c.args...), " ")
		stdout, stderr, code := runRoles(t, append([]string{"roles", "generation", c.sub}, c.args...)...)
		first, _, _ := strings.Cut(stderr, "\n")
		prefix := "envoy-infra roles generation " + c.sub + ": "
		if code != 2 || stdout != "" || !strings.HasPrefix(first, prefix) || !strings.Contains(first, c.flag) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2, no stdout and a first line that starts %q and names %s",
				line, code, stdout, stderr, prefix, c.flag)
		}
		for _, given := range []string{anObject, notAnObject, aRecoveryID} {
			if strings.Contains(stderr, given) {
				t.Errorf("%s: stderr echoes the value %q given: %q", line, given, stderr)
			}
		}
		if c.flag == "--create-at" {
			if !strings.Contains(first, "67108863 (2^26-1)") || strings.Contains(stderr, "67108864") || strings.Contains(stderr, "9007199254740991") {
				t.Errorf("%s: stderr = %q; want 67108863 (2^26-1) without echoing 67108864 or naming 2^53-1", line, stderr)
			}
		}
	}
	if requests := server.Requests(); len(requests) != 0 {
		t.Errorf("a command refused for its flags made requests: %+v", requests)
	}
}
func TestRolesGenerationCommandAccepts67108863AndRefusesAdvanceAtBound(t *testing.T) {
	server := rolegenerationtest.NewServer(t)
	t.Setenv("STORAGE_EMULATOR_HOST", server.Host())

	stdout, stderr, code := runRoles(t, "roles", "generation", "--help")
	if code != 0 || stdout != "" || !strings.Contains(stderr, "67108863 (2^26-1)") || strings.Contains(stderr, "9007199254740991") {
		t.Fatalf("--help: exit %d, stdout %q, stderr %q; want exit 0 with 67108863 (2^26-1)", code, stdout, stderr)
	}

	stdout, stderr, code = runRoles(t, "roles", "generation", "advance", "--object", generationObject, "--recovery-id", "r-max", "--create-at", "67108863")
	if code != 0 || stdout != "67108863\n" || stderr != "" {
		t.Fatalf("create-at 67108863: exit %d, stdout %q, stderr %q; want 0 and 67108863", code, stdout, stderr)
	}

	from, stamp := int64(67108862), "serving:67108863:t:n"
	servingRaw, err := rolegeneration.Body{
		Generation: 67108863, RecoveryID: "r-max", State: rolegeneration.Serving, From: &from, Stamp: &stamp,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	beforeVersion := server.Put(generationBucket, generationName, servingRaw)
	reqsBefore := len(server.Requests())

	stdout, stderr, code = runRoles(t, "roles", "generation", "advance", "--object", generationObject, "--recovery-id", "r-next")
	if code != 1 || stdout != "" {
		t.Fatalf("advance past 67108863: exit %d, stdout %q, stderr %q; want exit 1", code, stdout, stderr)
	}
	afterRaw, afterVersion, ok := server.Get(generationBucket, generationName)
	if !ok || !bytes.Equal(afterRaw, servingRaw) || afterVersion != beforeVersion {
		t.Fatalf("advance past 67108863 changed object from %s (v%d) to %s (v%d)", servingRaw, beforeVersion, afterRaw, afterVersion)
	}
	for _, req := range server.Requests()[reqsBefore:] {
		if req.Method != http.MethodGet {
			t.Fatalf("advance past 67108863 sent non-GET request %+v", req)
		}
	}

	stdout, stderr, code = runRoles(t, "roles", "generation", "advance", "--object", generationObject, "--recovery-id", "r-max")
	if code != 0 || stdout != "67108863\n" || stderr != "" {
		t.Fatalf("same-id advance at 67108863: exit %d, stdout %q, stderr %q; want 0 and 67108863", code, stdout, stderr)
	}

	stdout, stderr, code = runRoles(t, "roles", "generation", "advance", "--object", generationObject, "--recovery-id", "r-again", "--create-at", "1")
	if code != 0 || stdout != "67108863\n" || stderr != "" {
		t.Fatalf("create-at on existing 67108863: exit %d, stdout %q, stderr %q; want 0 and 67108863", code, stdout, stderr)
	}
}

func TestRolesGenerationShowPrintsBodyAndNumber(t *testing.T) {
	server := rolegenerationtest.NewServer(t)
	t.Setenv("STORAGE_EMULATOR_HOST", server.Host())
	const objectGeneration int64 = 1<<60 + 7
	server.SetGeneration(objectGeneration)
	from, stamp := int64(8), "serving:9:t:n"
	raw, err := rolegeneration.Body{Generation: 9, RecoveryID: "r-9", State: rolegeneration.Serving, From: &from, Stamp: &stamp}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got := server.Put(generationBucket, generationName, raw); got != objectGeneration {
		t.Fatalf("the fake stored the body at object generation %d, want %d", got, objectGeneration)
	}

	expectShow := func(t *testing.T, want map[string]string) {
		t.Helper()
		stdout, stderr, code := runRoles(t, "roles", "generation", "show", "--object", generationObject)
		if code != 0 || stderr != "" {
			t.Fatalf("show: exit %d, stderr %q; want 0 and no stderr", code, stderr)
		}
		if got := flatObject(t, stdout); !maps.Equal(got, want) {
			t.Errorf("show printed %q, want exactly the keys and raw values %v", stdout, want)
		}
	}
	expectShow(t, map[string]string{
		"generation":        "9",
		"recovery_id":       `"r-9"`,
		"state":             `"serving"`,
		"from":              "8",
		"stamp":             `"serving:9:t:n"`,
		"object_generation": `"1152921504606846983"`,
	})

	stdout, stderr, code := runRoles(t, "roles", "generation", "advance", "--object", generationObject, "--recovery-id", "r-10")
	if code != 0 || stdout != "10\n" || stderr != "" {
		t.Fatalf("advance: exit %d, stdout %q, stderr %q; want 0, stdout %q and no stderr", code, stdout, stderr, "10\n")
	}
	stored, storedGeneration, ok := server.Get(generationBucket, generationName)
	if !ok {
		t.Fatal("the object is gone after advance")
	}
	body, err := rolegeneration.Decode(stored)
	if err != nil {
		t.Fatalf("the body advance stored, %s, does not decode: %v", stored, err)
	}
	if bytes.Contains(stored, []byte("object_generation")) {
		t.Errorf("the body advance stored holds object_generation: %s", stored)
	}
	if body.Generation != 10 || body.RecoveryID != "r-10" || body.State != rolegeneration.Moving || body.From != nil || body.Stamp != nil {
		t.Errorf("advance stored %s, want generation 10, recovery id r-10, state moving, from and stamp null", stored)
	}
	expectShow(t, map[string]string{
		"generation":        "10",
		"recovery_id":       `"r-10"`,
		"state":             `"moving"`,
		"from":              "null",
		"stamp":             "null",
		"object_generation": `"` + strconv.FormatInt(storedGeneration, 10) + `"`,
	})
}

func TestRolesGenerationCommandNeedsNoNATS(t *testing.T) {
	var brokerConnections atomic.Int32
	broker := httptest.NewUnstartedServer(http.NotFoundHandler())
	broker.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			brokerConnections.Add(1)
		}
	}
	broker.Start()
	defer broker.Close()
	natsURL := "nats://" + broker.Listener.Addr().String()
	binary := buildCLI(t, "envoy-infra")
	server := rolegenerationtest.NewServer(t)
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "STORAGE_EMULATOR_HOST=" + server.Host(),
		"NATS_URL=" + natsURL, "NATS_URLS=" + natsURL}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"advance", "--object", generationObject, "--create-at", "1", "--recovery-id", "A"}, "1\n"},
		{[]string{"advance", "--object", generationObject, "--recovery-id", "B"}, "2\n"},
	} {
		stdout, stderr, code := runBinary(t, binary, env, append([]string{"roles", "generation"}, c.args...)...)
		if code != 0 || stdout != c.want || stderr != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 0, stdout %q and no stderr", strings.Join(c.args, " "), code, stdout, stderr, c.want)
		}
	}
	stdout, stderr, code := runBinary(t, binary, env, "roles", "generation", "show", "--object", generationObject)
	if code != 0 || stderr != "" {
		t.Fatalf("show: exit %d, stderr %q; want 0 and no stderr", code, stderr)
	}
	if shown := flatObject(t, stdout); shown["generation"] != "2" || shown["recovery_id"] != `"B"` {
		t.Errorf("show printed %q, want generation 2 and recovery id B", stdout)
	}
	broker.Close()
	if got := brokerConnections.Load(); got != 0 {
		t.Errorf("role generation tried to open %d connections to the unavailable broker", got)
	}
}

func TestRolesGenerationCommandsTakeADCAndPrintNoCredential(t *testing.T) {
	const (
		canary      = "ROLEGENERATIONCANARYNOTACREDENTIAL"
		fileType    = "envoy_test_unknown_credential_type"
		notAnObject = "gs://bucket-and-no-object"
	)
	binary := buildCLI(t, "envoy-infra")
	dir := t.TempDir()
	credentials := filepath.Join(dir, "application_default_credentials.json")
	file := `{"type": "` + fileType + `", "private_key": "` + canary + `", "client_email": "` + canary + `@example.invalid"}`
	if err := os.WriteFile(credentials, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	home, gcloud := filepath.Join(dir, "home"), filepath.Join(dir, "gcloud")
	for _, d := range []string{home, gcloud} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CLOUDSDK_CONFIG=" + gcloud, "GOOGLE_APPLICATION_CREDENTIALS=" + credentials}
	for _, c := range []struct {
		sub  string
		args []string
	}{
		{"advance", []string{"roles", "generation", "advance", "--object", generationObject, "--create-at", "1", "--recovery-id", "A"}},
		{"show", []string{"roles", "generation", "show", "--object", generationObject}},
	} {
		stdout, stderr, code := runBinary(t, binary, env, c.args...)
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "envoy-infra roles generation "+c.sub+": ") || !strings.Contains(stderr, fileType) {
			t.Errorf("%s with an unusable credentials file: exit %d, stdout %q, stderr %q; want exit 1, no stdout and an error naming the file's type %q",
				c.sub, code, stdout, stderr, fileType)
		}
		if strings.Contains(stdout+stderr, canary) {
			t.Errorf("%s printed the credential: stdout %q, stderr %q", c.sub, stdout, stderr)
		}
	}

	for _, args := range [][]string{
		{"roles", "generation", "advance", "--object", notAnObject, "--create-at", "1", "--recovery-id", "A"},
		{"roles", "generation", "show", "--object", notAnObject},
	} {
		stdout, stderr, code := runBinary(t, binary, env, args...)
		if code != 2 || stdout != "" || strings.Contains(stderr, fileType) || strings.Contains(stderr, notAnObject) {
			t.Errorf("%s with an unusable credentials file: exit %d, stdout %q, stderr %q; want exit 2, no stdout, and an error naming neither the file's type nor the --object given",
				strings.Join(args, " "), code, stdout, stderr)
		}
	}
}
