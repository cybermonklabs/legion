package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheRepositoryJoinRoutesAnswerExactly(t *testing.T) {
	// Not parallel: the periodic-pass case measures the production fifteen-second interval.
	for _, name := range []string{"requestCreatedBody", "requestRepeatedAnswersTheOpenJoin", "requestInputRefused", "requestOfAnAdmittedRepositoryRefused", "confirmationBody", "confirmationOfNoJoinIs404", "confirmationFinerThanAMicrosecondRefused", "confirmationByAnotherSubjectRefused", "notReadyRefusalNamesTheRepositoryAndTheRoute", "privacyReadAtV1CarriesTheJoins", "passRunsAtBootAndWithinFifteenSeconds"} {
		t.Run(name, func(t *testing.T) {
			r := repositoryJoinRig(t)
			r.defaultRepository("example/base")
			issue := r.create("Existing member", "example/base", 201)
			r.close()
			path := "/api/v2/projects/" + r.key + "/privacy/repository-joins"
			if name == "requestInputRefused" {
				for _, body := range []map[string]any{{}, {"repository": nil}, {"repository": "no-slash"}, {"repository": 17}, {"repository": "owner/name/extra"}} {
					r.expect("POST", path, "alice", body, 400, "REPOSITORY_JOIN_INPUT")
				}
				return
			}
			if name == "requestOfAnAdmittedRepositoryRefused" {
				r.expect("POST", path, "alice", map[string]string{"repository": "example/base"}, 409, "REPOSITORY_ALREADY_ADMITTED")
				return
			}
			if name == "notReadyRefusalNamesTheRepositoryAndTheRoute" {
				body := r.expect("POST", "/api/v2/issues", "alice", map[string]string{"project": r.key, "title": "Not ready", "repo": "example/new"}, 409, "REPOSITORY_JOIN_NOT_READY")
				if !strings.Contains(string(body), "example/new") || !strings.Contains(string(body), path) {
					t.Fatalf("join refusal omitted repository or route: %s", body)
				}
				return
			}
			if name == "passRunsAtBootAndWithinFifteenSeconds" {
				r.missRepositoryChange(issue, "example/boot-recovery")
				go access.ReconcileRepositoryMembershipsEvery(t.Context(), r.database.Pool, r.server.deps.GitHub)
				waitFor := func(repository string) {
					deadline := time.NewTimer(20 * time.Second)
					defer deadline.Stop()
					pace := time.NewTicker(50 * time.Millisecond)
					defer pace.Stop()
					for {
						var admitted bool
						if err := r.database.Pool.QueryRow(t.Context(), `select exists(select 1 from project_repository_admissions where project_key=$1 and repository=$2 and admitted_via='recovery')`, r.key, repository).Scan(&admitted); err != nil {
							t.Fatal(err)
						}
						if admitted {
							return
						}
						select {
						case <-deadline.C:
							t.Fatalf("membership pass did not recover %s at boot or on its fifteen-second tick", repository)
						case <-pace.C:
						}
					}
				}
				waitFor("example/boot-recovery")
				r.missRepositoryChange(issue, "example/tick-recovery")
				waitFor("example/tick-recovery")
				return
			}
			join := r.join("example/joined")
			proof := map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}
			confirmPath := path + "/confirmations/ci-exchange"
			switch name {
			case "requestCreatedBody":
				if join.Project != r.key || join.Repository != "example/joined" || join.RepositoryID <= 0 || join.State != "pending" || len(join.Confirmations) != 0 || !strings.HasSuffix(join.RequestedAt, "000Z") {
					t.Fatalf("created join shape: %+v", join)
				}
			case "requestRepeatedAnswersTheOpenJoin":
				var again access.RepositoryJoin
				if err := json.Unmarshal(r.expect("POST", path, "alice", map[string]string{"repository": join.Repository}, 200, ""), &again); err != nil {
					t.Fatal(err)
				}
				if again.RequestedAt != join.RequestedAt || again.RepositoryID != join.RepositoryID || again.State != join.State {
					t.Fatalf("repeat replaced the open join: %+v => %+v", join, again)
				}
			case "confirmationBody":
				var answer repositoryJoinConfirmationAnswer
				if err := json.Unmarshal(r.expect("PUT", confirmPath, "ci-exchange", proof, 200, ""), &answer); err != nil {
					t.Fatal(err)
				}
				if answer.Project != r.key || answer.Repository != join.Repository || answer.RequestedAt != join.RequestedAt || answer.Stopper != "ci-exchange" || answer.Count != 0 || answer.ConfirmedAt.IsZero() {
					t.Fatalf("confirmation body: %+v", answer)
				}
			case "confirmationOfNoJoinIs404":
				proof["repository"] = "example/absent"
				r.expect("PUT", confirmPath, "ci-exchange", proof, 404, "REPOSITORY_JOIN_NOT_FOUND")
			case "confirmationFinerThanAMicrosecondRefused":
				stamp, _ := time.Parse(time.RFC3339Nano, join.RequestedAt)
				proof["requested_at"] = stamp.Add(time.Nanosecond).Format(time.RFC3339Nano)
				r.expect("PUT", confirmPath, "ci-exchange", proof, 400, "CLOSING_CONFIRMATION_INPUT")
				proof["requested_at"] = strings.TrimSuffix(join.RequestedAt, "Z") + "1Z"
				r.expect("PUT", confirmPath, "ci-exchange", proof, 400, "CLOSING_CONFIRMATION_INPUT")
			case "confirmationByAnotherSubjectRefused":
				r.expect("PUT", confirmPath, "lane-writes-h", proof, 403, "CLOSING_CONFIRMER_REQUIRED")
			case "privacyReadAtV1CarriesTheJoins":
				var answer projectPrivacy
				if err := json.Unmarshal(r.expect("GET", "/api/v1/projects/"+r.key+"/privacy", "alice", nil, 200, ""), &answer); err != nil {
					t.Fatal(err)
				}
				if answer.RepositoryJoins == nil || len(*answer.RepositoryJoins) != 1 || (*answer.RepositoryJoins)[0].RequestedAt != join.RequestedAt {
					t.Fatalf("v1 omitted joins: %+v", answer)
				}
			}
		})
	}
}

