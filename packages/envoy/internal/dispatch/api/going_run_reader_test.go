package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunFromTheCommandBarReadsWhatItsPersonSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	public := rig.issue(t, brokerTestProject, "An issue of a public project", nil)
	private := rig.issue(t, privateTestProject, "An issue of a private project", nil)
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	rig.makePrivate(t)
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	started := func(login string) resolvedCaller {
		t.Helper()
		run := startCommandBarRun(t, rig.handler, login)
		caller, err := rig.served.goingGrantCallerOn(t.Context(), rig.database.Pool, run, time.Now().Add(time.Hour), false)
		if err != nil {
			t.Fatalf("resolve the caller of %s's run: %v", login, err)
		}
		return caller
	}

	for _, reader := range []struct {
		login string
		sees  bool
	}{{brokerTestPerson, true}, {listedPerson, true}, {unlistedPerson, false}} {
		caller := started(reader.login)
		ofPrivate := http.StatusNotFound
		if reader.sees {
			ofPrivate = http.StatusOK
		}
		for _, read := range []struct {
			path   string
			status int
			same   bool
		}{
			{"/api/v2/issues/" + private, ofPrivate, true},
			{"/api/v2/projects/" + privateTestProject + "/issues", ofPrivate, true},
			{"/api/v2/projects/" + privateTestProject + "/architecture", ofPrivate, true},
			{"/api/v2/issues/" + public, http.StatusOK, true},
			{"/api/v2/projects/" + brokerTestProject + "/issues", http.StatusOK, true},
			{"/api/v2/priorities", http.StatusOK, true},
			{"/api/v1/agents", http.StatusOK, false},
			{"/api/v1/limits", http.StatusOK, false},
			{"/api/v1/whoami", http.StatusOK, false},
		} {
			own := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, reader.login)
			run := listener.serveRead(t.Context(), caller, read.path)
			if own.Code != read.status || run.Status != read.status {
				t.Errorf("%s reads %s: %d alone and %d in a run, want %d", reader.login, read.path, own.Code, run.Status, read.status)
			}
			if read.same && string(run.Body) != own.Body.String() {
				t.Errorf("%s's run reads %s as\n%s\nand they as\n%s", reader.login, read.path, run.Body, own.Body)
			}
		}
		person := model.Actor{Kind: "user", ID: reader.login, Credential: personCredential, Proven: true}
		own, err := rig.served.viewerOf(t.Context(), person)
		if err != nil {
			t.Fatal(err)
		}
		run, err := rig.served.viewerOf(t.Context(), caller.actor)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(own.Sees, run.Sees) || slices.Contains(run.Sees, privateTestProject) != reader.sees {
			t.Errorf("%s sees %v, and their run %v", reader.login, own.Sees, run.Sees)
		}
	}

	caller := started(listedPerson)
	accessWrite(t, rig.database, "take "+listedPerson+" off the project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	if read := listener.serveRead(t.Context(), caller, "/api/v2/issues/"+private); read.Status != http.StatusNotFound {
		t.Errorf("a run whose person lost the project reads its issue: %d %s", read.Status, read.Body)
	}
}
