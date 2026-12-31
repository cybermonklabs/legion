package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

var refusedStart = logLine("dispatch: refusing the start")

func privateSwitchOn() map[string]string {
	return map[string]string{
		"DISPATCH_PRIVATE_SWITCH": "on",
		"DISPATCH_PRIVACY_STORES": "archive/system:serviceaccount:stores:archive",
	}
}

func provisionSwitchHub(t *testing.T, server *testnats.Granted) string {
	t.Helper()
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision the private-projects bucket: %v", err)
	}
	return server.URL()
}

func dispatchGrant(privateProjects []string) testnats.Grant {
	granted := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: slices.Concat(granted.Publish, privateProjects), Deny: granted.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: granted.Subscribe, Deny: granted.SubscribeDeny},
	}
}

func staticUserHub(t *testing.T, env map[string]string) string {
	t.Helper()
	seed, public := testnats.User(t)
	env[bus.NkeySeedEnvVar] = seed
	return provisionSwitchHub(t, testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: dispatchGrant(natsgrant.PrivateProjectsWrite())}))
}

func TestAStartWithTheSwitchOnRefusesALoginThatCannotWriteTheList(t *testing.T) {
	t.Parallel()
	for _, refused := range []struct {
		name string
		says string
		hub  func(t *testing.T, env map[string]string) string
	}{
		{"no NATS", "runs without NATS", func(*testing.T, map[string]string) string { return "" }},
		{"a static NATS user", "connects as a static NATS user", staticUserHub},
		{"a login that may only read the list", "may not write Envoy's list", func(t *testing.T, _ map[string]string) string {
			return provisionSwitchHub(t, testnats.StartGrantedAnonymously(t, dispatchGrant(natsgrant.PrivateProjectsRead())))
		}},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			env := privateSwitchOn()
			hub := refused.hub(t, env)
			process := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{NATSURL: hub, SkipProvision: true, Env: env})
			if process.healthy(t) == nil {
				t.Errorf("Dispatch serves with the switch on:\n%s", process.Output.String())
				process.Terminate(t)
			}
			process.WaitExit(t, "its refused start")
			lines := process.linesMatching(refusedStart.at("ERROR").holding("error", privateSwitchSetting+" is on").holding("error", refused.says))
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 || len(lines) != 1 {
				t.Errorf("exit code %d and %d lines that name the setting and %q, want exit 1 and one line:\n%s", code, len(lines), refused.says, process.Output.String())
			}
		})
	}
}

