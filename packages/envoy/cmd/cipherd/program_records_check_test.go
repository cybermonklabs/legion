package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const recordsServices = "dispatch/dispatch-stg/*=system:serviceaccount:example:dispatch=first,second daemon/-/*=system:serviceaccount:example:daemon"

func runRecordsCheck(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), append([]string{programRecordsCommand}, args...), &stdout, &stderr)
	t.Logf("broker program-records %s = exit %d\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

func jsonFile(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func dispatchDocument(t *testing.T) map[string]any {
	t.Helper()
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, natsgrant.DispatchRecordMachineID, natslayout.StoreAccountWords(), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"publish":   map[string][]string{"allow": grant.Publish, "deny": append([]string{}, grant.PublishDeny...)},
		"subscribe": map[string][]string{"allow": grant.Subscribe, "deny": append([]string{}, grant.SubscribeDeny...)},
	}
}

func recordsFile(t *testing.T, account, publish string, dispatch map[string]any) string {
	t.Helper()
	return jsonFile(t, map[string]any{
		"everyone": map[string]any{"follow": []string{"notifications.>"}},
		"programs": []any{map[string]any{"issuer": "https://cluster.example", "account": account, "publish": []string{publish}}},
		"dispatch": dispatch,
	})
}

func TestProgramRecordsCheckJudgesAStacksFile(t *testing.T) {
	t.Parallel()
	const billing, topic = "system:serviceaccount:billing:watch", "notifications.team.program.billing"
	for _, row := range []struct {
		name, file string
		exit       int
		says       string
	}{
		{"a file that may stand", recordsFile(t, billing, topic, dispatchDocument(t)), 0, "is valid"},
		{"an agent's mail", recordsFile(t, billing, "notifications.agent.ses_a", dispatchDocument(t)), 1, `programs[0] (` + billing + `): publish "notifications.agent.ses_a": a program publishes only under`},
		{"the account of a daemon", recordsFile(t, "system:serviceaccount:example:daemon", topic, dispatchDocument(t)), 1, "the services give this account to a daemon"},
		{"no record for the stack's Dispatch", jsonFile(t, map[string]any{"everyone": map[string]any{"follow": []string{}}}), 1, "dispatch: it is missing"},
		{"no file", filepath.Join(t.TempDir(), "absent.json"), 1, "no such file"},
	} {
		code, stdout, stderr := runRecordsCheck(t, programRecordsCheckCommand, row.file, "--nats-services", recordsServices)
		if code != row.exit || !strings.Contains(stderr, row.says) {
			t.Errorf("%s: exit %d with %q, want exit %d and %q", row.name, code, stderr, row.exit, row.says)
		}
		if stdout != "" {
			t.Errorf("%s: standard output, which holds only the rights that a program adds, is %q", row.name, stdout)
		}
	}
}

func TestTheFirstProgramRecordsAreAFileThatMayStand(t *testing.T) {
	t.Parallel()
	code, first, stderr := runRecordsCheck(t, "first")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with %q, want the file alone", code, stderr)
	}
	path := filepath.Join(t.TempDir(), "program-records.json")
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runRecordsCheck(t, programRecordsCheckCommand, path, "--nats-services", recordsServices, "--old-grant", jsonFile(t, map[string]any{
		"publish": map[string][]string{"allow": {"example"}, "deny": {}}, "subscribe": map[string][]string{"allow": {"example"}, "deny": {}},
	})); code != 0 || stdout != "" {
		t.Errorf("the first file lacks a right of its release: exit %d with %q and %q", code, stdout, stderr)
	}
}

func TestProgramRecordsCheckNamesEachNewRightOfDispatchForAProgram(t *testing.T) {
	t.Parallel()
	const billing, topic = "system:serviceaccount:billing:watch", "notifications.team.program.billing"
	const right = "envoy.roles.v1.send.dispatch.dispatch"
	now, before := dispatchDocument(t), dispatchDocument(t)
	publish := before["publish"].(map[string][]string)
	kept := slices.DeleteFunc(slices.Clone(publish["allow"]), func(entry string) bool { return entry == right })
	if len(kept) != len(publish["allow"])-1 {
		t.Fatalf("Dispatch's grant does not hold %q once", right)
	}
	publish["allow"] = kept
	for _, row := range []struct {
		name         string
		record       map[string]any
		older        string
		exit         int
		stdout, says string
	}{
		{"a new right that the record lacks", before, jsonFile(t, before), 1, `{"direction":"publish","subject":"` + right + `"}` + "\n", right},
		{"the record has the right", now, jsonFile(t, before), 0, "", "is valid"},
		{"both releases give it, so somebody took it out of the record", before, jsonFile(t, now), 0, "", "is valid"},
		{"a grant of another form", now, jsonFile(t, map[string]any{}), 1, "", "the older grant: it has no publish"},
		{"no older grant at that path", now, filepath.Join(t.TempDir(), "absent.json"), 1, "", "no such file"},
	} {
		code, stdout, stderr := runRecordsCheck(t, programRecordsCheckCommand, recordsFile(t, billing, topic, row.record),
			"--nats-services", recordsServices, "--old-grant", row.older)
		if code != row.exit || stdout != row.stdout || !strings.Contains(stderr, row.says) {
			t.Errorf("%s: exit %d with %q and %q, want exit %d with %q and %q", row.name, code, stdout, stderr, row.exit, row.stdout, row.says)
		}
	}
}

