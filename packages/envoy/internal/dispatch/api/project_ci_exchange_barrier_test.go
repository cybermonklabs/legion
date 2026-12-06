package api

import (
	"slices"
	"testing"
	"time"
)

// This is the external exchange's unit-test inventory, not Dispatch's business
// handler or a broker. Its only attestation is sent through the real PUT route.
type closingCIExchange struct {
	now     time.Time
	expires []time.Time
	fenced  bool
}

func (f *closingCIExchange) issue() bool {
	if f.fenced {
		return false
	}
	f.expires = append(f.expires, f.now.Add(time.Hour))
	return true
}
func (f *closingCIExchange) confirm(r *privacyRouteRig, since time.Time) bool {
	if !f.fenced {
		return false
	}
	for _, expiry := range f.expires {
		if f.now.Before(expiry) {
			return false
		}
	}
	r.confirm("ci-exchange", since)
	return true
}

func TestTheSwitchWaitsForTheCIExchange(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"tokenFromBeforeClosingHoldsUntilItExpires", "exchangeRefusedAfterTheFence", "reclosingCannotUseAnOlderConfirmation", "projectWithNoRepositoryNeedsNone", "onlyTheListedExchangeConfirms", "noExchangeConfirmerHoldsTheSwitch", "repositoryAddedAfterTheConfirmation", "repositoryGoneAfterTheConfirmation", "confirmedRepositoriesInput"} {
		t.Run(name, func(t *testing.T) {
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
				if name == "noExchangeConfirmerHoldsTheSwitch" {
					delete(c.confirmers, "ci-exchange")
				}
			})
			if name != "projectWithNoRepositoryNeedsNone" {
				r.defaultRepository("example/a")
			}
			var issue string
			if name == "repositoryGoneAfterTheConfirmation" {
				issue = r.create("Departing writer", "example/b", 201)
			}
			fake := &closingCIExchange{now: time.Now()}
			if name == "tokenFromBeforeClosingHoldsUntilItExpires" || name == "exchangeRefusedAfterTheFence" {
				if !fake.issue() {
					t.Fatal("public exchange refused its first token")
				}
			}
			since := r.close()
			fake.fenced = true
			r.confirmExcept(since, "ci-exchange", "session-watch", "store-fence")
			switch name {
			case "tokenFromBeforeClosingHoldsUntilItExpires", "exchangeRefusedAfterTheFence":
				r.confirm("session-watch", since)
				r.confirm("store-fence", since)
				r.ageFloor()
				if fake.confirm(r, since) {
					t.Fatal("exchange confirmed before its token expired")
				}
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				if name == "exchangeRefusedAfterTheFence" && fake.issue() {
					t.Fatal("exchange admitted a token after its fence")
				}
				fake.now = fake.now.Add(time.Hour)
				if !fake.confirm(r, since) {
					t.Fatal("complete, empty exchange inventory did not confirm")
				}
				r.completeCode("")
			case "reclosingCannotUseAnOlderConfirmation":
				r.confirm("ci-exchange", since)
				r.public()
				since = r.close()
				r.confirmExcept(since, "ci-exchange")
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/ci-exchange", "ci-exchange", r.proof("ci-exchange", since.Add(-time.Second)), 409, "CLOSING_STATE_CHANGED")
			case "projectWithNoRepositoryNeedsNone":
				r.confirm("session-watch", since)
				r.confirm("store-fence", since)
				r.ageFloor()
				r.completeCode("")
			case "onlyTheListedExchangeConfirms":
				for _, who := range []string{"alice", "session-watch", "store-fence", "access"} {
					r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/ci-exchange", who, r.proof("ci-exchange", since), 403, "CLOSING_CONFIRMER_REQUIRED")
				}
			case "noExchangeConfirmerHoldsTheSwitch":
				r.confirm("session-watch", since)
				r.confirm("store-fence", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
			case "repositoryAddedAfterTheConfirmation":
				old := r.proof("ci-exchange", since)
				r.confirm("ci-exchange", since)
				join := r.join("example/b")
				r.create("Joining workload", join.Repository, 409)
				r.ready(join)
				r.create("Joining workload", join.Repository, 201)
				r.confirm("session-watch", since)
				r.confirm("store-fence", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/ci-exchange", "ci-exchange", old, 409, "CONFIRMED_REPOSITORIES_CHANGED")
				r.confirm("ci-exchange", since)
				r.completeCode("")
			case "repositoryGoneAfterTheConfirmation":
				r.confirm("ci-exchange", since)
				r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]string{"repo": "example/a"}, 200, "")
				if !slices.Contains(r.fenced().Repositories, "example/b") {
					t.Fatal("leaving repository lost its fence")
				}
				// A return normally removes this immutable entry. Remove it below the API
				// to prove that the final transaction rechecks even an impossible shrink.
				if _, err := r.database.Pool.Exec(t.Context(), `delete from project_repository_admissions where project_key=$1 and repository='example/b'`, r.key); err != nil {
					t.Fatal(err)
				}
				r.confirm("session-watch", since)
				r.confirm("store-fence", since)
				r.ageFloor()
				r.completeCode("CLOSING_CONFIRMATIONS_MISSING")
				r.confirm("ci-exchange", since)
				r.completeCode("")
			case "confirmedRepositoriesInput":
				path := "/api/v2/projects/" + r.key + "/privacy/confirmations/ci-exchange"
				for _, bad := range []any{nil, "example/a", []string{"example/b", "example/a"}, []string{"example/a", "example/a"}, []string{"not-a-repository"}} {
					body := map[string]any{"closing_since": since}
					if bad != nil {
						body["repositories"] = bad
					}
					r.expect("PUT", path, "ci-exchange", body, 400, "CLOSING_CONFIRMATION_INPUT")
				}
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/confirmations/session-watch", "session-watch", map[string]any{"closing_since": since, "repositories": []string{}}, 400, "CLOSING_CONFIRMATION_INPUT")
				r.expect("PUT", path, "ci-exchange", map[string]any{"closing_since": since, "repositories": []string{"example/a"}, "resources": 0}, 400, "CLOSING_CONFIRMATION_INPUT")
			}
		})
	}
}