func TestAStartTellsTheAccessAnswersWhatItsListWasComparedWith(t *testing.T) {
	t.Parallel()
	for _, started := range []struct {
		name     string
		on       bool
		bucket   bool
		missing  []string
		answered string
	}{
		{"the switch on, and the list compared", true, true, nil, "PRIVATE_SWITCH_ROW_RULES"},
		{"the switch on, and no list", true, false, []string{"Envoy"}, "PRIVATE_SWITCH_ROW_RULES"},
		{"the switch off, and the list compared", false, true, nil, "PRIVATE_SWITCH_UNAVAILABLE"},
	} {
		t.Run(started.name, func(t *testing.T) {
			t.Parallel()
			restored := newRestoredStart(t)
			for _, statement := range []string{
				`update projects set visibility = 'private' where key = 'ONE'`,
				`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
					values ('ONE', 6, 'preparing', '` + privateStartOwner + `', now() - interval '1 hour'),
						('ONE', 7, 'committed', '` + privateStartOwner + `', now())`,
				`insert into projects (key, name, default_assignee) values ('TWO', 'Two', '` + privateStartOwner + `')`,
			} {
				if _, err := restored.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			_, js := streamCheckBus(t, restored.admin)
			if started.bucket {
				bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
				if err != nil {
					t.Fatalf("open the private-projects bucket: %v", err)
				}
				if _, err := bucket.Put("ONE", []byte("7 committed")); err != nil {
					t.Fatalf("put the key of ONE: %v", err)
				}
			} else if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
				t.Fatalf("delete the bucket: %v", err)
			}
			if started.on {
				restored.env = privateSwitchOn()
			}
			process, first := restored.start(t, restored.nats)
			first.require(t, process, http.StatusNotFound)
			closing := func() *model.ProjectClosing {
				answer := process.send(t, http.MethodGet, "/api/v2/projects/ONE/access", "", asUser(privateStartOwner))
				var record model.ProjectAccess
				if err := json.Unmarshal(answer.body, &record); err != nil || answer.status != http.StatusOK {
					t.Fatalf("the owner reads ONE's access: %d %s (%v)", answer.status, answer.body, err)
				}
				return record.Closing
			}
			if now := closing(); started.missing == nil && now != nil {
				t.Errorf("ONE's closing = %+v in the first answer after the start, want none", now)
			} else if started.missing != nil && (now == nil || !slices.Equal(now.Missing, started.missing)) {
				t.Errorf("ONE's closing = %+v, want one that waits for %v", now, started.missing)
			}
			click := process.send(t, http.MethodPut, "/api/v2/projects/TWO/access", `{"visibility":"private"}`, asUser(privateStartOwner))
			if click.status != http.StatusConflict || click.code() != started.answered {
				t.Errorf("the owner makes TWO private: %d %s, want 409 %s", click.status, click.body, started.answered)
			}
			process.awaitLinesQueuedSoFar(t)
			if lines := process.linesMatching(refusedStart); len(lines) != 0 {
				t.Errorf("Dispatch refused a start it made:\n%s", rawLines(lines))
			}
		})
	}
}

func TestAProcessThatKeepsNoListNamesAProjectThatGoesPrivateForTooLong(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name  string
		envoy string
		hub   func(t *testing.T, env map[string]string) string
	}{
		{"no NATS", "Dispatch runs without NATS", func(*testing.T, map[string]string) string { return "" }},
		{"a static NATS user", "Dispatch connects as a static NATS user", staticUserHub},
	} {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			restored := newRestoredStart(t)
			for _, statement := range []string{
				`update projects set visibility = 'private' where key = 'ONE'`,
				`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
					values ('ONE', 7, 'preparing', '` + privateStartOwner + `', now() - interval '91 minutes')`,
			} {
				if _, err := restored.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			restored.env = map[string]string{}
			process, first := restored.start(t, kept.hub(t, restored.env))
			first.require(t, process, http.StatusNotFound)
			process.awaitLoggedLine(t, logLine("dispatch: a project has been going private for more than 90 minutes").at("WARNING").
				holding("project", "ONE").holding("missing", "Envoy").holding("envoy", kept.envoy))
			answer := process.send(t, http.MethodGet, "/api/v2/projects/ONE/access", "", asUser(privateStartOwner))
			var record model.ProjectAccess
			if err := json.Unmarshal(answer.body, &record); err != nil || record.Closing == nil || !slices.Equal(record.Closing.Missing, []string{"Envoy"}) {
				t.Errorf("the owner reads ONE's access: %d %s (%v), want a closing that waits for Envoy", answer.status, answer.body, err)
			}
		})
	}
}

func TestAStartWithTheSwitchOnServesWhileNATSIsAway(t *testing.T) {
	t.Parallel()
	restored := newRestoredStart(t)
	restored.env = privateSwitchOn()
	proxy := testnats.StartProxy(t, restored.nats)
	relay := holdConnectionNamed(t, proxy.URL(), "dispatch-private-projects")
	go func() {
		<-relay.reached
		proxy.Freeze()
	}()
	process, first := restored.start(t, relay.url)
	first.require(t, process, http.StatusOK)
	process.awaitLoggedLine(t, notComparedLine)
	unchecked := logLine("dispatch: starting without having checked that Dispatch may write Envoy's list of private projects").at("WARNING")
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(unchecked); len(lines) != 1 {
		t.Errorf("%d lines say that the login was not checked, want one:\n%s", len(lines), process.Output.String())
	}
	process.waited(t, notComparedLine)
	if lines := process.linesMatching(refusedStart); len(lines) != 0 {
		t.Errorf("Dispatch refused a start it made:\n%s", rawLines(lines))
	}
}

