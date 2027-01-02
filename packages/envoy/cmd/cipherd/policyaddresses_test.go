package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testport"
)

var inventoryReadAt = time.Date(2026, 12, 7, 9, 0, 5, 0, time.UTC)

func fixtureInventory() *policyInventory {
	return newPolicyInventory(inventoryReadAt, store.PolicyInventory{Addresses: []store.PolicyAddress{
		{Serves: "https://a.example", Processes: []store.PolicyReplica{
			{Process: "a-1", Pod: "broker-a-1", Serves: "https://a.example", ProfileGeneration: 1, ProfileFileDigest: "sha256:f1", ConfigurationDigest: "sha256:c1", SnapshotDigest: "sha256:s1",
				PreparedGeneration: 9007199254740993, PreparedProfileFileDigest: "sha256:f2", PreparedConfigurationDigest: "sha256:c2", PreparedSnapshotDigest: "sha256:s2",
				PreparedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.FixedZone("CET", 3600)), Serving: true, RegisteredAt: time.Date(2026, 12, 7, 8, 30, 0, 0, time.UTC), SeenAt: time.Date(2026, 12, 7, 9, 0, 4, 500000000, time.UTC), Live: true},
			{Process: "a-2", Serves: "https://a.example", ProfileGeneration: 1, ProfileFileDigest: "sha256:f1", ConfigurationDigest: "sha256:c1", SnapshotDigest: "sha256:s1",
				Draining: true, SeenAt: time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)},
		}},
		{Serves: "https://b.example"},
	}, Ended: []store.EndedReplica{
		{Process: "a-0", Serves: "https://a.example", EndedAt: time.Date(2026, 12, 7, 8, 10, 0, 0, time.UTC)},
		{Process: "b-1", Pod: "broker-b-1", Serves: "https://b.example", RegisteredAt: time.Date(2026, 12, 7, 8, 20, 0, 0, time.UTC), EndedAt: time.Date(2026, 12, 7, 8, 40, 0, 0, time.UTC), Proved: true},
	}, CompleteFrom: time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC), CompleteTo: time.Date(2026, 12, 7, 9, 0, 4, 900000000, time.UTC)})
}

const fixtureInventoryAddresses = `"addresses":[{"processes":[` +
	`{"active_configuration_digest":"sha256:c1","active_generation":"1","active_profile_file_digest":"sha256:f1","active_snapshot_digest":"sha256:s1",` +
	`"draining":false,"live":true,"pod":"broker-a-1","prepared_at":"2026-12-07T09:00:00Z","prepared_configuration_digest":"sha256:c2","prepared_generation":"9007199254740993",` +
	`"prepared_profile_file_digest":"sha256:f2","prepared_snapshot_digest":"sha256:s2","process":"a-1","registered_at":"2026-12-07T08:30:00Z","seen_at":"2026-12-07T09:00:04.5Z","serves":"https://a.example","serving":true},` +
	`{"active_configuration_digest":"sha256:c1","active_generation":"1","active_profile_file_digest":"sha256:f1","active_snapshot_digest":"sha256:s1",` +
	`"draining":true,"live":false,"pod":"","prepared_at":"","prepared_configuration_digest":"","prepared_generation":"0",` +
	`"prepared_profile_file_digest":"","prepared_snapshot_digest":"","process":"a-2","registered_at":"","seen_at":"2026-12-07T08:00:00Z","serves":"https://a.example","serving":false}` +
	`],"serves":"https://a.example"},{"processes":[],"serves":"https://b.example"}],` +
	`"covered":{"from":"2026-12-07T07:00:00Z","to":"2026-12-07T09:00:04.9Z"},"ended":[` +
	`{"ended_at":"2026-12-07T08:10:00Z","pod":"","process":"a-0","proved":false,"registered_at":"","serves":"https://a.example"},` +
	`{"ended_at":"2026-12-07T08:40:00Z","pod":"broker-b-1","process":"b-1","proved":true,"registered_at":"2026-12-07T08:20:00Z","serves":"https://b.example"}` +
	`],"identity_version":1,`

