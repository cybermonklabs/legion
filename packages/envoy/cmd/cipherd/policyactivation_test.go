package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testport"
)

const activationRequestJSON = `{
  "request_version": 1,
  "request_id": "activate-2-f2-c2",
  "generation": "2",
  "profile_file_digest": "sha256:f2",
  "configuration_digest": "sha256:c2",
  "addresses": ["https://a.example", "https://b.example"],
  "apply": {"repository": "example/deploy", "commit": "0123abcd", "workflow_run": "77", "attempt": "1"}
}
`

const (
	activationTargetRefusal          = "the activation request does not name the candidate this process prepared"
	committedActivationTarget        = "committed revision 2, generation 2 (file sha256:f2, configuration sha256:c2) at https://a.example, https://b.example"
	activationWithDifferentAddresses = "generation 2 (file sha256:f2, configuration sha256:c2) at https://a.example, https://c.example"
	activationWithDifferentConfig    = "generation 2 (file sha256:f2, configuration sha256:other-configuration) at https://a.example, https://b.example"
)

func fixtureActivationRequest() policyrev.ActivationRequest {
	return policyrev.ActivationRequest{
		Version:             1,
		ID:                  "activate-2-f2-c2",
		ProfileGeneration:   "2",
		ProfileFileDigest:   "sha256:f2",
		ConfigurationDigest: "sha256:c2",
		Addresses:           []string{"https://a.example", "https://b.example"},
		Apply:               policyrev.ActivationApply{Repository: "example/deploy", Commit: "0123abcd", WorkflowRun: "77", Attempt: "1"},
	}
}

func TestReadActivationRequestReadsWhatTheApplyRenders(t *testing.T) {
	t.Parallel()
	request, err := readActivationRequest(writeTempFile(t, "request.json", []byte(activationRequestJSON)))
	if want := fixtureActivationRequest(); err != nil || !reflect.DeepEqual(request, want) {
		t.Fatalf("readActivationRequest = %+v, %v; want %+v", request, err, want)
	}
}

func TestReadActivationRequestNamesTheMemberItRefuses(t *testing.T) {
	t.Parallel()
	base := identityObject(t, activationRequestJSON)
	apply := identityObject(t, string(base["apply"]))
	with := func(member, value string) string { return identityText(t, withMember(base, member, value)) }
	without := func(object map[string]json.RawMessage, member string) map[string]json.RawMessage {
		object = maps.Clone(object)
		delete(object, member)
		return object
	}

	type fault struct{ name, file, says string }
	faults := []fault{
		{"text that is not JSON", "request_version: 1\n", "is not one JSON object"},
		{"an empty file", "", "is not one JSON object"},
		{"null", "null", "is not one JSON object"},
		{"an array", "[" + activationRequestJSON + "]", "is not one JSON object"},
		{"two objects", activationRequestJSON + activationRequestJSON, "is not one JSON object"},
		{"a member named twice", `{"generation":"2",` + activationRequestJSON[1:], "is not one JSON object"},
		{"an extra member", with("snapshot_digest", `"sha256:s2"`), "holds snapshot_digest, which is no member"},
		{"request_version 2", with("request_version", `2`), "request_version is 2"},
		{"request_version 2 with a member of its own", identityText(t, withMember(withMember(base, "request_version", `2`), "expires", `"never"`)), "request_version is 2"},
		{"request_version as a string", with("request_version", `"1"`), "request_version is not a version"},
		{"an empty request_id", with("request_id", `""`), "request_id is empty"},
		{"a request_id that ends with a space", with("request_id", `"activate-2 "`), `request_id "activate-2 " begins or ends with a space`},
		{"a request_id that is a number", with("request_id", `5`), "request_id is not a string"},
		{"a generation that is a number", with("generation", `2`), "generation is not a string"},
		{"a null digest", with("profile_file_digest", `null`), "profile_file_digest is not a string"},
		{"a digest that is a number", with("configuration_digest", `5`), "configuration_digest is not a string"},
		{"addresses that is a string", with("addresses", `"https://a.example"`), "addresses is not an array of strings"},
		{"an address that is a number", with("addresses", `["https://a.example",5]`), "addresses is not an array of strings"},
		{"no address", with("addresses", `[]`), "addresses is empty"},
		{"an empty address", with("addresses", `["https://a.example",""]`), "addresses holds an empty address"},
		{"one address twice", with("addresses", `["https://a.example","https://a.example"]`), "addresses names https://a.example twice: the two deployments did not render distinct origins"},
		{"apply that is an array", with("apply", `[]`), "apply is not one JSON object"},
		{"an extra member of apply", with("apply", identityText(t, withMember(apply, "actor", `"ada"`))), "holds apply.actor, which is no member"},
		{"an attempt that is a number", with("apply", identityText(t, withMember(apply, "attempt", `1`))), "apply.attempt is not a string"},
	}
	for _, generation := range []string{"", "0", "-1", "+2", "02", "1.5", "two", "9223372036854775808"} {
		faults = append(faults, fault{fmt.Sprintf("generation %q", generation), with("generation", `"`+generation+`"`), fmt.Sprintf("generation %q is not a decimal whole number above zero", generation)})
	}
	for _, member := range activationRequestMembers {
		faults = append(faults, fault{"no " + member, identityText(t, without(base, member)), "has no " + member + ","})
	}
	for _, member := range activationApplyMembers {
		faults = append(faults, fault{"no apply." + member, with("apply", identityText(t, without(apply, member))), "has no apply." + member + ","})
	}
	for _, row := range faults {
		t.Run(row.name, func(t *testing.T) {
			path := writeTempFile(t, "request.json", []byte(row.file))
			request, err := readActivationRequest(path)
			if err == nil || !strings.Contains(err.Error(), row.says) || !strings.Contains(err.Error(), path) || !reflect.DeepEqual(request, policyrev.ActivationRequest{}) {
				t.Fatalf("readActivationRequest of a file with %s = %+v, %v; want no request and an error naming %s and saying %q", row.name, request, err, path, row.says)
			}
		})
	}
}

