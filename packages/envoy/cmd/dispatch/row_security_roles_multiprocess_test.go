//go:build multiprocess

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// noteAskedRoles has the function that chooses a request's role count its answers for each process, by the name that the
// process gives its connections; a connection of another name is not counted. A sequence keeps the count of a transaction
// that is rolled back. A transaction that may only read cannot count.
const noteAskedRoles = `
	create schema switch_harness;
	do $$ declare process text; answer text; begin
		foreach process in array array['probe', 'beside'] loop
			foreach answer in array array['none', 'dispatch_app', 'dispatch_open'] loop
				execute format('create sequence switch_harness.%I', process || ' ' || answer);
			end loop;
		end loop;
	end $$;
	alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_build_itself;
	create function public.dispatch_role_for_build(build_step integer) returns text
	language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
	declare
		answer text := public.dispatch_role_for_build_itself(build_step);
		asked regclass := to_regclass(format('switch_harness.%I', split_part(current_setting('application_name'), '/', 1) || ' ' || answer));
	begin
		if asked is not null and current_setting('transaction_read_only') = 'off' then
			perform nextval(asked);
		end if;
		return answer;
	end $$;
	revoke execute on function public.dispatch_role_for_build(integer) from public;
	grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`

// switchedProcess is a process of some roles, probe, beside one that takes the requests which probe may not serve.
type switchedProcess struct {
	database      *store.Store
	probe, beside *dispatchProcess
	issue, spec   string
}

func (p switchedProcess) asked(t *testing.T, role string) int64 {
	t.Helper()
	return migrateRead[int64](t, p.database, `select coalesce(max(last_value), 0) from pg_sequences where schemaname = 'switch_harness' and sequencename = $1`, "probe "+role)
}

// TestTheSwitchHoldsInEachRoleOfAProcess: each process has a request pool, whatever its roles are. Once the switch is on,
// none of them may answer a request as dispatch_open, although it served the same requests that way before.
func TestTheSwitchHoldsInEachRoleOfAProcess(t *testing.T) {
	t.Parallel()
	readIssue := func(t *testing.T, p switchedProcess, _ string) {
		p.probe.call(t, http.MethodGet, "/api/v1/issues/"+p.issue, "", http.StatusOK)
	}
	for _, process := range []struct {
		roles, beside string
		works         func(t *testing.T, p switchedProcess, word string)
		asks          bool
	}{
		{roles: "all", beside: "api", works: readIssue, asks: true},
		{roles: "api", beside: "worker", works: readIssue, asks: true},
		{roles: "rooms", beside: "api", asks: true, works: func(t *testing.T, p switchedProcess, _ string) {
			p.probe.openEditor(t, p.spec, "before\n")
		}},
		// A worker serves no route, and none of its jobs reads for a person. Its case holds that it keeps to that, or that a
		// job which does so later follows the switch.
		{roles: "worker", beside: "api", works: func(t *testing.T, p switchedProcess, word string) {
			p.beside.call(t, http.MethodPost, "/api/v1/issues/"+p.issue+"/comments", `{"body":"The worker files `+word+`."}`, http.StatusCreated)
			testwait.Eventually(t, "the worker to file the comment for the search", func() bool {
				return migrateRead[bool](t, p.database, `select exists (select from search_items where kind = 'comment' and text like $1)`, "%"+word+"%")
			})
		}},
	} {
		t.Run(process.roles, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			storetest.AskAsStepTwo(t, database)
			migrateSQL(t, database, noteAskedRoles)
			dispatchSlots.reserve(t, 2)
			start := func(name, roles string) *dispatchProcess {
				started := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"PGAPPNAME": name, "DISPATCH_ROLES": roles}})
				started.WaitForOutput(t, `msg="dispatch: roles"`)
				return started
			}
			p := switchedProcess{database: database, probe: start("probe", process.roles), beside: start("beside", process.beside)}
			writer := p.beside
			if !strings.Contains(process.beside, "api") {
				writer = p.probe
			}
			p.issue, p.spec = writer.createIssue(t)

			process.works(t, p, "driftwood")
			if open := p.asked(t, store.OpenRole); process.asks && open == 0 {
				t.Fatalf("with the switch off no request of the process with the roles %s works as %s, so it could not show that the switch holds", process.roles, store.OpenRole)
			}
			storetest.TurnRowSecurityOn(t, database)
			open, judged := p.asked(t, store.OpenRole), p.asked(t, store.RequestRole)
			process.works(t, p, "seaglass")
			if later := p.asked(t, store.OpenRole); later != open {
				t.Errorf("with the switch on the process with the roles %s starts %d transactions as %s", process.roles, later-open, store.OpenRole)
			}
			if later := p.asked(t, store.RequestRole); process.asks && later == judged {
				t.Errorf("with the switch on no request of the process with the roles %s works as %s", process.roles, store.RequestRole)
			}
		})
	}
}
