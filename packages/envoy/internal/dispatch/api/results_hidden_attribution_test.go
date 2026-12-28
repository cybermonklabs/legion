package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A read-only read stores nothing, so what it attributes reaches its answer without the owner's store between.
func TestAReadOnlyResultsReadAnswersAHiddenIssuesHeadAsAnUnknownCommit(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue, hidden := pair.issue(t, "ROSEEN", siblingChecks), pair.issue(t, "ROHIDE", siblingChecks)
	pair.record(t, issue, "k1", headCommit)
	pair.record(t, issue, "k3", behindHeadCommit)
	pair.each(func(stack *parityStack) {
		f := accessFixture{handler: stack.rig.handler, database: stack.rig.database, deps: stack.rig.deps}
		seedMember(t, f.database, f.deps, accessOwner, "full", "")
		accessWrite(t, f.database, "give ROHIDE to its owner", func(tx pgx.Tx) error {
			_, _, err := access.SetOwner(context.Background(), tx, f.deps.Events, "ROHIDE", accessOwner, model.Actor{Kind: "user", ID: accessOwner})
			return err
		})
		seedExec(t, f.database, "link the pull request from the hidden issue", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			hidden, "https://github.com/"+parityRepo+"/pull/62")
		f.makePrivate(t, "ROHIDE")
	})
	pair.github.answersPulls(func(sha string) string {
		if sha != headCommit {
			return "[]"
		}
		return parityOpenPull(62, headCommit, issue)
	})

	requireAlike := func(what, body string, atHidden, unknown displaymodel.CheckBlock) {
		t.Helper()
		if strings.Contains(body, hidden) || strings.Contains(body, "/pull/62") || strings.Contains(body, `"pull_request":62`) {
			t.Errorf("%s names the hidden issue or its pull request: %s", what, body)
		}
		if len(atHidden.ComparedWith) != 0 || !reflect.DeepEqual(atHidden.ComparedWith, unknown.ComparedWith) || atHidden.ComparedNothing != unknown.ComparedNothing {
			t.Errorf("%s compares the check of the hidden issue's head with %+v (%s), and that of an unknown commit with %+v (%s); want nothing for both",
				what, atHidden.ComparedWith, atHidden.ComparedNothing, unknown.ComparedWith, unknown.ComparedNothing)
		}
		if len(atHidden.Results) != 1 || len(unknown.Results) != 1 {
			t.Fatalf("%s holds %d and %d results, want one each", what, len(atHidden.Results), len(unknown.Results))
		}
		stands := atHidden.Results[0].CommitStands
		if stands == nil || stands.Answer != model.CommitOtherCommit || !reflect.DeepEqual(stands, unknown.Results[0].CommitStands) {
			t.Errorf("%s stands the result at the hidden issue's head at %+v, and that at an unknown commit at %+v; want both at another commit",
				what, stands, unknown.Results[0].CommitStands)
		}
	}
	read := pair.read(t, issue, "the results")
	read.calls(t, parityPulls, 2)
	requireAlike("the results", read.writerBody, checkOf(t, read.writer, "k1"), checkOf(t, read.writer, "k3"))

	response := pair.readOnly.rig.serve(pair.caller.presenting(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks", parityReadOnlyToken, nil))
	requireTaken(t, "read the checks with the read-only token", response, http.StatusOK)
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range decodeBody[struct {
		Items []displaymodel.CheckBlock `json:"items"`
	}](t, response).Items {
		checks[check.BlockID] = check
	}
	requireAlike("the checks", response.Body.String(), checks["k1"], checks["k3"])
}