func TestProgramRecordsCheckSaysWhatGoesWithANewRight(t *testing.T) {
	t.Parallel()
	const acks = "$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-ci"
	const right, part, each = acks + ".>", acks + ".example", acks + ".*"
	document := func(allow, deny []string) map[string]any {
		whole := dispatchDocument(t)
		publish := whole["publish"].(map[string][]string)
		others := slices.DeleteFunc(slices.Clone(publish["allow"]), func(entry string) bool { return entry == right })
		if len(others) != len(publish["allow"])-1 {
			t.Fatalf("Dispatch's grant does not hold %q once", right)
		}
		publish["allow"], publish["deny"] = append(others, allow...), append(publish["deny"], deny...)
		return whole
	}
	for _, row := range []struct {
		name          string
		record, older map[string]any
		want          natsgrant.DispatchRight
		byHand        bool
	}{
		{"the record lacks the right and a part of it", document(nil, nil), document([]string{part}, nil),
			natsgrant.DispatchRight{Direction: "publish", Subject: right, TakenOut: []string{part}}, false},
		{"a deny of the record takes both", document([]string{right}, []string{each}), document([]string{part}, nil),
			natsgrant.DispatchRight{Direction: "publish", Subject: each, DeniedBy: each, TakenOut: []string{part}}, false},
		{"the new right is a part of an entry that the record lacks", document(nil, nil), document([]string{right}, []string{part}),
			natsgrant.DispatchRight{Direction: "publish", Subject: part}, true},
	} {
		code, stdout, stderr := runRecordsCheck(t, programRecordsCheckCommand, recordsFile(t, "system:serviceaccount:billing:watch", "notifications.team.program.billing", row.record),
			"--nats-services", recordsServices, "--old-grant", jsonFile(t, row.older))
		var got natsgrant.DispatchRight
		if err := json.Unmarshal([]byte(stdout), &got); err != nil || code != 1 {
			t.Errorf("%s: exit %d with %q (%v), want exit 1 and one right", row.name, code, stdout, err)
			continue
		}
		for _, detail := range append([]string{got.Subject, got.DeniedBy, got.ManualReview}, got.TakenOut...) {
			if !strings.Contains(stderr, detail) {
				t.Errorf("%s: standard error lacks %q: %q", row.name, detail, stderr)
			}
		}
		if byHand := got.ManualReview != ""; byHand != row.byHand {
			t.Errorf("%s: a person decides on the right is %t, want %t", row.name, byHand, row.byHand)
		}
		got.ManualReview = ""
		if !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: it names %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestProgramRecordsCheckTakesTheGoogleIssuerOfTheStack(t *testing.T) {
	t.Parallel()
	const issuer = "http://127.0.0.1:8080"
	file := jsonFile(t, map[string]any{
		"everyone": map[string]any{"follow": []string{}},
		"programs": []any{map[string]any{"issuer": issuer, "account": "reports@example-project.iam.gserviceaccount.com"}},
		"dispatch": dispatchDocument(t),
	})
	for _, row := range []struct {
		name string
		args []string
		exit int
	}{
		{"the issuer of the stack", []string{"--google-oidc-issuer", issuer}, 0},
		{"with the spaces that the broker takes too", []string{"--google-oidc-issuer", " " + issuer + "\n"}, 0},
		{"a stack that sets none", nil, 1},
		{"an empty one, as an unset variable gives it", []string{"--google-oidc-issuer", ""}, 1},
	} {
		code, stdout, stderr := runRecordsCheck(t, append([]string{programRecordsCheckCommand, file, "--nats-services", recordsServices}, row.args...)...)
		if code != row.exit || stdout != "" {
			t.Errorf("%s: exit %d with %q and %q, want exit %d", row.name, code, stdout, stderr, row.exit)
		}
	}
}

func TestProgramRecordsCheckRefusesAWrongCall(t *testing.T) {
	t.Parallel()
	file := recordsFile(t, "system:serviceaccount:billing:watch", "notifications.team.program.billing", dispatchDocument(t))
	grant := jsonFile(t, dispatchDocument(t))
	services := []string{"--nats-services", recordsServices}
	for name, args := range map[string][]string{
		"no command":               {},
		"another command":          {"list"},
		"the first file and more":  {"first", file},
		"no file":                  append([]string{"check"}, services...),
		"two files":                append([]string{"check", file, file}, services...),
		"no services":              {"check", file},
		"an empty list":            {"check", file, "--nats-services", " "},
		"a second grant":           append([]string{"check", file, "--new-grant", grant, "--old-grant", grant}, services...),
		"services of another form": {"check", file, "--nats-services", "dispatch"},
		"no issuer value":          {"check", file, "--nats-services", recordsServices, "--google-oidc-issuer"},
		"an issuer with a query":   append([]string{"check", file, "--google-oidc-issuer", "https://issuer.example?key=hidden"}, services...),
	} {
		code, stdout, stderr := runRecordsCheck(t, args...)
		if code != 2 || stdout != "" || stderr == "" {
			t.Errorf("%s: exit %d with %q and %q, want exit 2 and its reason on standard error", name, code, stdout, stderr)
		}
	}
}
