//go:build natslive

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

// startBound is how long a start that its settings do not refuse runs before the test stops it.
// A refusal comes before the program listens or dials, far within it; a start its settings let
// through stops sooner, at the health port validSettings holds.
const startBound = 30 * time.Second

// unset is a malformed case that leaves its setting out of the environment.
const unset = "\x00unset"

// The cases of malformed and accepted that set writes: files, project lists by their length, and
// owner tokens by theirs.
const (
	emptyFile       = "<an empty file>"
	accountSeed     = "<a file holding an account's nkey seed>"
	notASeed        = "<a file holding no nkey seed>"
	mostProjects    = "<as many projects as one session's wake key holds>"
	tooManyProjects = "<one project more than one session's wake key holds>"
	longestOwner    = "<an owner token of 64 bytes>"
	tooLongOwner    = "<an owner token of 65 bytes>"
)

// malformed is each row's cases that stop the start naming the row: values its rule refuses, and
// for a required row its absence.
var malformed = map[string][]string{
	service.NATSURLsSetting:          {unset, "", " , ", "nats://127.0.0.1:99999", "http://127.0.0.1:4222"},
	service.CredentialsFileSetting:   {unset, "", "/nonexistent/fanout-seed", emptyFile, notASeed, accountSeed},
	service.HTTPPortSetting:          {"", "0", "65536", "99999", "-1", "http"},
	service.HolderSetting:            {unset, "", "replica a"},
	service.MarksSetting:             {"", "maybe", "On"},
	service.MarksOnObjectSetting:     {"None", "gs://", "gs://marks-on", "gs://marks-on/", "gs:///stack", "s3://marks-on/stack"},
	service.OwnerLanesSetting:        {",", "theorem-session,", ",theorem-session", "theorem-session,,other", "Theorem-session", "theorem_session", "theorem session", tooLongOwner},
	service.SourceCheckSetting:       {"", "maybe"},
	service.PartitionsSetting:        {unset, "", "0", strconv.Itoa(listenerwire.FanoutMaxPartitions + 1), "-1", "+3", "two"},
	service.BatchSetting:             {unset, "", "0", "-1", "+4", "many"},
	service.ContextCapSetting:        {unset, "", "0", "1", "65", "two"},
	service.ProjectsSetting:          {unset, "", "infra", "INFRA,INFRA", "INFRA,", tooManyProjects},
	service.CipherURLSetting:         {unset, "", "ftp://cipher.example", "http://"},
	service.CipherTokenFileSetting:   {unset, "", "/nonexistent/cipher-token"},
	service.DispatchURLSetting:       {unset, "", "ftp://dispatch.example", "http://"},
	service.DispatchTokenFileSetting: {unset, "", "/nonexistent/dispatch-token"},
	service.AgentInputAfterSetting:   {"", "no-position", ":5", "stream:"},
	service.DrainLimitSetting:        {"", "30", "forever", "999ms"},
}

// accepted is values of a row that its rule takes, beside the valid environment's own: the bounds
// of each ranged row, and each word a word row takes.
var accepted = map[string][]string{
	service.PartitionsSetting:    {"1", strconv.Itoa(listenerwire.FanoutMaxPartitions)},
	service.ProjectsSetting:      {mostProjects},
	service.ContextCapSetting:    {"2", "64"},
	service.MarksSetting:         {unset, "off", "on"},
	service.MarksOnObjectSetting: {unset, "", "none", "gs://marks-on/stack"},
	service.OwnerLanesSetting:    {unset, "", "theorem-session", "theorem-session,other-owner-2", longestOwner},
	service.SourceCheckSetting:   {unset, "off", "on"},
	service.DrainLimitSetting:    {unset, "1s"},
}

// Every row of the table has a malformed case, and each case stops the start before it listens or
// dials, exiting 2 with a log line that names the row's setting. The table's own rows decide what
// the test walks, so a row added with no case fails here by name. The values a row's rule takes at
// its bounds pass the settings' read.
func TestEverySettingRefusesAMalformedValueByName(t *testing.T) {
	rows := map[string]bool{}
	for _, row := range service.Settings() {
		rows[row.Name] = true
		cases, ok := malformed[row.Name]
		if !ok || len(cases) == 0 {
			t.Errorf("the setting %s has no malformed case that stops the start", row.Name)
			continue
		}
		for _, value := range cases {
			t.Run(row.Name+"="+label(value), func(t *testing.T) {
				environ := validSettings(t)
				set(t, environ, row.Name, value)
				code, logged := start(t, environ)
				if code != 2 || !strings.Contains(logged, row.Name) {
					t.Errorf("the start with %s %s exited %d, logging %q; want 2 and a line naming %s", row.Name, label(value), code, logged, row.Name)
				}
				if path := environ[row.Name]; strings.HasSuffix(row.Name, "_FILE") && path != "" && strings.Contains(logged, path) {
					t.Errorf("the refusal of %s %s printed the file's path %s: %q", row.Name, label(value), path, logged)
				}
			})
		}
	}
	for name := range malformed {
		if !rows[name] {
			t.Errorf("malformed names %s, which is no row of the table", name)
		}
	}
	for name, values := range accepted {
		if !rows[name] {
			t.Errorf("accepted names %s, which is no row of the table", name)
		}
		for _, value := range values {
			t.Run(name+"="+label(value)+" is accepted", func(t *testing.T) {
				environ := validSettings(t)
				set(t, environ, name, value)
				if _, err := service.ReadSettings(environList(environ)); err != nil {
					t.Errorf("the settings with %s %s were refused: %v", name, label(value), err)
				}
			})
		}
	}
}