// uncoveredInventory is the part of the document of a database that names no process and no address, and
// whose record of ended ones covers nothing.
const uncoveredInventory = `"addresses":[],"covered":{"from":"","to":""},"ended":[],"identity_version":1,`

func TestPolicyInventoryDocument(t *testing.T) {
	t.Parallel()
	waiting := fixtureInventory()
	waiting.answer("activate-2", false, []string{"https://b.example: no process of this candidate"})
	ready := fixtureInventory()
	ready.answer("activate-2", true, nil)
	empty := newPolicyInventory(inventoryReadAt, store.PolicyInventory{})
	empty.answer("activate-2", true, nil)
	for _, row := range []struct {
		name      string
		inventory *policyInventory
		want      string
	}{
		{"no request", fixtureInventory(), `{` + fixtureInventoryAddresses + `"read_at":"2026-12-07T09:00:05Z"}`},
		{"a request that waits", waiting, `{` + fixtureInventoryAddresses + `"prepared":false,"read_at":"2026-12-07T09:00:05Z","request_id":"activate-2","waiting":["https://b.example: no process of this candidate"]}`},
		{"a prepared request", ready, `{` + fixtureInventoryAddresses + `"prepared":true,"read_at":"2026-12-07T09:00:05Z","request_id":"activate-2","waiting":[]}`},
		{"no address", newPolicyInventory(inventoryReadAt, store.PolicyInventory{}), `{` + uncoveredInventory + `"read_at":"2026-12-07T09:00:05Z"}`},
		{"a request over no address is never prepared", empty, `{` + uncoveredInventory + `"prepared":false,"read_at":"2026-12-07T09:00:05Z","request_id":"activate-2","waiting":[]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			line, err := policy.CanonicalJSON(row.inventory)
			if err != nil || string(line) != row.want {
				t.Fatalf("the document = %s, %v; want\n%s", line, err, row.want)
			}
		})
	}
}

func TestPolicyInventoryLinesNameLiveAndSilentProcesses(t *testing.T) {
	t.Parallel()
	const listed = "https://a.example live=1\n" +
		"  a-1 generation=1 profile_file=sha256:f1 configuration=sha256:c1 snapshot=sha256:s1 serving=true\n" +
		"  a-2 silent since 2026-12-07T08:00:00Z\n" +
		"https://b.example live=0\n"
	inventory := fixtureInventory()
	var lines strings.Builder
	inventory.writeLines(&lines)
	if lines.String() != listed {
		t.Fatalf("the lines = %q, want %q", lines.String(), listed)
	}
	inventory.answer("activate-2", false, []string{"https://b.example: no process of this candidate"})
	lines.Reset()
	inventory.writeLines(&lines)
	if want := listed + "request activate-2 prepared=false\n"; lines.String() != want {
		t.Fatalf("the lines with a request = %q, want %q", lines.String(), want)
	}
}

func TestPolicyInventoryExit(t *testing.T) {
	t.Parallel()
	none := newPolicyInventory(inventoryReadAt, store.PolicyInventory{})
	unserved := newPolicyInventory(inventoryReadAt, store.PolicyInventory{Addresses: []store.PolicyAddress{{Serves: "https://a.example"}, {Serves: "https://b.example"}}})
	asked := func(inventory policyInventory, ready bool, waiting ...string) *policyInventory {
		inventory.answer("activate-2", ready, waiting)
		return &inventory
	}
	for _, row := range []struct {
		name      string
		inventory *policyInventory
		exit      int
		says      []string
	}{
		{"a listing", fixtureInventory(), 0, nil},
		{"a listing of addresses with no process", unserved, exitUnknown, []string{"UNKNOWN: addresses are recorded with no process at any of them", "https://a.example, https://b.example"}},
		{"a listing of nothing", none, exitUnknown, []string{"UNKNOWN: no address is recorded at all"}},
		{"a prepared request", asked(*fixtureInventory(), true), 0, nil},
		{"a request that waits", asked(*fixtureInventory(), false, "https://b.example: no process of this candidate", "the request names x; this database records y"), 1,
			[]string{"activate-2 is not prepared", "https://b.example: no process of this candidate", "the request names x; this database records y"}},
		{"a request over no address", asked(*none, false, "https://a.example: no process of this candidate"), exitUnknown, []string{"UNKNOWN", "activate-2", "no address is recorded at all"}},
		{"a request over no address, called ready", asked(*none, true), exitUnknown, []string{"UNKNOWN", "activate-2", "no address is recorded at all"}},
		{"a request over no process", asked(*unserved, false, "https://a.example: no process of this candidate"), exitUnknown,
			[]string{"UNKNOWN", "activate-2", "addresses are recorded with no process at any of them", "https://a.example, https://b.example"}},
		{"a request over no process, called ready", asked(*unserved, true), exitUnknown, []string{"UNKNOWN", "activate-2", "addresses are recorded with no process at any of them"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stderr strings.Builder
			code := row.inventory.exit("BROKER_DATABASE_URL fixture", &stderr)
			if code != row.exit || row.exit == 0 && stderr.Len() != 0 {
				t.Fatalf("exit %d, stderr %q; want exit %d", code, stderr.String(), row.exit)
			}
			for _, says := range row.says {
				if !strings.Contains(stderr.String(), says) {
					t.Errorf("exit %d with stderr %q, which does not say %q", code, stderr.String(), says)
				}
			}
		})
	}
}

// TestPolicyInventoryIsServedOnlyByEveryProcess: a request is served once every registered process,
// a draining or silent one included, serves its generation and both digests.
func TestPolicyInventoryIsServedOnlyByEveryProcess(t *testing.T) {
	t.Parallel()
	request := fixtureActivationRequest()
	serving := func(process, serves string, change func(*store.PolicyReplica)) store.PolicyAddress {
		p := store.PolicyReplica{Process: process, Serves: serves, ProfileGeneration: 2, ProfileFileDigest: "sha256:f2",
			ConfigurationDigest: "sha256:c2", SnapshotDigest: "sha256:s2", Serving: true, Live: true}
		if change != nil {
			change(&p)
		}
		return store.PolicyAddress{Serves: serves, Processes: []store.PolicyReplica{p}}
	}
	const a, b = "https://a.example", "https://b.example"
	for _, row := range []struct {
		name      string
		addresses []store.PolicyAddress
		exit      int
		says      string
	}{
		{"every process serves it", []store.PolicyAddress{serving("a-1", a, nil), serving("b-1", b, nil)}, 0, ""},
		{"a draining process serves it", []store.PolicyAddress{serving("a-1", a, nil), serving("b-1", b, func(p *store.PolicyReplica) { p.Serving, p.Draining = false, true })}, 0, ""},
		{"one serves the generation before", []store.PolicyAddress{serving("a-1", a, nil), serving("b-1", b, func(p *store.PolicyReplica) { p.ProfileGeneration = 1 })}, 1, "process b-1 serves generation 1"},
		{"a silent one serves the generation before", []store.PolicyAddress{serving("a-1", a, nil), serving("b-1", b, func(p *store.PolicyReplica) { p.ProfileGeneration, p.Live = 1, false })}, 1, "process b-1"},
		{"one serves another profile file", []store.PolicyAddress{serving("a-1", a, func(p *store.PolicyReplica) { p.ProfileFileDigest = "sha256:f9" }), serving("b-1", b, nil)}, 1, "sha256:f9"},
		{"one serves another configuration", []store.PolicyAddress{serving("a-1", a, func(p *store.PolicyReplica) { p.ConfigurationDigest = "sha256:c9" }), serving("b-1", b, nil)}, 1, "sha256:c9"},
		{"one waits for it and serves nobody", []store.PolicyAddress{serving("a-1", a, nil), serving("b-1", b, func(p *store.PolicyReplica) { p.SnapshotDigest = "" })}, 1, "process b-1"},
		{"an address it names has no process", []store.PolicyAddress{serving("a-1", a, nil), {Serves: b}}, 1, b + ": no process is registered there"},
		{"an address it names is not recorded", []store.PolicyAddress{serving("a-1", a, nil)}, 1, b + ": no process is registered there"},
		{"no process is recorded", []store.PolicyAddress{{Serves: a}, {Serves: b}}, exitUnknown, "UNKNOWN: whether request activate-2-f2-c2 is served"},
		{"nothing is recorded", nil, exitUnknown, "UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inventory := newPolicyInventory(inventoryReadAt, store.PolicyInventory{Addresses: row.addresses})
			if err := inventory.confirm(request); err != nil {
				t.Fatal(err)
			}
			var lines, stderr strings.Builder
			inventory.writeLines(&lines)
			code := inventory.exit("BROKER_DATABASE_URL fixture", &stderr)
			if code != row.exit || !strings.Contains(stderr.String(), row.says) || row.exit == 0 && stderr.Len() != 0 {
				t.Errorf("exit %d, stderr %q; want exit %d saying %q", code, stderr.String(), row.exit, row.says)
			}
			want := "request activate-2-f2-c2 served=false\n"
			if row.exit == 0 {
				want = "request activate-2-f2-c2 served=true\n"
			}
			if !strings.HasSuffix(lines.String(), want) {
				t.Errorf("the lines = %q; want them to end %q", lines.String(), want)
			}
		})
	}
}

func TestPolicyAddressesRefusesItsUsageAndItsRequestFile(t *testing.T) {
	t.Parallel()
	asJSON, preparedFor, served := "--"+policyAddressesJSONFlag, "--"+policyAddressesPreparedForFlag, "--"+policyAddressesServedFlag
	retire := "--" + policyAddressesRetireFlag
	good := writeTempFile(t, "request.json", []byte(activationRequestJSON))
	bad := writeTempFile(t, "bad.json", []byte("[]"))
	absent := filepath.Join(t.TempDir(), "absent.json")
	for _, row := range []struct {
		args []string
		says string
	}{
		{[]string{"extra"}, policyAddressesUsage},
		{[]string{"--unknown"}, policyAddressesUsage},
		// No flag takes a process off the list, or an address with one: that takes proof of its exit.
		{[]string{"--forget-process", "a-1"}, policyAddressesUsage},
		{[]string{retire, "https://a.example", "--force"}, policyAddressesUsage},
		{[]string{retire, " "}, policyAddressesUsage},
		{[]string{preparedFor, ""}, policyAddressesUsage},
		{[]string{retire, "https://a.example", asJSON}, policyAddressesUsage},
		{[]string{retire, "https://a.example", preparedFor, good}, policyAddressesUsage},
		{[]string{served, " "}, policyAddressesUsage},
		{[]string{served, good, preparedFor, good}, policyAddressesUsage},
		{[]string{retire, "https://a.example", served, good}, policyAddressesUsage},
		{[]string{served, absent}, "--served " + absent + " cannot be read: it does not exist"},
		{[]string{preparedFor, absent}, absent + " cannot be read: it does not exist"},
		{[]string{asJSON, preparedFor, bad}, bad + ": is not one JSON object"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runPolicyAddresses(t.Context(), row.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.says) {
			t.Errorf("policy-addresses %q = exit %d, stdout %q, stderr %q; want exit 2, nothing on stdout and %q", row.args, code, stdout.String(), stderr.String(), row.says)
		}
	}
}

func TestPolicyAddressesThatCannotReadTheDatabaseIsUnknown(t *testing.T) {
	t.Setenv("BROKER_DATABASE_URL", "postgres://broker@"+testport.Refused(t)+"/broker?sslmode=disable")
	request := writeTempFile(t, "request.json", []byte(activationRequestJSON))
	for _, args := range [][]string{
		nil,
		{"--" + policyAddressesJSONFlag},
		{"--" + policyAddressesPreparedForFlag, request},
		{"--" + policyAddressesServedFlag, request},
		{"--" + policyAddressesRetireFlag, "https://a.example"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runPolicyAddresses(t.Context(), args, &stdout, &stderr); code != exitUnknown || stdout.Len() != 0 || !strings.Contains(stderr.String(), "connect to Postgres") {
			t.Errorf("policy-addresses %q on an unreachable database = exit %d, stdout %q, stderr %q; want exit %d and the connect error", args, code, stdout.String(), stderr.String(), exitUnknown)
		}
	}
}