func TestPolicyActivationRefusesItsUsageAndItsRequestFile(t *testing.T) {
	t.Parallel()
	request, file := "--"+policyActivationRequestFlag, "--"+policyActivationRequestFileFlag
	good := writeTempFile(t, "request.json", []byte(activationRequestJSON))
	bad := writeTempFile(t, "bad.json", []byte("{}"))
	absent := filepath.Join(t.TempDir(), "absent.json")
	for _, row := range []struct {
		args []string
		says string
	}{
		{nil, policyActivationUsage},
		{[]string{"activate-2-f2-c2"}, policyActivationUsage},
		{[]string{request, " "}, policyActivationUsage},
		{[]string{file, ""}, policyActivationUsage},
		{[]string{request, "activate-2-f2-c2", file, good}, policyActivationUsage},
		{[]string{request, "activate-2-f2-c2", "extra"}, policyActivationUsage},
		{[]string{"--json", request, "activate-2-f2-c2"}, policyActivationUsage},
		{[]string{file, absent}, absent + " cannot be read: it does not exist"},
		{[]string{file, bad}, bad + ": has no request_version"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runPolicyActivation(t.Context(), row.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.says) {
			t.Errorf("policy-activation %q = exit %d, stdout %q, stderr %q; want exit 2, nothing on stdout and %q", row.args, code, stdout.String(), stderr.String(), row.says)
		}
	}
}

func TestPolicyActivationThatCannotReadTheDatabaseIsUnknown(t *testing.T) {
	t.Setenv("BROKER_DATABASE_URL", "postgres://broker@"+testport.Refused(t)+"/broker?sslmode=disable")
	var stdout, stderr bytes.Buffer
	code := runPolicyActivation(t.Context(), []string{"--" + policyActivationRequestFlag, "activate-2-f2-c2"}, &stdout, &stderr)
	if code != exitUnknown || stdout.Len() != 0 || !strings.Contains(stderr.String(), "connect to Postgres") {
		t.Fatalf("policy-activation on an unreachable database = exit %d, stdout %q, stderr %q; want exit %d and the connect error", code, stdout.String(), stderr.String(), exitUnknown)
	}
}

func TestPolicyActivationRequestFileMustMatchTheCommittedTarget(t *testing.T) {
	t.Parallel()
	base := fixtureRevision(1, "ada@example.com", time.Now())
	database, st := seedHead(t, 1, base)
	request := fixtureActivationRequest()
	candidate := fixtureRevision(2, "bea@example.com", time.Now())
	candidate.Base = 1
	candidate.ProfileFileDigest, candidate.ConfigurationDigest = request.ProfileFileDigest, request.ConfigurationDigest
	for i, address := range request.Addresses {
		process := fmt.Sprintf("broker-%d", i+1)
		row := store.PolicyReplica{
			Process: process, Pod: process, Serves: address, AccessDigest: "sha256:fixture-access",
			ProfileGeneration: base.ProfileGeneration, ProfileFileDigest: base.ProfileFileDigest,
			ConfigurationDigest: base.ConfigurationDigest, SnapshotDigest: base.SnapshotDigest,
			PreparedGeneration: candidate.ProfileGeneration, PreparedProfileFileDigest: candidate.ProfileFileDigest,
			PreparedConfigurationDigest: candidate.ConfigurationDigest, PreparedSnapshotDigest: candidate.SnapshotDigest,
			PreparedAt: candidate.Started, Serving: true, LiveFor: time.Minute,
		}
		if _, err := st.RegisterPolicyReplica(t.Context(), row); err != nil {
			t.Fatalf("register %s: %v", process, err)
		}
	}
	if _, committed, err := st.ActivatePolicy(t.Context(), request, candidate); err != nil || !committed {
		t.Fatalf("seed the activation receipt: committed %t, %v", committed, err)
	}
	binary := buildBroker(t)
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runBinary(t, binary, []string{"BROKER_DATABASE_URL=" + database}, append([]string{"policy-activation"}, args...)...)
	}
	mount := func(request policyrev.ActivationRequest) string {
		t.Helper()
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return writeTempFile(t, "request.json", data)
	}

	code, original, stderr := run("--request", "activate-2-f2-c2")
	if code != 0 || stderr != "" || strings.Count(original, "\n") != 1 || !strings.HasSuffix(original, "\n") {
		t.Fatalf("policy-activation --request = exit %d, stdout %q, stderr %q; want one receipt line and exit 0", code, original, stderr)
	}
	fields := identityObject(t, original)
	if got := string(fields["apply"]); got != `{"attempt":"1","commit":"0123abcd","repository":"example/deploy","workflow_run":"77"}` {
		t.Fatalf("the stored receipt reports apply %s; want the original deploy, commit 0123abcd, run 77, attempt 1", got)
	}
	if got := string(fields["addresses"]); got != `["https://a.example","https://b.example"]` {
		t.Fatalf("the stored receipt reports addresses %s; want https://a.example and https://b.example", got)
	}

	retry := request
	retry.Addresses = []string{"https://b.example", "https://a.example"}
	retry.Apply = policyrev.ActivationApply{Repository: "example/retry", Commit: "abcd0123", WorkflowRun: "78", Attempt: "2"}
	if code, stdout, stderr := run("--request-file", mount(retry)); code != 0 || stdout != original || stderr != "" {
		t.Errorf("policy-activation --request-file after a later apply = exit %d, stdout %q, stderr %q; want exit 0 and the original receipt %q", code, stdout, stderr, original)
	}

	otherAddresses, otherConfiguration := request, request
	otherAddresses.Addresses = []string{"https://c.example", "https://a.example"}
	otherConfiguration.ConfigurationDigest = "sha256:other-configuration"
	for _, row := range []struct {
		name    string
		request policyrev.ActivationRequest
		target  string
	}{
		{"different addresses", otherAddresses, activationWithDifferentAddresses},
		{"different configuration", otherConfiguration, activationWithDifferentConfig},
	} {
		code, stdout, stderr := run("--request-file", mount(row.request))
		wantTargets := committedActivationTarget + ", and this one names " + row.target
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "policy-activation: --request-file ") ||
			!strings.Contains(stderr, activationTargetRefusal) || !strings.Contains(stderr, wantTargets) {
			t.Errorf("policy-activation --request-file with %s = exit %d, stdout %q, stderr %q; want exit 2, empty stdout and %q naming %q",
				row.name, code, stdout, stderr, activationTargetRefusal, wantTargets)
		}
	}
}

