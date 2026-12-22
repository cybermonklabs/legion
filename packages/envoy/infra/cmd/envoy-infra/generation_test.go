package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// The object the generation tests read and write. Its name holds a slash, which each request
// path-escapes as Cloud Storage's JSON API needs.
const (
	generationBucket = "role-generation-test"
	generationName   = "roles/generation.json"
	generationObject = "gs://" + generationBucket + "/" + generationName
)

// runRoles runs the command line args in this process and answers its stdout, stderr and exit code.
func runRoles(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(testwait.Context(t), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t))
	return stdout.String(), stderr.String(), code
}

// runBinary runs binary with args and env as its whole environment, and answers its stdout, stderr
// and exit code.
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

// flatObject reads line as exactly one JSON object and its newline, and answers each key's value
// as the raw JSON show printed, so a number is compared as its digits, never as a float64. It fails
// the test on a key given twice, on anything after the object, and on any other shape.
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

// TestRolesGenerationCommandRequiresObject: --object, which both commands require, and advance's
// --recovery-id have no default, so a command that lacks one, or whose --object is no gs:// object
// address, is a usage error made before any request. Its first line is the subcommand's own error
// line, not the usage that follows it, which names both flags; that line names the flag, and
// nothing the command prints echoes a value given.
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
	}
	if requests := server.Requests(); len(requests) != 0 {
		t.Errorf("a command refused for its flags made requests: %+v", requests)
	}
}

// TestRolesGenerationShowPrintsBodyAndNumber: show prints the body's five fields and the Cloud
// Storage generation, above 2^53, as an exact decimal string, in one flat JSON object; advance
// prints the generation count alone and stores a body without the Cloud Storage generation.
func TestRolesGenerationShowPrintsBodyAndNumber(t *testing.T) {
	server := rolegenerationtest.NewServer(t)
	t.Setenv("STORAGE_EMULATOR_HOST", server.Host())
	// Above 2^53 and not a multiple of 256, so a reader that keeps it as a float64 reads another
	// number.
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

// TestRolesGenerationCommandNeedsNoNATS: package roles, which holds the whole roles command,
// compiles no NATS client, since go list -deps of it, its tests aside, names no package under
// github.com/nats-io/. The closure checked is the package's, not the binary's: envoy-infra links a
// NATS client for its topology command. The built command, run with a whole environment that holds
// no NATS_URL or NATS_URLS, creates, advances and shows the object through the fake alone.
func TestRolesGenerationCommandNeedsNoNATS(t *testing.T) {
	const rolesPackage = "github.com/sjawhar/envoy/infra/roles"
	list := exec.CommandContext(testwait.Context(t), "go", "list", "-deps", "-f", "{{.ImportPath}}", rolesPackage)
	list.Dir = testcheckout.In(t, filepath.Join("..", ".."))
	var listErr strings.Builder
	list.Stderr = &listErr
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v: %s", rolesPackage, err, listErr.String())
	}
	deps := strings.Fields(string(out))
	// go list -deps names the package it is given among its dependencies; a list without it is not
	// the package's closure, and finding no NATS package in it would prove nothing.
	if !slices.Contains(deps, rolesPackage) {
		t.Fatalf("go list -deps %s did not name the package itself: %q", rolesPackage, out)
	}
	for _, dep := range deps {
		if strings.HasPrefix(dep, "github.com/nats-io/") {
			t.Errorf("%s compiles %s, a NATS package", rolesPackage, dep)
		}
	}

	binary := buildCLI(t, "envoy-infra")
	server := rolegenerationtest.NewServer(t)
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "STORAGE_EMULATOR_HOST=" + server.Host()}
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
}

// TestRolesGenerationCommandsTakeADCAndPrintNoCredential: both commands take their credentials
// from Application Default Credentials, here the file GOOGLE_APPLICATION_CREDENTIALS names, and
// print no part of it. That file's type is one no client knows, so the client refuses it naming
// that type, which only the file holds. storage.NewClient detects credentials before any request,
// and credentials.DetectDefault reads the file GOOGLE_APPLICATION_CREDENTIALS names and answers its
// refusal before it would look for a metadata server, so those runs make no request. An --object
// that is no gs:// address is a usage error before the client looks for credentials, so it names
// neither the file's type nor the address.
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