func TestAnEventStoreThatDoesNotAnswerHoldsNoSwitchBack(t *testing.T) {
	t.Parallel()
	eventStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "this event store answers nothing", http.StatusServiceUnavailable)
	}))
	testcleanup.Add(t, eventStore.Close)
	restored := newRestoredStart(t)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'ONE'`,
		`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('ONE', 7, 'preparing', '` + privateStartOwner + `', now() - interval '91 minutes')`,
	} {
		if _, err := restored.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	restored.env = privateSwitchOn()
	maps.Copy(restored.env, eventStoreSettings(eventStore.URL))
	process, first := restored.start(t, restored.nats)
	first.require(t, process, http.StatusNotFound)
	late := logLine("dispatch: a project has been going private for more than 90 minutes").at("WARNING")
	process.awaitLoggedLine(t, late.holding("project", "ONE").holding("missing", "Envoy, archive"))
	if lines := rawLines(process.linesMatching(late)); strings.Contains(lines, "event store") || strings.Contains(lines, "event_store") {
		t.Errorf("the alert names the event store:\n%s", lines)
	}
}

func TestALongerListOfStoresChangesNothingForAPrivateProject(t *testing.T) {
	t.Parallel()
	restored := newRestoredStart(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TWO', 'Two', '` + privateStartOwner + `')`,
		`update projects set visibility = 'private' where key in ('ONE', 'TWO')`,
		`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('ONE', 6, 'preparing', '` + privateStartOwner + `', now() - interval '3 hours'),
				('ONE', 7, 'committed', '` + privateStartOwner + `', now() - interval '2 hours'),
				('TWO', 8, 'preparing', '` + privateStartOwner + `', now() - interval '2 hours')`,
		`insert into project_privacy_acks (project_key, revision, store, held, acked_at)
			values ('ONE', 6, 'archive', 'held', now() - interval '2 hours')`,
	} {
		if _, err := restored.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	_, js := streamCheckBus(t, restored.admin)
	bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open the private-projects bucket: %v", err)
	}
	if _, err := bucket.Put("ONE", []byte("7 committed")); err != nil {
		t.Fatalf("put the key of ONE: %v", err)
	}
	restored.env = privateSwitchOn()
	restored.env["DISPATCH_PRIVACY_STORES"] += ",catalogue/system:serviceaccount:stores:catalogue"
	process, first := restored.start(t, restored.nats)
	first.require(t, process, http.StatusNotFound)
	process.awaitLoggedLine(t, logLine("dispatch: the private-projects bucket holds the private projects"))
	late := logLine("dispatch: a project has been going private for more than 90 minutes").at("WARNING")
	process.awaitLoggedLine(t, late.holding("project", "TWO").holding("missing", "archive, catalogue"))
	if lines := process.linesMatching(late.holding("project", "ONE")); len(lines) != 0 {
		t.Errorf("the alert, which names the projects in the order of their keys, names ONE before TWO, although ONE is private:\n%s", rawLines(lines))
	}
	answer := process.send(t, http.MethodGet, "/api/v2/projects/ONE/access", "", asUser(privateStartOwner))
	var record model.ProjectAccess
	if err := json.Unmarshal(answer.body, &record); err != nil || record.Visibility != model.ProjectPrivate || record.Closing != nil {
		t.Errorf("the owner reads ONE's access: %d %s (%v), want private with no closing", answer.status, answer.body, err)
	}
	var rows int
	if err := restored.database.Pool.QueryRow(t.Context(), `select count(*) from project_privacy_preparations where project_key = 'ONE'`).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("ONE has %d rows of its switch (%v), want the two from before the start", rows, err)
	}
}
