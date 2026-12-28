package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseAssertionsRejectUnsafeObservations(t *testing.T) {
	good := observations{
		Digest:                baseGraphDigest,
		MutatedDigest:         mutatedGraphDigest,
		StepRefused:           true,
		StepReadRequests:      1,
		PreviewSucceeded:      true,
		PreviewHasGateCreate:  true,
		CLIExit:               0,
		CLIConfigMapRequests:  1,
		BrokerStarted:         true,
		BrokerGETStatus:       404,
		BrokerGETBody:         json.RawMessage(`{"error":"no_row","hold_read":false}`),
		BrokerOIDCDiscovery:   1,
		BrokerOIDCJWKS:        1,
		BrokerTablesUnchanged: true,
		RefusedStatuses: map[string]int{
			"HEAD /v1/nats-hold":                 405,
			"GET /v1/nats-hold/records":          401,
			"GET /v1/nats-hold/cutover":          401,
			"PUT /v1/nats-hold":                  401,
			"POST /v1/nats-hold/restore":         401,
			"PUT /v1/nats-hold/records":          401,
			"DELETE /v1/nats-hold/records":       401,
			"PUT /v1/nats-hold/cutover":          401,
			"GET /v1/pending":                    403,
			"POST /v1/requests":                  401,
			"GET /v1/nats-hold (unlisted)":       403,
			"GET /v1/nats-hold (wrong-audience)": 401,
		},
	}
	if err := checkObservations(good, baseGraphDigest); err != nil {
		t.Fatalf("valid observations refused: %v", err)
	}
	for _, row := range []struct {
		name   string
		change func(*observations)
	}{
		{"wrong digest", func(o *observations) { o.Digest = o.MutatedDigest }},
		{"graph mutation ignored", func(o *observations) { o.MutatedDigest = o.Digest }},
		{"forbidden read accepted", func(o *observations) { o.StepRefused = false }},
		{"step read never reached fixture", func(o *observations) { o.StepReadRequests = 0 }},
		{"step read leaked secret", func(o *observations) { o.StepLeakedSecret = true }},
		{"preview failed", func(o *observations) { o.PreviewSucceeded = false }},
		{"preview omitted gate resource", func(o *observations) { o.PreviewHasGateCreate = false }},
		{"preview creates Job", func(o *observations) { o.PreviewJobs = 1 }},
		{"preview mints", func(o *observations) { o.PreviewMints = 1 }},
		{"preview reads hold", func(o *observations) { o.PreviewHoldReads = 1 }},
		{"preview issues fixture request", func(o *observations) { o.PreviewRequests = 1 }},
		{"CLI false success", func(o *observations) { o.CLIEnvelopeProblem = "the command claimed a reading for a refused read" }},
		{"CLI wrong reason", func(o *observations) { o.CLIEnvelopeProblem = "the envelope's reason is invalid_input" }},
		{"CLI nonzero exit", func(o *observations) { o.CLIExit = 1 }},
		{"CLI skipped ConfigMap read", func(o *observations) { o.CLIConfigMapRequests = 0 }},
		{"CLI started Job on refusal", func(o *observations) { o.CLIJobs = 1 }},
		{"sole reader startup refused", func(o *observations) { o.BrokerStarted = false }},
		{"GET unauthenticated", func(o *observations) { o.BrokerGETStatus = 401 }},
		{"legacy no row", func(o *observations) { o.BrokerGETBody = json.RawMessage(`{"error":"no_row"}`) }},
		{"hold_read true", func(o *observations) { o.BrokerGETBody = json.RawMessage(`{"error":"no_row","hold_read":true}`) }},
		{"broker skipped OIDC verification", func(o *observations) { o.BrokerOIDCJWKS = 0 }},
		{"broker mutated hold tables", func(o *observations) { o.BrokerTablesUnchanged = false }},
		{"reader admitted to write", func(o *observations) { o.RefusedStatuses["PUT /v1/nats-hold"] = 200 }},
		{"reader hit unregistered route", func(o *observations) { o.RefusedStatuses["GET /v1/pending"] = 404 }},
		{"route control omitted", func(o *observations) { delete(o.RefusedStatuses, "HEAD /v1/nats-hold") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			copyObs := good
			copyObs.RefusedStatuses = make(map[string]int, len(good.RefusedStatuses))
			for key, value := range good.RefusedStatuses {
				copyObs.RefusedStatuses[key] = value
			}
			row.change(&copyObs)
			if err := checkObservations(copyObs, baseGraphDigest); err == nil {
				t.Fatal("unsafe release evidence accepted")
			}
		})
	}
}

