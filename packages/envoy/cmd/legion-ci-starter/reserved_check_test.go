package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	reservationTestApp  = 431
	reservationTestID   = 81
	reservationTestName = "legion-build-service"
	reservationTestHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func reservationTestRequest(request delivery.AdmittedServiceCIRequest) delivery.AdmittedServiceCIRequest {
	request.WorkflowID, request.Ref, request.Job = 468904044, "refs/heads/main", "ci"
	return request
}

type reservationTestPayload struct {
	Name        string `json:"name"`
	Head        string `json:"head_sha"`
	ExternalID  string `json:"external_id"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	CompletedAt string `json:"completed_at"`
	Output      struct {
		Title   string  `json:"title"`
		Summary string  `json:"summary"`
		Text    *string `json:"text"`
	} `json:"output"`
}

func (p reservationTestPayload) check(id, app int) map[string]any {
	return map[string]any{
		"id": id, "name": p.Name, "head_sha": p.Head, "external_id": p.ExternalID,
		"status": p.Status, "conclusion": p.Conclusion, "app": map[string]int{"id": app}, "output": p.Output,
	}
}

func reservationTestBoundary(t *testing.T, request delivery.AdmittedServiceCIRequest, stale func() bool, handle http.HandlerFunc) githubBoundary {
	t.Helper()
	root := "/repos/" + owner + "/" + repo
	endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case root + "/installation":
			fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","metadata":"read"}}`)
		case root:
			fmt.Fprint(w, `{"id":1146927990,"full_name":"`+owner+`/`+repo+`"}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "synthetic", "expires_at": time.Now().Add(time.Hour),
				"repositories": []map[string]any{{"id": 1146927990, "full_name": owner + "/" + repo}}})
		case root + "/actions/runs/4":
			event := "workflow_dispatch"
			if stale() {
				event = "pull_request"
			}
			fmt.Fprintf(w, `{"id":4,"workflow_id":468904044,"run_attempt":%d,"status":"in_progress","event":%q,"path":".github/workflows/test-target.yaml","head_sha":%q,"head_branch":"main","repository":{"id":1146927990,"full_name":%q},"head_repository":{"id":1146927990}}`,
				request.RunAttempt, event, reservationTestHead, owner+"/"+repo)
		case fmt.Sprintf("%s/actions/jobs/%d", root, request.JobID):
			fmt.Fprintf(w, `{"id":%d,"run_id":4,"run_attempt":%d,"name":"ci","status":"in_progress","head_sha":%q,"started_at":%q,"steps":[{"name":"Publish the build service request","conclusion":"success"}]}`,
				request.JobID, request.RunAttempt, reservationTestHead, request.StartedAt.Format(time.RFC3339))
		default:
			if r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("If-None-Match") != "" {
				t.Errorf("check request did not use a fresh installation read or write: %s %s", r.Method, r.URL)
			}
			handle(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.reserved-check-fixture", ID: reservationTestApp, PEM: pem}, endpoint,
		githubapp.WithConditionalReads(githubapp.NewConditionalReads()))
	if err != nil {
		t.Fatal(err)
	}
	return githubBoundary{client: client, appID: reservationTestApp}
}

func readReservationTestAttempt(t *testing.T, j *journal, id string) attempt {
	t.Helper()
	entry, err := j.read(id + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func restartReservationTest(t *testing.T, ctrl *controller, unlock *func(), id string) attempt {
	t.Helper()
	(*unlock)()
	j, closeJournal, err := openJournal(ctrl.journal.dir)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.journal, *unlock = j, closeJournal
	return readReservationTestAttempt(t, j, id)
}

func TestStarterRecoversOnlyTheExactCheckAfterAnUncertainReservation(t *testing.T) {
	for _, name := range []string{"original", "pre-upgrade unsubmitted", "replay", "stale original", "crash before POST"} {
		t.Run(name, func(t *testing.T) {
			replay, stale := name == "replay", name == "stale original"
			first, j, now, unlock := testAttemptWithUnlock(t)
			t.Cleanup(func() { unlock() })
			first.Request = reservationTestRequest(first.Request)
			request := first.Request
			if replay {
				first.SubmitStarted, first.Done = true, true
				first.Receipt = &githubapp.CheckRunPost{Conclusion: "failure", Summary: "The original test failed.", Text: `{"failed_targets":["//pkg:failure"]}`}
				if err := j.save(first); err != nil {
					t.Fatal(err)
				}
				request.RunAttempt, request.JobID = 2, 6
			}
			id := attemptID(request.RunID, request.RunAttempt, request.JobID)
			externalID := fmt.Sprintf("legion-ci:4:%d:exact-target", request.RunAttempt)
			var mu sync.Mutex
			var placeholder reservationTestPayload
			var completed map[string]any
			var posts, patches int
			var listing string
			var exactRead bool
			boundary := reservationTestBoundary(t, request, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return stale && exactRead
			}, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := strings.TrimPrefix(r.URL.Path, "/repos/"+owner+"/"+repo)
				switch {
				case r.Method == http.MethodGet && path == "/commits/"+reservationTestHead+"/check-runs":
					if r.URL.Query().Get("filter") != "all" || r.URL.Query().Get("check_name") != reservationTestName {
						t.Errorf("unexpected reservation search: %s", r.URL)
					}
					checks := []map[string]any{}
					switch listing {
					case "missing fields":
						fmt.Fprint(w, `{}`)
						return
					case "foreign App":
						checks = append(checks, placeholder.check(reservationTestID, reservationTestApp+1))
					case "duplicate":
						checks = append(checks, placeholder.check(reservationTestID, reservationTestApp), placeholder.check(reservationTestID+1, reservationTestApp))
					case "wrong output", "exact":
						checks = append(checks, placeholder.check(reservationTestID, reservationTestApp))
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(checks), "check_runs": checks})
				case r.Method == http.MethodPost && path == "/check-runs":
					posts++
					persisted, err := j.read(id + ".json")
					if err != nil || persisted.Reservation == nil || !persisted.Reservation.CreateStarted || persisted.SubmitStarted || persisted.Receipt != nil {
						t.Errorf("POST ran before reservation intent was saved: %+v, %v", persisted, err)
					}
					if err := json.NewDecoder(r.Body).Decode(&placeholder); err != nil || placeholder.Name != reservationTestName ||
						placeholder.Head != reservationTestHead || placeholder.ExternalID != externalID || placeholder.Status != "in_progress" ||
						placeholder.Conclusion != "" || placeholder.CompletedAt != "" || placeholder.Output.Text == nil || !strings.Contains(*placeholder.Output.Text, id) {
						t.Errorf("reservation POST = %+v, %v", placeholder, err)
					}
					panic(http.ErrAbortHandler)
				case r.Method == http.MethodGet && path == "/check-runs/81":
					exactRead = listing == "exact"
					w.Header().Set("ETag", `"readback"`)
					answer := completed
					if answer == nil {
						p := placeholder
						if listing == "wrong output" {
							p.Output.Summary = "Substituted placeholder."
						}
						answer = p.check(reservationTestID, reservationTestApp)
					}
					_ = json.NewEncoder(w).Encode(answer)
				case r.Method == http.MethodPatch && path == "/check-runs/81" && replay:
					patches++
					p := placeholder
					p.Output.Text = nil
					if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Status != "completed" || p.Conclusion != "failure" ||
						p.Output.Text == nil || !strings.Contains(*p.Output.Text, `"failed_targets":["//pkg:failure"]`) || !strings.Contains(*p.Output.Text, `"original_attempt"`) {
						t.Errorf("replay PATCH lost the original verdict: %+v, %v", p, err)
					}
					completed = p.check(reservationTestID, reservationTestApp)
					_ = json.NewEncoder(w).Encode(completed)
				default:
					t.Errorf("unexpected check request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			})
			var native []string
			ctrl := controller{journal: j, github: boundary, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
				native = append(native, op)
				persisted := readReservationTestAttempt(t, j, req.AttemptID)
				if persisted.Reservation == nil || !persisted.Reservation.Verified || persisted.Reservation.ID != reservationTestID || !persisted.SubmitStarted {
					t.Errorf("native admission ran before exact check verification was durable: %+v", persisted)
				}
				return workerReply{AttemptID: req.AttemptID, State: "pending", workerIdentity: workerIdentity{ManagerJobUID: "native-original"}}, nil
			}}
			var entry attempt
			if name == "pre-upgrade unsubmitted" {
				entry = attempt{workerRequest: workerRequest{AttemptID: id, Request: request}}
				if err := j.save(&entry); err != nil {
					t.Fatal(err)
				}
				entry = restartReservationTest(t, &ctrl, &unlock, id)
			} else {
				var err error
				entry, err = ctrl.admit(request, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if name == "crash before POST" {
				entry.Reservation.CreateStarted = true
				if err := j.save(&entry); err != nil {
					t.Fatal(err)
				}
				entry = restartReservationTest(t, &ctrl, &unlock, id)
				if err := ctrl.reconcile(t.Context(), &entry); err == nil {
					t.Fatal("an interrupted first POST allowed admission without a check")
				}
				mu.Lock()
				defer mu.Unlock()
				if posts != 0 || len(native) != 0 || entry.Reservation.Verified || entry.Done {
					t.Fatalf("an interrupted first POST sent a replacement or allowed native work: POSTs=%d native=%v attempt=%+v", posts, native, entry)
				}
				return
			}
			for _, observation := range []string{"missing fields", "", "", "foreign App", "duplicate", "wrong output"} {
				mu.Lock()
				listing = observation
				mu.Unlock()
				if err := ctrl.reconcile(t.Context(), &entry); err == nil {
					t.Fatalf("reservation proceeded with listing %q", observation)
				}
				entry = restartReservationTest(t, &ctrl, &unlock, id)
				if len(native) != 0 || entry.SubmitStarted || entry.Receipt != nil || entry.Done || entry.Reservation.Verified {
					t.Fatalf("reservation %q allowed native work or a replay verdict: %+v, %v", observation, entry, native)
				}
			}
			mu.Lock()
			listing = "exact"
			mu.Unlock()
			if err := ctrl.reconcile(t.Context(), &entry); err != nil {
				t.Fatal(err)
			}
			if !replay && !stale {
				entry = restartReservationTest(t, &ctrl, &unlock, id)
				if err := ctrl.reconcile(t.Context(), &entry); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if posts != 1 || entry.Reservation.ID != reservationTestID ||
				(replay && (patches != 1 || len(native) != 0 || !entry.Done || entry.CheckID != reservationTestID)) ||
				(stale && (patches != 0 || len(native) != 0 || !entry.Done)) ||
				(!replay && !stale && (patches != 0 || !slices.Equal(native, []string{"submit", "observe"}))) {
				t.Fatalf("POSTs=%d PATCHes=%d native=%v attempt=%+v", posts, patches, native, entry)
			}
		})
	}
}

func TestStarterCompletesOnlyAfterExactReadbackOfTheSavedVerdict(t *testing.T) {
	for _, lands := range []bool{false, true} {
		name := "first PATCH never commits"
		if lands {
			name = "first PATCH commits after controller restart"
		}
		t.Run(name, func(t *testing.T) {
			entry, j, _, unlock := testAttemptWithUnlock(t)
			t.Cleanup(func() { unlock() })
			entry.Request = reservationTestRequest(entry.Request)
			entry.Request.StartedAt = time.Now().Truncate(time.Second)
			now := func() time.Time { return entry.Request.StartedAt.Add(time.Minute) }
			verdict := unavailableCheck(entry.Request)
			inFlight, release, firstFinished := make(chan struct{}), make(chan struct{}), make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			var mu sync.Mutex
			var placeholder reservationTestPayload
			var completed map[string]any
			var posts, patches, checkReads, reporterReads int
			var firstTimestamp, readFault string
			boundary := reservationTestBoundary(t, entry.Request, func() bool {
				mu.Lock()
				defer mu.Unlock()
				reporterReads++
				return false
			}, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := strings.TrimPrefix(r.URL.Path, "/repos/"+owner+"/"+repo)
				switch {
				case r.Method == http.MethodGet && path == "/commits/"+reservationTestHead+"/check-runs":
					checks := []map[string]any{}
					if placeholder.Name != "" {
						checks = append(checks, placeholder.check(reservationTestID, reservationTestApp))
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(checks), "check_runs": checks})
				case r.Method == http.MethodPost && path == "/check-runs":
					posts++
					if posts != 1 || json.NewDecoder(r.Body).Decode(&placeholder) != nil {
						t.Error("completion tried to reserve a replacement check")
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"id":81}`)
				case r.Method == http.MethodGet && path == "/check-runs/81":
					checkReads++
					switch {
					case readFault == "unavailable":
						http.Error(w, "read stopped before PATCH", http.StatusServiceUnavailable)
					case readFault == "wrong App":
						wrong := maps.Clone(completed)
						wrong["app"] = map[string]int{"id": reservationTestApp + 1}
						_ = json.NewEncoder(w).Encode(wrong)
					case readFault == "wrong text":
						wrong := maps.Clone(completed)
						wrong["output"] = map[string]string{"title": verdict.Title, "summary": verdict.Summary, "text": "substituted"}
						_ = json.NewEncoder(w).Encode(wrong)
					case completed != nil:
						_ = json.NewEncoder(w).Encode(completed)
					default:
						_ = json.NewEncoder(w).Encode(placeholder.check(reservationTestID, reservationTestApp))
					}
				case r.Method == http.MethodPatch && path == "/check-runs/81":
					patches++
					var patch reservationTestPayload
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || patch.Status != "completed" ||
						patch.Conclusion != verdict.Conclusion || patch.Output.Title != verdict.Title || patch.Output.Summary != verdict.Summary ||
						patch.Output.Text == nil || *patch.Output.Text != verdict.Text {
						t.Error("PATCH did not carry the first saved verdict")
					}
					if patches != 1 {
						http.Error(w, "duplicate completion write", http.StatusConflict)
						return
					}
					firstTimestamp = patch.CompletedAt
					close(inFlight)
					mu.Unlock()
					<-release
					mu.Lock()
					defer close(firstFinished)
					if lands {
						answer := patch.check(reservationTestID, reservationTestApp)
						answer["head_sha"], answer["name"], answer["external_id"] = placeholder.Head, placeholder.Name, placeholder.ExternalID
						answer["completed_at"] = firstTimestamp
						completed = answer
					}
					panic(http.ErrAbortHandler)
				default:
					t.Errorf("unexpected check request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			defer releaseOnce()
			var native []string
			ctrl := controller{journal: j, github: boundary, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
				native = append(native, op)
				switch op {
				case "submit":
					return workerReply{AttemptID: req.AttemptID, State: "pending", workerIdentity: workerIdentity{ManagerJobUID: "native-original"}}, nil
				case "observe":
					return workerReply{AttemptID: req.AttemptID, State: "lost", workerIdentity: req.workerIdentity}, nil
				case "cleanup":
					return workerReply{AttemptID: req.AttemptID, State: "absent", workerIdentity: req.workerIdentity}, nil
				default:
					t.Fatalf("unexpected native operation %s", op)
					return workerReply{}, nil
				}
			}}
			admitted, err := ctrl.admit(entry.Request, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := ctrl.reconcile(t.Context(), &admitted); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			readFault = "unavailable"
			mu.Unlock()
			if err := ctrl.reconcile(t.Context(), &admitted); err == nil {
				t.Fatal("failed GET before PATCH did not stop completion")
			}
			restored := restartReservationTest(t, &ctrl, &unlock, admitted.AttemptID)
			if restored.Receipt == nil || *restored.Receipt != verdict || restored.PublishStarted || restored.CheckID != 0 || restored.Done ||
				!slices.Equal(native, []string{"submit", "observe"}) {
				t.Fatal("failed preflight lost the first receipt or allowed a write or cleanup")
			}
			mu.Lock()
			readFault = ""
			mu.Unlock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			returned := make(chan error, 1)
			go func() { returned <- ctrl.reconcile(ctx, &restored) }()
			select {
			case <-inFlight:
			case err := <-returned:
				t.Fatalf("reconciliation returned before the first PATCH: %v", err)
			case <-t.Context().Done():
				t.Fatal("the first PATCH never reached the fixture")
			}
			saved := readReservationTestAttempt(t, ctrl.journal, admitted.AttemptID)
			if !saved.PublishStarted || saved.Receipt == nil || *saved.Receipt != verdict || saved.CheckID != 0 {
				t.Fatal("the first PATCH preceded its durable verdict or write intent")
			}
			cancel()
			if err := <-returned; err == nil {
				t.Fatal("lost first PATCH reply was accepted without completed readback")
			}
			restored = restartReservationTest(t, &ctrl, &unlock, admitted.AttemptID)
			mu.Lock()
			readsBefore, reporterBefore := checkReads, reporterReads
			mu.Unlock()
			for range 2 {
				_ = ctrl.reconcile(t.Context(), &restored)
			}
			mu.Lock()
			writes, reservations, receiptReads, activityReads := patches, posts, checkReads-readsBefore, reporterReads-reporterBefore
			timestamp, timeErr := time.Parse(time.RFC3339, firstTimestamp)
			mu.Unlock()
			if writes != 1 || reservations != 1 || receiptReads != 2 || activityReads != 0 ||
				timeErr != nil || timestamp.Before(entry.Request.StartedAt) || !timestamp.Before(reportingDeadline(entry.Request)) ||
				restored.CheckID != 0 || restored.Done || !slices.Equal(native, []string{"submit", "observe"}) {
				t.Fatalf("unresolved active recovery sent %d PATCH, %d POST, %d check GET and %d reporter GET across the two passes",
					writes, reservations, receiptReads, activityReads)
			}
			releaseOnce()
			<-firstFinished
			if !lands {
				_ = ctrl.reconcile(t.Context(), &restored)
				mu.Lock()
				defer mu.Unlock()
				if restored.CheckID != 0 || restored.Done || patches != 1 || completed != nil {
					t.Fatal("uncommitted first PATCH settled or authorized another write")
				}
				return
			}
			for _, fault := range []string{"wrong App", "wrong text"} {
				mu.Lock()
				readFault = fault
				mu.Unlock()
				if err := ctrl.reconcile(t.Context(), &restored); err == nil || restored.Done {
					t.Fatalf("completion accepted readback with %s", fault)
				}
			}
			mu.Lock()
			readFault = ""
			mu.Unlock()
			if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || restored.CheckID != reservationTestID ||
				!slices.Equal(native, []string{"submit", "observe", "cleanup"}) {
				t.Fatal("recovery did not adopt the completed original check exactly once")
			}
			mu.Lock()
			defer mu.Unlock()
			if patches != 1 || posts != 1 || completed["completed_at"] != firstTimestamp {
				t.Fatal("recovery replaced the first write or completion timestamp")
			}
		})
	}
}
