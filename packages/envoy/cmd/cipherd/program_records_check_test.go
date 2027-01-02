package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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

func TestProgramRecordsCheckReadsAWSRoleDeclarationsWithoutAnIssuer(t *testing.T) {
	t.Parallel()
	const operator = "arn:aws:iam::123456789012:role/workloads/operator"
	file := recordsFile(t, "system:serviceaccount:billing:watch", "notifications.team.program.billing", dispatchDocument(t))
	for _, tc := range []struct {
		name, service, says string
		exit                int
	}{
		{"a whole role", "operator/-/*=" + operator, "is valid", 0},
		{"an assumed-role session", "operator/-/*=arn:aws:sts::123456789012:assumed-role/operator/session", "BROKER_NATS_SERVICES", 2},
		{"a service that requires Kubernetes", "session-watch/-/*=" + operator, "Kubernetes", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runRecordsCheck(t, programRecordsCheckCommand, file, "--nats-services", recordsServices+" "+tc.service)
			if code != tc.exit || stdout != "" || !strings.Contains(stderr, tc.says) {
				t.Fatalf("exit %d with stdout %q and stderr %q, want exit %d and %q on stderr", code, stdout, stderr, tc.exit, tc.says)
			}
		})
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

func TestProgramRecordsCheckRefusesAWrongCall(t *testing.T) {
	t.Parallel()
	file := recordsFile(t, "system:serviceaccount:billing:watch", "notifications.team.program.billing", dispatchDocument(t))
	grant := jsonFile(t, dispatchDocument(t))
	services := []string{"--nats-services", recordsServices}
	for name, args := range map[string][]string{
		"no command":               {},
		"another command":          {"list"},
		"no file":                  append([]string{"check"}, services...),
		"two files":                append([]string{"check", file, file}, services...),
		"no services":              {"check", file},
		"an empty list":            {"check", file, "--nats-services", " "},
		"a second grant":           append([]string{"check", file, "--new-grant", grant, "--old-grant", grant}, services...),
		"services of another form": {"check", file, "--nats-services", "dispatch"},
	} {
		code, stdout, stderr := runRecordsCheck(t, args...)
		if code != 2 || stdout != "" || stderr == "" {
			t.Errorf("%s: exit %d with %q and %q, want exit 2 and its reason on standard error", name, code, stdout, stderr)
		}
	}
}