func TestReleaseHarnessRequiresImmutableInputs(t *testing.T) {
	script := filepath.Join("..", "..", "scripts", "early-provider-release-check.sh")
	for _, row := range []struct {
		name, release, commit, image string
	}{
		{"missing inputs", "", "", ""},
		{"mutable image", "envoy-infra-v1.2.3", strings.Repeat("a", 40), "ghcr.io/cybermonklabs/legion/envoy:latest"},
		{"short commit", "envoy-infra-v1.2.3", "abc123", "ghcr.io/cybermonklabs/legion/envoy@sha256:" + strings.Repeat("b", 64)},
		{"wrong repository image", "envoy-infra-v1.2.3", strings.Repeat("a", 40), "ghcr.io/example/other@sha256:" + strings.Repeat("b", 64)},
	} {
		t.Run(row.name, func(t *testing.T) {
			command := exec.Command("bash", script, "--out", filepath.Join(t.TempDir(), "evidence"))
			command.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"EARLY_PROVIDER_RELEASE=" + row.release,
				"EARLY_PROVIDER_MERGE_COMMIT=" + row.commit,
				"EARLY_PROVIDER_ENVOY_IMAGE=" + row.image,
			}
			output, err := command.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 {
				t.Fatalf("invalid immutable inputs: exit %v, output %s; want refusal exit 2", err, output)
			}
			if strings.Contains(string(output), "No such file") {
				t.Fatalf("release harness is absent: %s", output)
			}
		})
	}
}

