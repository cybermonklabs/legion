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

// TestOnlyAConversionsRequestHoldsACheckedHead: the request and the receipt of a conversion hold the
// checked head, its revision exact beyond a float's range, and those of a routine raise hold no such
// member.
func TestOnlyAConversionsRequestHoldsACheckedHead(t *testing.T) {
	t.Parallel()
	routine, conversion := fixtureActivationRequest(), fixtureActivationRequest()
	conversion.CheckedHead = policyrev.CheckedHead{Revision: 9007199254740993, SnapshotDigest: "sha256:s1"}
	const member = `"checked_head":{"revision":"9007199254740993","snapshot_digest":"sha256:s1"}`
	for _, row := range []struct {
		name    string
		request policyrev.ActivationRequest
		says    int
	}{{"a routine raise", routine, 0}, {"a conversion", conversion, 1}} {
		data, err := json.Marshal(row.request)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), member) != row.says || strings.Count(string(data), checkedHeadMember) != row.says {
			t.Errorf("the request of %s is %s; want %s in it %d times", row.name, data, member, row.says)
		}
		if read, err := parseActivationRequest(data); err != nil || !reflect.DeepEqual(read, row.request) {
			t.Errorf("the request of %s reads back as %+v, %v; want %+v", row.name, read, err, row.request)
		}
		receipt, err := policy.CanonicalJSON(newPolicyActivationReceipt(policyrev.ActivationReceipt{Request: row.request}))
		if err != nil || strings.Count(string(receipt), member) != row.says || strings.Count(string(receipt), checkedHeadMember) != row.says {
			t.Errorf("the receipt of %s is %s, %v; want %s in it %d times", row.name, receipt, err, member, row.says)
		}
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
		{"a checked_head that is a string", with(checkedHeadMember, `"1"`), "checked_head is not one JSON object"},
		{"a null checked_head", with(checkedHeadMember, `null`), "checked_head is not one JSON object"},
		{"a checked_head with no revision", with(checkedHeadMember, `{"snapshot_digest":"sha256:s1"}`), "has no checked_head.revision,"},
		{"a checked_head with no snapshot_digest", with(checkedHeadMember, `{"revision":"1"}`), "has no checked_head.snapshot_digest,"},
		{"an extra member of checked_head", with(checkedHeadMember, `{"revision":"1","snapshot_digest":"sha256:s1","generation":"1"}`), "holds checked_head.generation, which is no member"},
		{"a checked revision that is a number", with(checkedHeadMember, `{"revision":1,"snapshot_digest":"sha256:s1"}`), "checked_head.revision is not a string"},
		{"checked revision 0", with(checkedHeadMember, `{"revision":"0","snapshot_digest":"sha256:s1"}`), `checked_head.revision "0" is not a decimal whole number above zero`},
		{"a checked revision with a leading zero", with(checkedHeadMember, `{"revision":"01","snapshot_digest":"sha256:s1"}`), `checked_head.revision "01" is not a decimal whole number above zero`},
		{"an empty checked digest", with(checkedHeadMember, `{"revision":"1","snapshot_digest":""}`), "checked_head.snapshot_digest is empty"},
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