func TestPolicyActivationReceiptDocument(t *testing.T) {
	t.Parallel()
	line, err := policy.CanonicalJSON(newPolicyActivationReceipt(policyrev.ActivationReceipt{
		Request:        fixtureActivationRequest(),
		SnapshotDigest: "sha256:s2",
		Revision:       9007199254740993,
		Processes: []policyrev.ActivationProcess{
			{Process: "a-1", Pod: "broker-a-1", Serves: "https://a.example", SnapshotDigest: "sha256:s2", AccessDigest: "a1"},
			{Process: "b-1", Pod: "broker-b-1", Serves: "https://b.example", SnapshotDigest: "sha256:s2", AccessDigest: "b1"},
		},
		CommittedAt: time.Date(2026, 12, 7, 10, 0, 0, 123456000, time.FixedZone("CET", 3600)),
	}))
	want := `{"addresses":["https://a.example","https://b.example"],` +
		`"apply":{"attempt":"1","commit":"0123abcd","repository":"example/deploy","workflow_run":"77"},` +
		`"committed_at":"2026-12-07T09:00:00.123456Z","configuration_digest":"sha256:c2","generation":"2","identity_version":1,` +
		`"processes":[{"access_digest":"a1","pod":"broker-a-1","process":"a-1","serves":"https://a.example","snapshot_digest":"sha256:s2"},{"access_digest":"b1","pod":"broker-b-1","process":"b-1","serves":"https://b.example","snapshot_digest":"sha256:s2"}],` +
		`"profile_file_digest":"sha256:f2","request_id":"activate-2-f2-c2","revision":"9007199254740993","snapshot_digest":"sha256:s2"}`
	if err != nil || string(line) != want {
		t.Fatalf("the receipt = %s, %v; want\n%s", line, err, want)
	}
}