func TestReleaseArtifactEvidenceRejectsWrongProvenanceAndMissingTokens(t *testing.T) {
	source := strings.Repeat("a", 40)
	identity := "https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-infra.yaml@refs/heads/main"
	certificate := map[string]string{
		"subjectAlternativeName": identity,
		"sourceRepositoryURI":    "https://github.com/cybermonklabs/legion",
		"sourceRepositoryRef":    "refs/heads/main",
		"sourceRepositoryDigest": source,
		"runnerEnvironment":      "github-hosted",
	}
	encode := func(c map[string]string) []byte {
		t.Helper()
		data, err := json.Marshal([]any{map[string]any{
			"verificationResult": map[string]any{
				"signature": map[string]any{"certificate": c},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	gotDigest, err := checkProvenance(encode(certificate), identity, source)
	if err != nil || gotDigest != source {
		t.Fatalf("matching verified provenance refused: digest=%q err=%v", gotDigest, err)
	}
	for _, field := range []string{"subjectAlternativeName", "sourceRepositoryURI", "sourceRepositoryRef", "sourceRepositoryDigest", "runnerEnvironment"} {
		t.Run(field, func(t *testing.T) {
			copyCert := map[string]string{}
			for key, value := range certificate {
				copyCert[key] = value
			}
			copyCert[field] = "wrong"
			if _, err := checkProvenance(encode(copyCert), identity, source); err == nil {
				t.Fatal("wrong provenance accepted")
			}
		})
	}
	schema := []byte(`{"name":"envoy-infra","version":"1.2.3","functions":{"envoy-infra:index:readLayoutStep":{},"envoy-infra:index:declaredGraphDigest":{}},"resources":{"envoy-infra:index:CensusGate":{"isComponent":false}}}`)
	if err := checkSchema(schema, "1.2.3"); err != nil {
		t.Fatalf("release schema refused: %v", err)
	}
	for _, token := range []string{"envoy-infra:index:readLayoutStep", "envoy-infra:index:declaredGraphDigest", "envoy-infra:index:CensusGate"} {
		t.Run(token, func(t *testing.T) {
			mutated := []byte(strings.ReplaceAll(string(schema), token, "absent"))
			if err := checkSchema(mutated, "1.2.3"); err == nil {
				t.Fatal("missing released token accepted")
			}
		})
	}
}

func TestRefusedCLIEnvelopeCannotClaimSuccess(t *testing.T) {
	commit := strings.Repeat("a", 40)
	valid := `{"schemaVersion":1,"runId":"123","attempt":"1","commit":"` + commit + `","reading":null,"reason":{"code":"layout_unreadable","message":"ConfigMap read forbidden"}}` + "\n"
	if err := checkRefusedEnvelope([]byte(valid), "123", "1", commit); err != nil {
		t.Fatalf("refused read envelope rejected: %v", err)
	}
	for _, row := range []struct{ name, output string }{
		{"false success", strings.ReplaceAll(valid, `"reading":null`, `"reading":{"encoding":"gzip+base64","data":"AAAA"}`)},
		{"missing reason", strings.ReplaceAll(valid, `{"code":"layout_unreadable","message":"ConfigMap read forbidden"}`, `null`)},
		{"wrong reason", strings.ReplaceAll(valid, "layout_unreadable", "invalid_input")},
		{"another run", strings.ReplaceAll(valid, `"runId":"123"`, `"runId":"124"`)},
		{"another attempt", strings.ReplaceAll(valid, `"attempt":"1"`, `"attempt":"2"`)},
		{"another commit", strings.ReplaceAll(valid, commit, strings.Repeat("b", 40))},
		{"trailing envelope", valid + valid},
		{"trailing diagnostic", valid + "success\n"},
		{"legacy output", "{}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := checkRefusedEnvelope([]byte(row.output), "123", "1", commit); err == nil {
				t.Fatal("invalid failed-read envelope accepted")
			}
		})
	}
}

func TestReleaseArchiveRejectsWrongAndAmbiguousChecksums(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "envoy-infra-linux-amd64.tar.gz")
	if err := os.WriteFile(archive, []byte("literal release archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("literal release archive"))
	line := hex.EncodeToString(digest[:]) + "  " + filepath.Base(archive) + "\n"
	got, err := checkArchiveChecksum(archive, []byte(line))
	if err != nil || got != hex.EncodeToString(digest[:]) {
		t.Fatalf("valid archive refused: got=%q err=%v", got, err)
	}
	for _, row := range []struct{ name, sums string }{
		{"wrong digest", strings.Repeat("0", 64) + "  " + filepath.Base(archive) + "\n"},
		{"missing archive", hex.EncodeToString(digest[:]) + "  another.tar.gz\n"},
		{"duplicate archive", line + line},
		{"malformed digest", "not-a-digest  " + filepath.Base(archive) + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := checkArchiveChecksum(archive, []byte(row.sums)); err == nil {
				t.Fatal("unbound archive accepted")
			}
		})
	}
}

func TestReleaseHarnessRefusesExistingEvidenceDirectory(t *testing.T) {
	dir := t.TempDir()
	evidence := filepath.Join(dir, "evidence")
	if err := os.Mkdir(evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(evidence, "retained")
	if err := os.WriteFile(sentinel, []byte("retain this evidence"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", filepath.Join("..", "..", "scripts", "early-provider-release-check.sh"), "--out", evidence)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"EARLY_PROVIDER_RELEASE=envoy-infra-v1.2.3",
		"EARLY_PROVIDER_MERGE_COMMIT=" + strings.Repeat("a", 40),
		"EARLY_PROVIDER_ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@sha256:" + strings.Repeat("b", 64),
	}
	output, err := command.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 {
		t.Fatalf("existing output: exit %v, output %s; want refusal exit 2", err, output)
	}
	retained, err := os.ReadFile(sentinel)
	if err != nil || string(retained) != "retain this evidence" {
		t.Fatalf("existing evidence changed: %q, %v", retained, err)
	}
}

func TestFixtureCLISubcommandsValidateChecksumAndProvenance(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "pulumi-resource-envoy-infra-v1.2.3-linux-amd64.tar.gz")
	if err := os.WriteFile(archive, []byte("plugin bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("plugin bytes"))
	hexSum := hex.EncodeToString(sum[:])
	sumsPath := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(hexSum+"  "+filepath.Base(archive)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"check-checksum", "--archive", archive, "--sums", sumsPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("check-checksum exit %d, stderr %s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != hexSum {
		t.Fatalf("check-checksum printed %q, want %q", stdout.String(), hexSum)
	}

	source := strings.Repeat("c", 40)
	identity := "https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main"
	provPath := filepath.Join(dir, "image-prov.json")
	provJSON := `[{"verificationResult":{"signature":{"certificate":{"subjectAlternativeName":"` + identity + `","sourceRepositoryURI":"https://github.com/cybermonklabs/legion","sourceRepositoryRef":"refs/heads/main","sourceRepositoryDigest":"` + source + `","runnerEnvironment":"github-hosted"}}}}]`
	if err := os.WriteFile(provPath, []byte(provJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"check-provenance", "--file", provPath, "--identity", identity}, &stdout, &stderr); code != 0 {
		t.Fatalf("check-provenance exit %d, stderr %s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != source {
		t.Fatalf("check-provenance printed %q, want %q", stdout.String(), source)
	}
}