func TestARepositoryWriteRacingAClosingIsAdmittedOrRefused(t *testing.T) {
	t.Parallel()
	for range 12 {
		r := repositoryJoinRig(t)
		result := make(chan error, 1)
		ctx := r.ownerContext()
		go func() {
			_, _, err := r.server.startClosing(ctx, r.key, model.Actor{Kind: "user", ID: "alice"})
			result <- err
		}()
		status, body := r.request("POST", "/api/v2/issues", "alice", map[string]string{"project": r.key, "title": "Racing closing", "repo": "example/race"})
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if status != 201 && status != 409 {
			t.Fatalf("racing repository write = %d: %s", status, body)
		}
		var admitted, member bool
		if err := r.database.Pool.QueryRow(t.Context(), `select exists(select 1 from project_repository_members where project_key=$1 and repository='example/race'),exists(select 1 from project_repository_admissions where project_key=$1 and repository='example/race')`, r.key).Scan(&member, &admitted); err != nil {
			t.Fatal(err)
		}
		if member != admitted || (status == 201) != admitted {
			t.Fatalf("racing write status=%d member=%t admitted=%t: %s", status, member, admitted, body)
		}
	}
}

func TestTheLiveSocketResolvesAgainWhenTheFirstAdmissionComes(t *testing.T) {
	t.Parallel()
	previous := model.Viewer{Open: true}
	next := model.Viewer{Open: true, AnyAdmitted: true}
	if !sightMoved(previous, next, nil) {
		t.Fatal("a first admission did not invalidate an open viewer's sight")
	}
	r := repositoryJoinRig(t)
	r.close()
	join := r.join("example/joined")
	r.ready(join)
	listener, err := r.database.Pool.Listener(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(t.Context())
	if _, err := listener.Exec(t.Context(), "listen "+store.AccessChangedChannel); err != nil {
		t.Fatal(err)
	}
	r.create("First admission", join.Repository, 201)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	notification, err := listener.WaitForNotification(ctx)
	if err != nil || notification.Channel != store.AccessChangedChannel {
		t.Fatalf("join consumption did not announce access: %+v %v", notification, err)
	}
}