// ENVOY_FANOUT_PROJECTS is checked by the authority writer's own rule, store.CheckAuthorityProjects,
// so the settings and the writer refuse one list alike: an empty list and lists that name a project
// twice are each refused naming the setting, with that rule's reason.
func TestTheProjectListIsCheckedByTheAuthorityWritersRule(t *testing.T) {
	for _, list := range [][]string{nil, {"INFRA", "INFRA"}, {"INFRA", "CORE", "INFRA"}} {
		environ := validSettings(t)
		environ[service.ProjectsSetting] = strings.Join(list, ",")
		_, err := service.ReadSettings(environList(environ))
		want := store.CheckAuthorityProjects(list)
		if err == nil || want == nil || !strings.Contains(err.Error(), service.ProjectsSetting) || !strings.Contains(err.Error(), want.Error()) {
			t.Errorf("the settings with %s=%q were refused with %v; want a refusal naming %s with %v", service.ProjectsSetting, environ[service.ProjectsSetting], err, service.ProjectsSetting, want)
		}
	}
}

// label is value as a subtest names it.
func label(value string) string {
	if value == unset {
		return "unset"
	}
	return value
}

// set puts value of name into environ, writing the file or the project list a case names.
func set(t *testing.T, environ map[string]string, name, value string) {
	t.Helper()
	switch value {
	case unset:
		delete(environ, name)
	case emptyFile:
		environ[name] = writeFile(t, "empty", "")
	case notASeed:
		environ[name] = writeFile(t, "not-a-seed", "a.projected.token")
	case accountSeed:
		account, err := nkeys.CreateAccount()
		if err != nil {
			t.Fatalf("make an account nkey: %v", err)
		}
		seed, err := account.Seed()
		if err != nil {
			t.Fatalf("read the account's seed: %v", err)
		}
		environ[name] = writeFile(t, "account-seed", string(seed))
	case mostProjects:
		environ[name] = projects(listenerwire.FanoutWakeProjectsMax)
	case tooManyProjects:
		environ[name] = projects(listenerwire.FanoutWakeProjectsMax + 1)
	case longestOwner:
		environ[name] = strings.Repeat("a", 64)
	case tooLongOwner:
		environ[name] = strings.Repeat("a", 65)
	default:
		environ[name] = value
	}
}

// projects is a list of n distinct project keys, comma-separated.
func projects(n int) string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("P%d", i+1)
	}
	return strings.Join(keys, ",")
}

// validSettings is the program's environment with every required setting valid and every other
// left at its default but the HTTP port: the NATS servers' address and the HTTP port are each a
// loopback port the test holds bound (testport.Refused), so a start its settings let through fails
// at its health listener at once, rather than serving or dialling anything.
func validSettings(t *testing.T) map[string]string {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatalf("read the held HTTP port: %v", err)
	}
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("make a user nkey: %v", err)
	}
	seed, err := user.Seed()
	if err != nil {
		t.Fatalf("read the user's seed: %v", err)
	}
	return map[string]string{
		service.NATSURLsSetting:          "nats://" + testport.Refused(t),
		service.CredentialsFileSetting:   writeFile(t, "seed", string(seed)),
		service.HTTPPortSetting:          port,
		service.HolderSetting:            "replica-a",
		service.PartitionsSetting:        "2",
		service.BatchSetting:             "4",
		service.ContextCapSetting:        "8",
		service.ProjectsSetting:          "INFRA",
		service.CipherURLSetting:         "http://cipher.example",
		service.CipherTokenFileSetting:   writeFile(t, "cipher-token", "a.projected.token"),
		service.DispatchURLSetting:       "http://dispatch.example",
		service.DispatchTokenFileSetting: writeFile(t, "dispatch-token", "a.projected.token"),
	}
}

// writeFile writes contents to a file of the test's own and answers its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// environList is environ as os.Environ writes the environment.
func environList(environ map[string]string) []string {
	list := make([]string, 0, len(environ))
	for name, value := range environ {
		list = append(list, name+"="+value)
	}
	return list
}

// start runs the program with environ and no argument, stopping it after startBound, and answers
// its exit code and what it logged.
func start(t *testing.T, environ map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startBound)
	defer cancel()
	var stdout, stderr strings.Builder
	code := run(ctx, nil, environList(environ), &stdout, &stderr)
	return code, stderr.String()
}
