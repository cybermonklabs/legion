package dispatch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const dispatchToken = "dispatch-test-token"

func TestDispatchStateReadRefusesRedirect(t *testing.T) {
	t.Parallel()
	var redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	t.Cleanup(target.Close)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/foreign", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL+"/api/v2/projects/ACME/legion/check-in", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got := redirected.Swap(0); got != 1 {
		t.Fatalf("the redirect-following control made %d requests to the second HTTPS listener, want one", got)
	}
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, server.Client().Transport))
	const id = "cce0b6dd-3fc0-465c-bb12-b45202b94b8e"
	_, err = client.CheckIn(t.Context(), "ACME", 0, legion.CheckIn{})
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusTemporaryRedirect {
		t.Fatalf("check-in returned %v, want HTTP 307", err)
	}
	err = client.UploadStateRead(t.Context(), "ACME", id, 0, []byte(`{}`))
	if !errors.As(err, &refusal) || refusal.Status != http.StatusTemporaryRedirect {
		t.Fatalf("upload returned %v, want HTTP 307", err)
	}
	if got := redirected.Load(); got != 0 {
		t.Fatalf("the second HTTPS listener received %d requests, want zero", got)
	}
}

func TestDispatchStateReadRequiresHTTPS(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	t.Cleanup(server.Close)
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	const id = "cce0b6dd-3fc0-465c-bb12-b45202b94b8e"
	_, err := client.CheckIn(t.Context(), "ACME", 0, legion.CheckIn{})
	if err == nil || !strings.Contains(err.Error(), "require an HTTPS") {
		t.Fatalf("check-in over HTTP returned %v, want the HTTPS origin requirement", err)
	}
	err = client.UploadStateRead(t.Context(), "ACME", id, 0, []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "require an HTTPS") {
		t.Fatalf("upload over HTTP returned %v, want the HTTPS origin requirement", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("the HTTP listener received %d requests, want zero", got)
	}
}

func TestTaskTakeMarksEveryReturnAndKeepsItsBody(t *testing.T) {
	const path = "/api/v2/issues/LEGION-208/tasks/default%2Fwork/take"
	input := TaskTake{TeamRun: "d4fadf1f-93d1-42ba-ae2b-e3d77b14beb7",
		RequestID: "4639ffd5-d7d4-4a0f-864d-136ef2fc4c3c", ReadinessRevision: 7}
	returned := input
	returned.Retry = &report.TaskRetry{Attempt: "da744dc4-98bb-43b1-88a5-ae2606370011",
		Receipt: "c912b226-20db-4b03-80ec-b3d43de485bb"}
	for _, tc := range []struct {
		name, uri string
		body      TaskTake
	}{
		{"ordinary take", path, input},
		{"return on a rolled-back receiver", path + "?return=true", returned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan struct{}, 3)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- struct{}{}
				if r.Method != http.MethodPost || r.URL.RequestURI() != tc.uri {
					t.Errorf("%s %s, want POST %s", r.Method, r.URL.RequestURI(), tc.uri)
				}
				var body TaskTake
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, tc.body) {
					t.Errorf("sent %+v (%v), want %+v", body, err, tc.body)
				}
				if tc.body.Retry != nil {
					writeJSONStatus(t, w, http.StatusBadRequest, json.RawMessage(`{"code":"QUERY_KEY_UNKNOWN","error":"this route does not declare the query key \"return\"","key":"return","declared":[]}`))
					return
				}
				writeJSON(t, w, json.RawMessage(`{"task":"default/work","attempt":"da744dc4-98bb-43b1-88a5-ae2606370011","team_run":"d4fadf1f-93d1-42ba-ae2b-e3d77b14beb7"}`))
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
			grant, err := client.TakeTask(t.Context(), "LEGION-208", "default/work", tc.body)
			if tc.body.Retry == nil {
				if err != nil || grant.Attempt == "" {
					t.Fatalf("ordinary Take returned %+v (%v)", grant, err)
				}
			} else {
				var refusal *Error
				if !errors.As(err, &refusal) || refusal.Status != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" || grant.Attempt != "" {
					t.Fatalf("older Dispatch returned %+v (%v), want the query refusal and no grant", grant, err)
				}
			}
			if sent := len(requests); sent != 1 {
				t.Fatalf("sent %d requests, want exactly one with no unmarked retry", sent)
			}
		})
	}
}

func TestConfirmTaskLaunchRequiresMarkedReportBinding(t *testing.T) {
	const launchPath = "/api/v2/issues/LEGION-208/runs/da744dc4-98bb-43b1-88a5-ae2606370011/launches/1"
	const durableCatalogue = `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`
	binding := report.Binding{TeamRun: "d4fadf1f-93d1-42ba-ae2b-e3d77b14beb7",
		BindingID: "4639ffd5-d7d4-4a0f-864d-136ef2fc4c3c", ReadinessRevision: 7}
	for _, tc := range []struct {
		name       string
		catalogue  string
		bindStatus int
		answer     string
		durable    bool
	}{
		{"prior catalogue refuses before binding", `{"paths":{"/api/v2/issues/{key}/runs/{run}/report":{"put":{}}}}`, 0, "", false},
		{"mixed replica refuses the marked bind", durableCatalogue, http.StatusBadRequest, "", false},
		{"an unmarked answer cannot deliver the launch", durableCatalogue, http.StatusOK, `{"placement":{"workspace":"issue","place_key":"LEGION-208"}}`, false},
		{"durable producer confirms the first launch", durableCatalogue, http.StatusOK, `{"placement":{"workspace":"issue","place_key":"LEGION-208"},"report_write_route":"reports"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan string, 3)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				calls <- r.Method + " " + r.URL.RequestURI()
				switch r.Method {
				case http.MethodGet:
					writeJSON(t, w, json.RawMessage(tc.catalogue))
				case http.MethodPut:
					if r.URL.Path != launchPath || r.URL.RawQuery != "report_write_route=reports" {
						t.Errorf("confirmation PUT = %s, want the marked task launch path", r.URL)
					}
					var got report.Binding
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != binding {
						t.Errorf("confirmation submitted %+v, %v, want the exact reserved binding %+v", got, err, binding)
					}
					if tc.bindStatus == http.StatusOK {
						writeJSON(t, w, json.RawMessage(tc.answer))
						return
					}
					w.WriteHeader(http.StatusBadRequest)
					writeJSON(t, w, json.RawMessage(`{"code":"QUERY_KEY_UNKNOWN","error":"unknown query key"}`))
				}
			})
			server := httptest.NewServer(handler)
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
			got, err := client.ConfirmTaskLaunch(t.Context(), "LEGION-208", "da744dc4-98bb-43b1-88a5-ae2606370011", 1, binding)
			wantCalls := []string{"GET /api/v2/openapi"}
			if tc.bindStatus != 0 {
				wantCalls = append(wantCalls, "PUT "+launchPath+"?report_write_route=reports")
			}
			var sent []string
			for len(calls) > 0 {
				sent = append(sent, <-calls)
			}
			if !slices.Equal(sent, wantCalls) {
				t.Fatalf("task launch sent %q, want %q", sent, wantCalls)
			}
			if tc.durable {
				if err != nil || got.Placement == nil || got.Placement.PlaceKey != "LEGION-208" || got.ReportWriteRoute != "reports" {
					t.Fatalf("durable confirmation = %+v (%v)", got, err)
				}
			} else if err == nil || got.Placement != nil {
				t.Fatalf("incompatible confirmation = %+v (%v), want refusal before delivery", got, err)
			}
		})
	}
}

func TestConfirmTaskWorkerKeyCannotUseTheLegacyQueryOnAMixedReplica(t *testing.T) {
	t.Parallel()
	var wroteLegacyLaunch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			writeJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case r.URL.Query().Get("report_write_route") == "reports":
			wroteLegacyLaunch = true
			writeJSON(t, w, json.RawMessage(`{"placement":{"workspace":"issue","place_key":"LEGION-208"},"report_write_route":"reports"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(t, w, json.RawMessage(`{"code":"QUERY_VALUE_INVALID","error":"unknown report write route"}`))
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	binding := report.Binding{Session: "worker-session", WorkerKey: new(strings.Repeat("A", 43)),
		TeamRun: "d4fadf1f-93d1-42ba-ae2b-e3d77b14beb7", BindingID: "4639ffd5-d7d4-4a0f-864d-136ef2fc4c3c", ReadinessRevision: 7}
	if _, err := client.ConfirmTaskLaunch(t.Context(), "LEGION-208", "da744dc4-98bb-43b1-88a5-ae2606370011", 1, binding); err == nil || wroteLegacyLaunch {
		t.Fatalf("a legacy replica accepted a key-required launch: write=%t, err=%v", wroteLegacyLaunch, err)
	}
}

func TestConfirmTaskLaunchTellsADispatchThatKeepsNoTaskTextsFromOneThatDoes(t *testing.T) {
	bound := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, field string
		want        *report.SavedTaskText
	}{
		{"today's Dispatch passes over the text and says nothing of it", ``, nil},
		{"the launch has no text", `,"task_text":{}`, &report.SavedTaskText{}},
		{"the launch has its text", `,"task_text":{"text":"Work.","bound_at":"2026-12-29T06:00:00Z"}`, &report.SavedTaskText{Text: "Work.", BoundAt: &bound}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan report.Binding, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
					return
				}
				var got report.Binding
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("decode the confirmation: %v", err)
				}
				sent <- got
				writeJSON(t, w, json.RawMessage(`{"placement":{"workspace":"issue","place_key":"LEGION-208"},"report_write_route":"reports"`+tc.field+`}`))
			}))
			defer server.Close()
			text := report.TaskText{Text: "Work.", PlanID: "da744dc4-98bb-43b1-88a5-ae2606370011", PlanVersion: 3}
			answer, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ConfirmTaskLaunch(
				t.Context(), "LEGION-208", "da744dc4-98bb-43b1-88a5-ae2606370011", 1, report.Binding{TaskText: &text})
			if err != nil || !reflect.DeepEqual(answer.TaskText, tc.want) {
				t.Fatalf("the confirmation said %+v (%v), want %+v", answer.TaskText, err, tc.want)
			}
			if got := <-sent; got.TaskText == nil || *got.TaskText != text {
				t.Fatalf("Dispatch received %+v, want the text and its plan", got.TaskText)
			}
		})
	}
}

func TestRankOrderReadsDispatchsCommittedOrderOfTheProject(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		want  RankOrder
	}{
		{
			name:  "placed keys",
			reply: `{"project":"LEGION","revision":7,"keys":["LEGION-9","LEGION-1","LEGION-4"]}`,
			want:  RankOrder{Project: "LEGION", Revision: 7, Keys: []string{"LEGION-9", "LEGION-1", "LEGION-4"}},
		},
		{
			name:  "no key placed",
			reply: `{"project":"LEGION","revision":8,"keys":[]}`,
			want:  RankOrder{Project: "LEGION", Revision: 8, Keys: []string{}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/LEGION/rank-order" || r.URL.RawQuery != "" {
					t.Errorf("request = %s %s, want GET /api/v2/projects/LEGION/rank-order", r.Method, r.URL)
				}
				assertBearer(t, r)
				writeJSON(t, w, json.RawMessage(tc.reply))
			}))
			defer server.Close()
			got, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).RankOrder(context.Background(), "LEGION")
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RankOrder = %#v, %v, want %#v", got, err, tc.want)
			}
		})
	}
}

func TestRankOrderRefusesAnAnswerForAnotherProjectOrWithNullKeys(t *testing.T) {
	for _, tc := range []struct{ name, reply string }{
		{"another project", `{"project":"OTHER","revision":7,"keys":["OTHER-1"]}`},
		{"no project", `{"revision":7,"keys":["LEGION-1"]}`},
		{"null keys", `{"project":"LEGION","revision":7,"keys":null}`},
		{"unread", `{"project":"LEGION","revision":7,"unread":{"code":"RANK_BOUND","reason":"cycle"}}`},
		{"no revision", `{"project":"LEGION","keys":[]}`},
		{"negative revision", `{"project":"LEGION","revision":-1,"keys":[]}`},
		{"no keys", `{"project":"LEGION","revision":7}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(t, w, json.RawMessage(tc.reply))
			}))
			defer server.Close()
			got, err := New(server.URL, dispatchtest.Contract, nil).RankOrder(context.Background(), "LEGION")
			if err == nil || !reflect.DeepEqual(got, RankOrder{}) {
				t.Fatalf("RankOrder answered with %s = %#v, %v; want it refused with no order", tc.reply, got, err)
			}
		})
	}
	t.Run("refusal", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "PROJECT_NOT_FOUND", "error": "project not found"})
		}))
		defer server.Close()
		got, err := New(server.URL, dispatchtest.Contract, nil).RankOrder(context.Background(), "LEGION")
		var refusal *Error
		if !reflect.DeepEqual(got, RankOrder{}) || !errors.As(err, &refusal) || refusal.Code != "PROJECT_NOT_FOUND" {
			t.Fatalf("RankOrder = %#v, %v; want Dispatch's PROJECT_NOT_FOUND refusal", got, err)
		}
	})
}

func TestDeliveryRankDecodesDecisionAndUnread(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		returned, starting, holding, waiting []string
		body, reply                          string
		want                                 DeliveryRankAnswer
	}{
		{
			name:     "decision",
			returned: []string{"LEGION-7", "LEGION-3"}, starting: []string{"LEGION-1", "LEGION-9"},
			holding: []string{"LEGION-4"}, waiting: []string{"LEGION-3", "LEGION-9"},
			body:  `{"returned":["LEGION-7","LEGION-3"],"starting":["LEGION-1","LEGION-9"],"holding":["LEGION-4"],"waiting":["LEGION-3","LEGION-9"]}`,
			reply: `{"project":"LEGION","rank_order":"priority_first","bands":[{"band":"P1","returned":["LEGION-3"],"starting":["LEGION-9","LEGION-1"]},{"band":"none","returned":["LEGION-7"],"starting":[]}],"first":"LEGION-3","holders":[{"issue":"LEGION-4","below_first":true}],"read_set":{"issues":{"LEGION-1":12,"LEGION-3":4,"LEGION-4":10,"LEGION-7":9,"LEGION-9":2,"OTHER-5":31},"projects":{"LEGION":7,"OTHER":3}},"hidden_inputs":true,"read_at":"2026-12-01T14:00:00.123456Z"}`,
			want: DeliveryRankAnswer{Decision: &issues.DeliveryRankDecision{
				Project: "LEGION", Setting: "priority_first",
				Bands: []issues.RankBand{
					{Band: "P1", Returned: []string{"LEGION-3"}, Starting: []string{"LEGION-9", "LEGION-1"}},
					{Band: "none", Returned: []string{"LEGION-7"}, Starting: []string{}},
				},
				First:   new("LEGION-3"),
				Holders: []issues.RankHolder{{Issue: "LEGION-4", BelowFirst: true}},
				ReadSet: issues.RankReadSet{
					Issues:   map[string]int64{"LEGION-1": 12, "LEGION-3": 4, "LEGION-4": 10, "LEGION-7": 9, "LEGION-9": 2, "OTHER-5": 31},
					Projects: map[string]int64{"LEGION": 7, "OTHER": 3},
				},
				HiddenInputs: true, ReadAt: time.Date(2026, 12, 1, 14, 0, 0, 123456000, time.UTC),
			}},
		},
		{
			name:     "decision with no first",
			starting: []string{"LEGION-1"}, holding: []string{"LEGION-4"},
			body:  `{"returned":[],"starting":["LEGION-1"],"holding":["LEGION-4"]}`,
			reply: `{"project":"LEGION","rank_order":"board_rank_alone","bands":[{"band":"all","returned":[],"starting":["LEGION-1"]}],"first":null,"holders":[{"issue":"LEGION-4","below_first":false}],"read_set":{"issues":{"LEGION-1":12,"LEGION-4":10},"projects":{"LEGION":7}},"hidden_inputs":false,"read_at":"2026-12-01T14:00:00Z"}`,
			want: DeliveryRankAnswer{Decision: &issues.DeliveryRankDecision{
				Project: "LEGION", Setting: "board_rank_alone",
				Bands:   []issues.RankBand{{Band: "all", Returned: []string{}, Starting: []string{"LEGION-1"}}},
				Holders: []issues.RankHolder{{Issue: "LEGION-4"}},
				ReadSet: issues.RankReadSet{Issues: map[string]int64{"LEGION-1": 12, "LEGION-4": 10}, Projects: map[string]int64{"LEGION": 7}},
				ReadAt:  time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC),
			}},
		},
		{
			name:     "decision with rank revisions",
			starting: []string{"LEGION-1"}, holding: []string{"LEGION-4"},
			body:  `{"returned":[],"starting":["LEGION-1"],"holding":["LEGION-4"]}`,
			reply: `{"project":"LEGION","rank_order":"priority_first","bands":[{"band":"all","returned":[],"starting":["LEGION-1"]}],"first":null,"holders":[{"issue":"LEGION-4","below_first":false}],"read_set":{"issues":{"LEGION-1":12,"LEGION-4":10,"OTHER-5":31},"projects":{"LEGION":7,"OTHER":3}},"rank_revisions":{"issues":{"LEGION-1":2,"LEGION-4":0,"OTHER-5":5},"projects":{"LEGION":1,"OTHER":0}},"hidden_inputs":false,"read_at":"2026-12-01T14:00:00Z"}`,
			want: DeliveryRankAnswer{Decision: &issues.DeliveryRankDecision{
				Project: "LEGION", Setting: "priority_first",
				Bands:   []issues.RankBand{{Band: "all", Returned: []string{}, Starting: []string{"LEGION-1"}}},
				Holders: []issues.RankHolder{{Issue: "LEGION-4"}},
				ReadSet: issues.RankReadSet{
					Issues:   map[string]int64{"LEGION-1": 12, "LEGION-4": 10, "OTHER-5": 31},
					Projects: map[string]int64{"LEGION": 7, "OTHER": 3},
				},
				Revisions: &issues.RankReadSet{
					Issues:   map[string]int64{"LEGION-1": 2, "LEGION-4": 0, "OTHER-5": 5},
					Projects: map[string]int64{"LEGION": 1, "OTHER": 0},
				},
				ReadAt: time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC),
			}},
		},
		{
			name:  "unread",
			body:  `{"returned":[],"starting":[]}`,
			reply: `{"project":"LEGION","unread":{"code":"RANK_BOUND","reason":"A bound stopped the read."},"read_at":"2026-12-01T14:00:00Z"}`,
			want:  DeliveryRankAnswer{Unread: &issues.RankUnread{Code: "RANK_BOUND", Reason: "A bound stopped the read."}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/projects/LEGION/delivery-rank" {
					t.Errorf("request = %s %s, want POST /api/v2/projects/LEGION/delivery-rank", r.Method, r.URL.Path)
				}
				assertBearer(t, r)
				var body json.RawMessage
				decodeJSON(t, r, &body)
				if string(body) != tc.body {
					t.Errorf("request body = %s, want %s", body, tc.body)
				}
				writeJSON(t, w, json.RawMessage(tc.reply))
			}))
			defer server.Close()
			got, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).DeliveryRank(context.Background(), "LEGION", tc.returned, tc.starting, tc.holding, tc.waiting)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DeliveryRank = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestDeliveryRankDistinguishesRouter404(t *testing.T) {
	for _, tc := range []struct {
		code, message string
		missingRoute  bool
	}{
		{"NO_ROUTE", "no route for POST /api/v2/projects/LEGION/delivery-rank", true},
		{"PROJECT_NOT_FOUND", "project not found", false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": tc.code, "error": tc.message})
			}))
			defer server.Close()
			got, err := New(server.URL, dispatchtest.Contract, nil).DeliveryRank(context.Background(), "LEGION", nil, nil, nil, nil)
			var refusal *Error
			if got != (DeliveryRankAnswer{}) || errors.Is(err, ErrNoDeliveryRankRoute) != tc.missingRoute ||
				!errors.As(err, &refusal) || refusal.Code != tc.code || refusal.Message != tc.message {
				t.Fatalf("DeliveryRank = %+v, %v, want a %s refusal, missing route %t", got, err, tc.code, tc.missingRoute)
			}
		})
	}
}

func TestListIssuesFiltersStatusesWithoutChangingDispatchOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues" {
			t.Fatalf("request = %s %s, want GET /api/v2/issues", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("project"); got != "LEGION" {
			t.Fatalf("project query = %q, want LEGION", got)
		}
		if got := r.URL.Query().Get("status"); got != "" {
			t.Fatalf("status query = %q, want no server-side status filter", got)
		}
		assertBearer(t, r)
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"key": "LEGION-1", "title": "Triage", "status": "triage", "rank": "a"},
			{"key": "LEGION-3", "title": "First todo", "status": "todo", "rank": "b", "labels": []string{"frontend", "Legion"}},
			{"key": "LEGION-2", "title": "Second todo", "status": "todo", "rank": "c", "parent": "LEGION-1", "labels": []string{}},
		}))
	}))
	defer server.Close()

	issues, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ListIssues(context.Background(), "LEGION", []string{"todo"})
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("listed issues = %#v, want two todo issues", issues)
	}
	if issues[0].Key != "LEGION-3" || fmt.Sprint(issues[0].Rank) != "b" || !issues[0].HandedOver {
		t.Fatalf("first filtered issue = %#v, want LEGION-3 with Dispatch rank b, handed over (its labels carried Legion)", issues[0])
	}
	if issues[1].Key != "LEGION-2" || fmt.Sprint(issues[1].Rank) != "c" || issues[1].Parent == nil || *issues[1].Parent != "LEGION-1" || issues[1].HandedOver {
		t.Fatalf("second filtered issue = %#v, want LEGION-2 with Dispatch rank c under LEGION-1, not handed over (no labels)", issues[1])
	}
	for i, want := range [][]string{{"frontend", "Legion"}, {}} {
		if !reflect.DeepEqual(issues[i].Labels, want) {
			t.Fatalf("labels of %s = %#v, want %#v as the listing answered them", issues[i].Key, issues[i].Labels, want)
		}
	}
}

func TestListChildrenAsksForTheParentInEveryProject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues" {
			t.Fatalf("request = %s %s, want GET /api/v2/issues", r.Method, r.URL.Path)
		}
		if got := r.URL.Query(); got.Get("parent") != "LEGION-1" || got.Has("project") {
			t.Fatalf("query = %q, want parent LEGION-1 and no project", r.URL.RawQuery)
		}
		assertBearer(t, r)
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"key": "LEGION-2", "title": "Own child", "status": "todo", "rank": "a", "parent": "LEGION-1", "labels": []string{"legion"}},
			{"key": "OTHR-5", "title": "Child of another project", "status": "in_progress", "rank": "b", "parent": "LEGION-1", "last_seq": 7},
		}))
	}))
	defer server.Close()

	children, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ListChildren(context.Background(), "LEGION-1")
	if err != nil {
		t.Fatalf("list children: %v", err)
	}
	if len(children) != 2 || children[0].Key != "LEGION-2" || !children[0].HandedOver || children[1].Key != "OTHR-5" ||
		children[1].Status != "in_progress" || children[1].Parent == nil || *children[1].Parent != "LEGION-1" || children[1].LastSeq != 7 {
		t.Fatalf("children = %#v, want LEGION-2 handed over and OTHR-5 in_progress under LEGION-1 at 7, in Dispatch's order", children)
	}
}

func TestParkedLabelledReadsTheListingOfParkedLabelledIssues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues" {
			t.Fatalf("request = %s %s, want GET /api/v2/issues", r.Method, r.URL.Path)
		}
		query := r.URL.Query()
		if got := query.Get("project"); got != "LEGION" {
			t.Fatalf("project query = %q, want LEGION", got)
		}
		if got := query["label"]; !reflect.DeepEqual(got, []string{LegionLabel}) {
			t.Fatalf("label query = %q, want [%s]", got, LegionLabel)
		}
		if got := query["status"]; !reflect.DeepEqual(got, []string{"backlog", "icebox"}) {
			t.Fatalf("status query = %q, want [backlog icebox]", got)
		}
		assertBearer(t, r)
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"key": "LEGION-4", "title": "Parked root", "status": "icebox", "rank": "a", "labels": []string{"Legion"}, "primary_artifact_id": "artifact-4", "last_seq": 12},
			{"key": "LEGION-5", "title": "Parked child", "status": "backlog", "rank": "b", "parent": "LEGION-4", "labels": []string{"legion"}, "primary_artifact_id": ""},
			{"key": "LEGION-6", "title": "Parked issue whose label went while the pages were read", "status": "backlog", "rank": "c", "labels": []string{"other"}, "primary_artifact_id": ""},
		}))
	}))
	defer server.Close()

	issues, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ParkedLabelled(context.Background(), "LEGION")
	if err != nil {
		t.Fatalf("read the parked labelled issues: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("parked labelled issues = %#v, want the two listed rows that hold the label", issues)
	}
	root, child := issues[0].Issue(), issues[1].Issue()
	if root.Key != "LEGION-4" || root.Status != "icebox" || root.Parent != nil || !root.HandedOver || root.PrimaryArtifactID != "artifact-4" || root.LastSeq != 12 {
		t.Fatalf("first issue = %#v, want LEGION-4 in icebox with no parent, handed over, its spec artifact-4, at sequence 12", root)
	}
	if child.Key != "LEGION-5" || child.Status != "backlog" || child.Parent == nil || *child.Parent != "LEGION-4" || !child.HandedOver || child.PrimaryArtifactID != "" {
		t.Fatalf("second issue = %#v, want LEGION-5 in backlog under LEGION-4, handed over, with no spec", child)
	}
}

func TestASummaryAsAnIssueKeepsItsLabelsAndCreationTime(t *testing.T) {
	parent := "LEGION-1"
	created := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	summary := IssueSummary{Key: "LEGION-2", CreatedAt: created, Title: "child", Status: "todo", Parent: &parent, Rank: "b", Labels: []string{"frontend", "Legion"},
		HandedOver: true, PrimaryArtifactID: "artifact-2", LastSeq: 7, ResolvedRepo: "acme/widgets", BlockedBy: []string{"LEGION-3"}, ClaimedBy: "session:architect"}
	want := Issue{Key: "LEGION-2", CreatedAt: created, Title: "child", Status: "todo", Parent: &parent, Rank: "b", Labels: []string{"frontend", "Legion"},
		HandedOver: true, PrimaryArtifactID: "artifact-2", LastSeq: 7, ResolvedRepo: "acme/widgets", BlockedBy: []string{"LEGION-3"}, Claim: &Claim{Kind: "session", ID: "architect"}}
	if got := summary.Issue(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the summary as an Issue = %#v, want %#v", got, want)
	}
}

func TestIssueRowReturnsWorkflowFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/LEGION-8" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/LEGION-8?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		assertBearer(t, r)
		writeJSON(t, w, map[string]any{
			"key":                      "LEGION-8",
			"project":                  "LEGION",
			"title":                    "Ship Dispatch client",
			"status":                   "in_progress",
			"rank":                     "opaque-rank",
			"labels":                   []string{"repo:x", "LEGION"},
			"parent":                   "LEGION-1",
			"primary_artifact_id":      "artifact-8",
			"verification_artifact_id": "artifact-9",
			"plan_artifact_id":         "artifact-10",
			"last_seq":                 47,
		})
	}))
	defer server.Close()

	issue, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "LEGION-8")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if issue.Key != "LEGION-8" || issue.Project != "LEGION" || issue.Title != "Ship Dispatch client" || issue.Status != "in_progress" || issue.PrimaryArtifactID != "artifact-8" || issue.LastSeq != 47 ||
		issue.VerificationArtifactID != "artifact-9" ||
		issue.Rank != "opaque-rank" || !issue.HandedOver || len(issue.Labels) != 2 || issue.Labels[0] != "repo:x" || issue.Labels[1] != "LEGION" {
		t.Fatalf("issue = %#v, want workflow fields from Dispatch", issue)
	}
	if issue.Parent == nil || *issue.Parent != "LEGION-1" {
		t.Fatalf("issue parent = %v, want LEGION-1", issue.Parent)
	}
}

// A fold and a parent's reasoned cancellation both close an issue as cancelled. The receipt tells
// them apart by the request its close names: a fold names none (close_request_id null), and a
// reasoned cancellation names its close request, so only the fold is read as one.
func TestFoldCloseSequenceUsesTheCommittedCloseReceipt(t *testing.T) {
	const request = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	for _, tc := range []struct {
		name string
		wire map[string]any
		seq  int64
		bad  bool
	}{
		{"fold", map[string]any{"state": "closed", "revision": 4, "disposition": "cancelled", "close_sequence": 3, "close_request_id": nil}, 3, false},
		{"reasoned cancellation", map[string]any{"state": "closed", "revision": 4, "disposition": "cancelled", "close_sequence": 3, "close_request_id": request}, 0, false},
		{"cancelled without the close's request", map[string]any{"state": "closed", "revision": 4, "disposition": "cancelled", "close_sequence": 3}, 0, false},
		{"ordinary", map[string]any{"state": "closed", "revision": 4, "disposition": "ordinary", "close_request_id": nil}, 0, false},
		{"verified", map[string]any{"state": "closed", "revision": 4, "disposition": "verified", "close_request_id": request}, 0, false},
		{"reopened", map[string]any{"state": "open", "revision": 4, "disposition": nil, "close_request_id": nil}, 0, false},
		{"future sequence", map[string]any{"state": "closed", "revision": 4, "disposition": "cancelled", "close_sequence": 5, "close_request_id": nil}, 0, true},
		{"fold without a sequence", map[string]any{"state": "closed", "revision": 4, "disposition": "cancelled", "close_request_id": nil}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/LEGION-8/close" {
					t.Errorf("request = %s %s, want GET /api/v2/issues/LEGION-8/close", r.Method, r.URL.Path)
				}
				writeJSON(t, w, tc.wire)
			}))
			defer server.Close()
			seq, revision, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).
				FoldCloseSequence(t.Context(), "LEGION-8")
			if tc.bad {
				if err == nil {
					t.Fatalf("accepted the fold receipt %v, whose sequence is not in 1 to its revision", tc.wire)
				}
				return
			}
			if err != nil || seq != tc.seq || revision != 4 {
				t.Fatalf("fold sequence %d, revision %d, error %v, want %d, 4, nil", seq, revision, err, tc.seq)
			}
		})
	}
}

type madeRead struct {
	method, path, query string
}

type issueRowAnswer struct {
	status      int
	contentType string
	body        string
	held        bool
}

func issueRowFixture(t *testing.T, status int, name string) issueRowAnswer {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "issue-row", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	contentType := "application/json"
	if strings.HasSuffix(name, "-problem.json") {
		contentType = "application/problem+json"
	}
	return issueRowAnswer{status: status, contentType: contentType, body: string(body)}
}

func TestIssueRowReadsTheRowWithOneRequest(t *testing.T) {
	row := madeRead{http.MethodGet, "/api/v2/issues/ACME-1", "exclude=artifacts"}
	refused := func(status int, code string) func(error) bool {
		return func(err error) bool {
			var refusal *Error
			return errors.As(err, &refusal) && refusal.Status == status && refusal.Code == code
		}
	}
	parent := "ACME-2"
	level := 2
	acme1 := Issue{
		Key: "ACME-1", Project: "ACME", Title: "The issue the row read reads", Status: "triage", Parent: &parent, Rank: "U",
		CreatedAt: time.Date(2026, 12, 1, 6, 49, 36, 460341000, time.UTC),
		Labels:    []string{"backend"}, PrimaryArtifactID: "f0160abb-0a50-477b-9061-c1854b55f653",
		VerificationArtifactID: "b137fdfe-0d4b-49d8-aaf3-7a16bce8ae89", LastSeq: 7,
		Resolved: &ResolvedPriority{Priority: &level, From: "ACME-2"}, ResolvedRepo: "acme/widgets",
		BlockedBy: []string{"ACME-3"}, Claim: &Claim{Kind: "user", ID: "alice"}, Links: []IssueLink{}, LinksKnown: true,
	}
	rowBody := issueRowFixture(t, http.StatusOK, "row.json")
	issueNotFound := issueRowFixture(t, http.StatusNotFound, "issue-not-found.json")
	issueNotFoundProblem := issueRowFixture(t, http.StatusNotFound, "issue-not-found-problem.json")
	noRouteV2Problem := issueRowFixture(t, http.StatusNotFound, "no-route-v2-problem.json")
	for _, tc := range []struct {
		name     string
		answer   issueRowAnswer
		want     Issue
		fails    func(error) bool
		missing  bool
		deadline time.Duration
	}{
		{name: "an issue", answer: rowBody, want: acme1},
		{name: "an issue that does not exist", answer: issueNotFound, fails: refused(http.StatusNotFound, IssueNotFound), missing: true},
		{name: "an issue that does not exist, answered as an RFC 9457 problem", answer: issueNotFoundProblem,
			fails: refused(http.StatusNotFound, IssueNotFound), missing: true},
		{name: "a router with no such route", answer: noRouteV2Problem, fails: refused(http.StatusNotFound, "NO_ROUTE"), missing: true},
		{name: "a codeless 404 from a proxy",
			answer: issueRowAnswer{status: http.StatusNotFound, contentType: "text/plain; charset=utf-8", body: "404 page not found\n"},
			fails:  refused(http.StatusNotFound, ""), missing: true},
		{name: "a credential the read refuses",
			answer: issueRowAnswer{status: http.StatusForbidden, contentType: "application/json",
				body: `{"code":"OAUTH_SCOPE_REQUIRED","error":"this read needs a scope the credential does not hold"}`},
			fails: refused(http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")},
		{name: "an outage", answer: issueRowAnswer{status: http.StatusServiceUnavailable, contentType: "application/json", body: `{"error":"maintenance"}`},
			fails: refused(http.StatusServiceUnavailable, "")},
		{name: "a rate limit",
			answer: issueRowAnswer{status: http.StatusTooManyRequests, contentType: "application/json", body: `{"code":"RATE_LIMITED","error":"too many requests"}`},
			fails:  refused(http.StatusTooManyRequests, "RATE_LIMITED")},
		{name: "a read that outlives its context", answer: issueRowAnswer{held: true},
			fails: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }, deadline: 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var made []madeRead
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				made = append(made, madeRead{r.Method, r.URL.Path, r.URL.RawQuery})
				mu.Unlock()
				if tc.answer.held {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", tc.answer.contentType)
				w.WriteHeader(tc.answer.status)
				_, _ = io.WriteString(w, tc.answer.body)
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

			ctx := context.Background()
			if tc.deadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}
			got, err := client.IssueRow(ctx, "ACME-1")
			switch {
			case tc.fails == nil && err != nil:
				t.Errorf("IssueRow = %v, want ACME-1 read", err)
			case tc.fails != nil && (err == nil || !tc.fails(err)):
				t.Errorf("IssueRow = %#v, want the row's error", err)
			}
			if Missing(err) != tc.missing {
				t.Errorf("Missing(%v) = %t, want %t", err, Missing(err), tc.missing)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("IssueRow read %#v, want %#v", got, tc.want)
			}
			mu.Lock()
			requests := slices.Clone(made)
			mu.Unlock()
			if !slices.Equal(requests, []madeRead{row}) {
				t.Errorf("requests = %q, want %q", requests, row)
			}
		})
	}
}

func TestTheRoutersNoRouteAnswerReadsTheSameInEitherForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file    string
		code    string
		message string
		noRoute bool
	}{
		{file: "no-route-v2.json", code: "NO_ROUTE",
			message: "no route for GET /api/v2/issues/ACME-1/row", noRoute: true},
		{file: "no-route-v2-problem.json", code: "NO_ROUTE",
			message: "no route for GET /api/v2/issues/ACME-1/row", noRoute: true},
		{file: "issue-not-found.json", code: "ISSUE_NOT_FOUND", message: "no issue ACME-1"},
		{file: "issue-not-found-problem.json", code: "ISSUE_NOT_FOUND", message: "no issue ACME-1"},
		{file: "not-found-v1.json", code: "NOT_FOUND", message: "not found"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			answer := issueRowFixture(t, http.StatusNotFound, tc.file)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", answer.contentType)
				w.WriteHeader(answer.status)
				_, _ = io.WriteString(w, answer.body)
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

			_, err := client.WorkflowSnapshot(t.Context(), "ACME-1")
			var refusal *Error
			if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound ||
				refusal.Code != tc.code || refusal.Message != tc.message {
				t.Fatalf("the workflow read answered %s = %v, want 404 %s: %s", tc.file, err, tc.code, tc.message)
			}
			if got := NoRouteAtV2(err); got != tc.noRoute {
				t.Fatalf("NoRouteAtV2 of the answer %s (%v) = %v, want %v", tc.file, err, got, tc.noRoute)
			}
		})
	}
}

func TestProjectReadRequiresAControllerRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{name: "no registered controller", body: `{"session":null,"status_session":null,"written_at":null,"revision":null}`, want: true},
		{name: "registered controller", body: `{"session":"ses-controller","status_session":"ses-controller","written_at":"2026-12-31T00:00:00Z","revision":7}`, want: true},
		{name: "null", body: `null`},
		{name: "empty object", body: `{}`},
		{name: "old setting for the right project", body: `{"project":"ACME","state_url":"https://daemon.example.test"}`},
		{name: "missing field", body: `{"session":null,"status_session":null,"written_at":null}`},
		{name: "invalid session", body: `{"session":42,"status_session":null,"written_at":null,"revision":null}`},
		{name: "invalid status session", body: `{"session":null,"status_session":42,"written_at":null,"revision":null}`},
		{name: "invalid timestamp", body: `{"session":null,"status_session":null,"written_at":"yesterday","revision":null}`},
		{name: "invalid revision", body: `{"session":null,"status_session":null,"written_at":null,"revision":"7"}`},
		{name: "negative revision", body: `{"session":null,"status_session":null,"written_at":null,"revision":-1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v2/projects/ACME/controller" {
					t.Errorf("project read = %s %s, want GET /api/v2/projects/ACME/controller", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
			if err := client.CheckProjectRead(t.Context(), "ACME"); (err == nil) != tc.want {
				t.Errorf("CheckProjectRead = %v, want visibility %t for %s", err, tc.want, tc.body)
			}
		})
	}
}

func TestTheProjectReadKeepsTheCodeAndTheTextOfAProblem(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v2/projects/ACME/controller" {
			t.Errorf("project read = %s %s, want GET /api/v2/projects/ACME/controller", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_not_found",`+
			`"title":"Not Found","status":404,"detail":"project not found","code":"PROJECT_NOT_FOUND","error":"project not found"}`)
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	err := client.CheckProjectRead(t.Context(), "ACME")
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound ||
		refusal.Code != ProjectNotFound || refusal.Message != "project not found" {
		t.Fatalf("the read of a project answered as a problem = %v, want 404 %s: project not found", err, ProjectNotFound)
	}
}

// A report in the workflow snapshot names the time Dispatch received it only from a Dispatch that
// sends received_at: the snapshot of an older Dispatch has no such key, and the daemon reads the time
// as absent, never as a zero time. A receipt without the time, such as the daemon builds for an
// import, encodes no received_at key, so a Dispatch that predates the key reads no new field.
func TestAReportsReceiptTimeIsAbsentInTheSnapshotOfAnOlderDispatch(t *testing.T) {
	t.Parallel()
	received := time.Date(2026, 12, 31, 23, 50, 1, 123456000, time.UTC)
	const older = `{"id":"7f1c1d52-5a0e-4f4e-9d41-0b6e2d1c3a10","issue":"ACME-1","run":"2b0c6f0e-8f57-4a39-a3b1-5c4c0e9d7f21",` +
		`"launch":1,"session":"session-tester","status":"accepted","summary":"Test recorded","body":"{}","commit":"abc1234"}`
	for _, tc := range []struct {
		name   string
		report string
		want   *time.Time
	}{
		{name: "an older Dispatch", report: older},
		{name: "a Dispatch that sends received_at", report: strings.TrimSuffix(older, "}") +
			`,"received_at":"` + received.Format(time.RFC3339Nano) + `"}`, want: &received},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1/workflow" {
					t.Errorf("the daemon called %s %s, want GET /api/v2/issues/ACME-1/workflow", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				writeJSON(t, w, json.RawMessage(`{"issue":"ACME-1","project":"ACME","revision":3,"open":true,`+
					`"attempts":[{"id":"2b0c6f0e-8f57-4a39-a3b1-5c4c0e9d7f21","task":"test","current":true,"report":`+tc.report+`}]}`))
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

			snapshot, err := client.WorkflowSnapshot(t.Context(), "ACME-1")
			if err != nil {
				t.Fatalf("the daemon reads the workflow snapshot: %v", err)
			}
			if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].Report == nil || snapshot.Attempts[0].Report.ID != "7f1c1d52-5a0e-4f4e-9d41-0b6e2d1c3a10" {
				t.Fatalf("the daemon reads the attempts %+v, want the one attempt with its report", snapshot.Attempts)
			}
			got := snapshot.Attempts[0].Report.ReceivedAt
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("the daemon reads received_at %s from a report with none, want it absent", got.Format(time.RFC3339Nano))
			case tc.want != nil && (got == nil || !got.Equal(*tc.want)):
				t.Fatalf("the daemon reads received_at %v, want %s", got, tc.want.Format(time.RFC3339Nano))
			}
		})
	}

	encoded := mustJSON(t, report.Receipt{ID: "7f1c1d52-5a0e-4f4e-9d41-0b6e2d1c3a10", Issue: "ACME-1", Status: report.Accepted})
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(encoded), &keys); err != nil {
		t.Fatal(err)
	}
	if value, present := keys["received_at"]; present {
		t.Fatalf("a receipt without its receipt time encodes received_at %s, want no such key: %s", value, encoded)
	}
}

func TestTheClientNamesItself(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options []Option
		want    string
	}{
		{name: "a release", options: []Option{Release("v4.2.0")}, want: "legion-daemon/v4.2.0"},
		{name: "a commit", options: []Option{Release("0123456789abcdef0123456789abcdef01234567")}, want: "legion-daemon/0123456789abcdef0123456789abcdef01234567"},
		{name: "an empty release", options: []Option{Release("")}, want: "legion-daemon/(devel)"},
		{name: "no release option", want: "legion-daemon/(devel)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent = append(sent, r.Method+" "+r.URL.Path+" "+r.UserAgent())
				if r.Method == http.MethodPost {
					writeJSON(t, w, map[string]string{"id": "message-5"})
					return
				}
				writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{}))
			}))
			defer server.Close()

			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil), tc.options...)
			if _, err := client.ListIssues(context.Background(), "LEGION", nil); err != nil {
				t.Fatalf("list issues: %v", err)
			}
			if err := client.PostComment(context.Background(), "LEGION-5", "Pull request checks are blocked.", ""); err != nil {
				t.Fatalf("post comment: %v", err)
			}
			want := []string{"GET /api/v2/issues " + tc.want, "POST /api/v2/issues/LEGION-5/comments " + tc.want}
			if !slices.Equal(sent, want) {
				t.Fatalf("requests = %q, want %q", sent, want)
			}
		})
	}
}

func TestEveryRequestStatesTheContractItsClientWasMadeWith(t *testing.T) {
	const contract = 20261221072851
	var sent []string
	answers := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.EscapedPath()
		sent = append(sent, route+" "+r.Header.Get(DaemonContractHeader))
		answer, ok := answers[route]
		if !ok {
			answer = "{}"
		}
		if key := r.Header.Get(IdempotencyKeyHeader); key != "" {
			w.Header().Set(IdempotencyKeyHeader, key)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	client := New(server.URL, contract, BearerTransport(dispatchToken, nil))
	ctx := context.Background()

	answers["GET /api/v2/issues"] = `{"items":[],"total":0,"limit":250,"offset":0}`
	if _, err := client.ListIssues(ctx, "LEGION", nil); err != nil {
		t.Fatalf("list issues: %v", err)
	}
	answers["GET /api/v2/issues/ACME-1/events"] = string(dispatchtest.RawPage([]byte("[]")))
	if _, found, err := client.IssueEvent(ctx, "ACME-1", 4); err != nil || found {
		t.Fatalf("IssueEvent(ACME-1, 4) = %t, %v; want a miss", found, err)
	}
	want := []string{"GET /api/v2/issues", "GET /api/v2/issues/ACME-1/events"}
	for _, write := range clientWrites() {
		answers[write.route] = cmp.Or(write.answer, "{}")
		if err := write.call(ctx, client); err != nil {
			t.Fatalf("%s: %v", write.method, err)
		}
		want = append(want, write.route)
	}
	for i := range want {
		want[i] += " " + strconv.Itoa(contract)
	}
	if !slices.Equal(sent, want) {
		t.Fatalf("requests = %q, want %q", sent, want)
	}
}

func TestListAndDetailCarryTheResolvedRepository(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/issues":
			writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
				{"key": "LEGION-1", "status": "todo", "rank": "a", "repo": nil, "resolved_repo": "acme/widgets"},
				{"key": "LEGION-2", "status": "todo", "rank": "b", "repo": nil, "resolved_repo": nil},
			}))
		case r.URL.Path == "/api/v2/issues/LEGION-3" && r.URL.RawQuery == "exclude=artifacts":
			writeJSON(t, w, map[string]any{"key": "LEGION-3", "status": "todo", "rank": "c", "repo": "acme/gadgets", "resolved_repo": "acme/gadgets"})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	issues, err := client.ListIssues(context.Background(), "LEGION", nil)
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	if len(issues) != 2 || issues[0].ResolvedRepo != "acme/widgets" || issues[1].ResolvedRepo != "" {
		t.Fatalf("listed issues = %#v, want LEGION-1 resolved to acme/widgets and LEGION-2 to none", issues)
	}
	issue, err := client.IssueRow(context.Background(), "LEGION-3")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if issue.ResolvedRepo != "acme/gadgets" {
		t.Fatalf("issue = %#v, want it resolved to acme/gadgets", issue)
	}
}

func TestWebhookAppInstalledReadsDispatchsAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path {
		case "/api/internal/repositories/acme/widgets":
			writeJSON(t, w, map[string]bool{"installed": true})
		case "/api/internal/repositories/acme/gadgets":
			writeJSON(t, w, map[string]bool{"installed": false})
		default:
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "not found"})
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	for repo, want := range map[string]bool{"acme/widgets": true, "acme/gadgets": false} {
		installed, err := client.WebhookAppInstalled(context.Background(), repo)
		if err != nil || installed != want {
			t.Fatalf("WebhookAppInstalled(%s) = %v, %v; want %v", repo, installed, err, want)
		}
	}
	if _, err := client.WebhookAppInstalled(context.Background(), "acme/older"); !Missing(err) {
		t.Fatalf("WebhookAppInstalled on a Dispatch without the route = %v, want a 404 Missing reports", err)
	}
}

func TestProjectDefaultRepoReadsDispatchsProjectList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects" {
			t.Errorf("request = %s %s, want GET /api/v2/projects", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"key": "ACME", "name": "Acme", "default_repository": "acme/widgets", "open_asks": 0, "gated_steps": nil, "proven_sessions": false},
			{"key": "BARE", "name": "Bare", "open_asks": 2, "gated_steps": []string{"spec"}, "proven_sessions": true},
		}))
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	for project, want := range map[string]string{"ACME": "acme/widgets", "BARE": ""} {
		if repo, err := client.ProjectDefaultRepo(context.Background(), project); err != nil || repo != want {
			t.Fatalf("ProjectDefaultRepo(%s) = %q, %v; want %q", project, repo, err, want)
		}
	}
	if _, err := client.ProjectDefaultRepo(context.Background(), "GONE"); err == nil || !strings.Contains(err.Error(), "GONE") {
		t.Fatalf("ProjectDefaultRepo of a project Dispatch does not list = %v, want an error naming it", err)
	}
}

func TestHandOverWritesTheStatusAndTheLabelsInOnePatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v2/issues/LEGION-4" {
			t.Fatalf("request = %s %s, want PATCH /api/v2/issues/LEGION-4", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		var body struct {
			Status           string   `json:"status"`
			LabelsAdd        []string `json:"labels_add"`
			ExpectedSequence int64    `json:"expected_sequence"`
			Actor            struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		}
		decodeJSON(t, r, &body)
		if body.Status != "todo" || len(body.LabelsAdd) != 1 || body.LabelsAdd[0] != LegionLabel || body.ExpectedSequence != 7 ||
			body.Actor.Kind != "session" || body.Actor.ID != "legion-daemon:LEGION" {
			t.Fatalf("hand-over request = %#v, want todo with additive legion at sequence 7 from legion-daemon:LEGION", body)
		}
		writeJSON(t, w, map[string]string{"status": "todo"})
	}))
	defer server.Close()

	if err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).HandOver(context.Background(), Issue{Key: "LEGION-4", Status: "in_progress", Labels: []string{"repo:x"}, LastSeq: 7}, "todo"); err != nil {
		t.Fatalf("hand over: %v", err)
	}
}

func TestHandOverOfALabelledIssueWritesTheStatusAtItsSequence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		decodeJSON(t, r, &body)
		_, labelsAdd := body["labels_add"]
		if string(body["status"]) != `"todo"` || string(body["expected_sequence"]) != "9" || labelsAdd {
			t.Fatalf("hand-over request of a labelled issue = %v, want status todo at expected_sequence 9 and no labels_add", body)
		}
		writeJSON(t, w, map[string]string{"status": "todo"})
	}))
	defer server.Close()

	if err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).HandOver(context.Background(), Issue{Key: "LEGION-4", Status: "testing", Labels: []string{"Legion"}, HandedOver: true, LastSeq: 9}, "todo"); err != nil {
		t.Fatalf("hand over: %v", err)
	}
}

func TestSetStatusAtSendsDaemonActorAndAnswersTheWrittenIssue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v2/issues/LEGION-4" {
			t.Fatalf("request = %s %s, want PATCH /api/v2/issues/LEGION-4", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		var body struct {
			Status           string `json:"status"`
			ExpectedSequence int64  `json:"expected_sequence"`
			Actor            struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		}
		decodeJSON(t, r, &body)
		if body.Status != "in_progress" || body.ExpectedSequence != 11 || body.Actor.Kind != "session" || body.Actor.ID != "legion-daemon:LEGION" {
			t.Fatalf("status request = %#v, want testing at expected_sequence 11 from legion-daemon:LEGION", body)
		}
		writeJSON(t, w, map[string]any{
			"key": "LEGION-4", "title": "Widget", "status": "in_progress", "parent": "LEGION-1", "rank": "B", "labels": []string{"Legion"},
			"last_seq": 12, "resolved_repo": "acme/widgets", "blocked_by": []string{"LEGION-2"}, "claim": nil,
			"advice": map[string]any{"suggestions": []any{}},
		})
	}))
	defer server.Close()

	written, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).SetStatusAt(context.Background(), Issue{Key: "LEGION-4", Status: "todo", LastSeq: 11}, "in_progress")
	if err != nil {
		t.Fatalf("set status: %v", err)
	}
	if written.Key != "LEGION-4" || written.Status != "in_progress" || written.LastSeq != 12 || written.Parent == nil || *written.Parent != "LEGION-1" ||
		!written.HandedOver || written.ResolvedRepo != "acme/widgets" || len(written.BlockedBy) != 1 || written.Claim != nil || written.ClaimUnread {
		t.Fatalf("written issue = %#v, want LEGION-4 as the PATCH answered it, at sequence 12", written)
	}
}

func TestAnIssuesAnswerSaysWhatTheIssueNeedsUnderEitherName(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   []string
	}{
		{`{"needs":["ACME-2"]}`, []string{"ACME-2"}},
		{`{"needs":["ACME-2"],"blocked_by":["ACME-2"]}`, []string{"ACME-2"}},
		{`{"needs":[],"blocked_by":["ACME-3"]}`, []string{}},
		{`{"blocked_by":["ACME-3"]}`, []string{"ACME-3"}},
		{`{"blocked_by":[]}`, []string{}},
		{`{}`, nil},
	} {
		var row issueSummaryResponse
		var issue issueResponse
		var tree TreeIssue
		for _, into := range []any{&row, &issue, &tree} {
			if err := json.Unmarshal([]byte(tc.answer), into); err != nil {
				t.Fatalf("read %s: %v", tc.answer, err)
			}
		}
		for reader, got := range map[string][]string{"a list's row": row.summary().BlockedBy, "an issue": issue.issue().BlockedBy, "a tree's issue": tree.NeededIssues()} {
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s read from %s needs %#v, want %#v", reader, tc.answer, got, tc.want)
			}
		}
	}
}

func TestReleaseClaimDeletesTheClaimUnderTheDaemonSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.EscapedPath() != "/api/v2/issues/LEGION-4/claim" {
			t.Fatalf("request = %s %s, want DELETE /api/v2/issues/LEGION-4/claim", r.Method, r.URL.EscapedPath())
		}
		assertBearer(t, r)
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json so Dispatch's route decodes the body", got)
		}
		var body map[string]json.RawMessage
		decodeJSON(t, r, &body)
		if _, status := body["status"]; status {
			t.Fatalf("release request = %v, want the actor alone", body)
		}
		var sender struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(body["actor"], &sender); err != nil {
			t.Fatalf("decode release actor from %v: %v", body, err)
		}
		if sender.Kind != "session" || sender.ID != "legion-daemon:LEGION" {
			t.Fatalf("release actor = %#v, want the session legion-daemon:LEGION", sender)
		}
		writeJSON(t, w, map[string]any{"key": "LEGION-4", "claim": nil})
	}))
	defer server.Close()

	if err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ReleaseClaim(context.Background(), "LEGION-4"); err != nil {
		t.Fatalf("release claim: %v", err)
	}

	claimed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(t, w, http.StatusConflict, map[string]string{"code": "ISSUE_CLAIMED", "error": "issue is claimed by another session"})
	}))
	defer claimed.Close()

	err := New(claimed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ReleaseClaim(context.Background(), "LEGION-4")
	var dispatchErr *Error
	if !errors.As(err, &dispatchErr) {
		t.Fatalf("release claim error = %T %v, want *dispatch.Error", err, err)
	}
	if dispatchErr.Status != http.StatusConflict || dispatchErr.Code != "ISSUE_CLAIMED" {
		t.Fatalf("Dispatch error = %#v, want 409 ISSUE_CLAIMED", dispatchErr)
	}
}

func TestGatedStepsPublishSendsTheListUnderTheDaemonSession(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []string
		want  []string
	}{
		{name: "two steps", steps: []string{"criteria", "spec"}, want: []string{"criteria", "spec"}},
		{name: "a deployment that gates nothing", steps: nil, want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/api/v2/projects/LEGION" {
					t.Fatalf("request = %s %s, want PATCH /api/v2/projects/LEGION", r.Method, r.URL.Path)
				}
				assertBearer(t, r)
				var body map[string]json.RawMessage
				decodeJSON(t, r, &body)
				raw, named := body["gated_steps"]
				if !named {
					t.Fatalf("publish = %s, want a gated_steps list Dispatch will not refuse", mustJSON(t, body))
				}
				var steps []string
				if err := json.Unmarshal(raw, &steps); err != nil {
					t.Fatalf("decode steps: %v", err)
				}
				if steps == nil || !reflect.DeepEqual(steps, tc.want) {
					t.Fatalf("steps = %#v, want %#v", steps, tc.want)
				}
				var actor struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				}
				if err := json.Unmarshal(body["actor"], &actor); err != nil {
					t.Fatalf("decode actor: %v", err)
				}
				if actor.Kind != "session" || actor.ID != "legion-daemon:LEGION" {
					t.Fatalf("publish actor = %#v, want the legion daemon session", actor)
				}
				writeJSON(t, w, map[string]any{"key": "LEGION", "gated_steps": tc.want})
			}))
			defer server.Close()

			if err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PutGatedSteps(context.Background(), "LEGION", tc.steps); err != nil {
				t.Fatalf("publish the gated steps: %v", err)
			}
		})
	}
}

func TestPostCommentWithoutAKeySendsTheBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-5/comments" {
			t.Fatalf("request = %s %s, want POST /api/v2/issues/LEGION-5/comments", r.Method, r.URL.Path)
		}
		if got := r.Header.Get(IdempotencyKeyHeader); got != "" {
			t.Fatalf("idempotency key = %q, want no header for an unkeyed post", got)
		}
		assertBearer(t, r)
		var body map[string]json.RawMessage
		decodeJSON(t, r, &body)
		var comment string
		if err := json.Unmarshal(body["body"], &comment); err != nil {
			t.Fatalf("decode comment body: %v", err)
		}
		if comment != "Pull request checks are blocked." {
			t.Fatalf("comment body = %q, want Dispatch notice", comment)
		}
		if _, ok := body["idempotency_key"]; ok {
			t.Fatalf("comment request = %s, want no idempotency_key body field", mustJSON(t, body))
		}
		var actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(body["actor"], &actor); err != nil {
			t.Fatalf("decode actor: %v", err)
		}
		if actor.Kind != "session" || actor.ID != "legion-daemon:LEGION" {
			t.Fatalf("comment actor = %#v, want legion daemon session", actor)
		}
		writeJSON(t, w, map[string]string{"id": "comment-5"})
	}))
	defer server.Close()

	if err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PostComment(context.Background(), "LEGION-5", "Pull request checks are blocked.", ""); err != nil {
		t.Fatalf("post comment: %v", err)
	}
}

func TestArtifactsReadsWhatEachArtifactIsOnTheIssueAndItsLatestVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/LEGION-5/artifacts" {
			t.Fatalf("request = %s %s, want GET /api/v2/issues/LEGION-5/artifacts", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"id": "artifact-1", "issue_key": "LEGION-5", "slug": "spec", "name": "spec", "kind": "doc", "primary": true, "latest_version": 3, "version_count": 3,
				"approval": map[string]any{"state": "approved", "latest_version": 3, "version": 3}},
			{"id": "artifact-2", "issue_key": "LEGION-5", "slug": "verification-md", "name": "verification.md", "kind": "doc", "primary": false, "role": "verification", "latest_version": 2, "version_count": 2},
			{"id": "artifact-3", "issue_key": "LEGION-5", "slug": "plan-md", "name": "plan.md", "kind": "doc", "primary": false, "role": "plan", "latest_version": nil, "version_count": 0},
			{"id": "artifact-4", "issue_key": "LEGION-5", "slug": "screenshot-png", "name": "screenshot.png", "kind": "image", "primary": false, "latest_version": 1, "version_count": 1},
		}))
	}))
	defer server.Close()

	artifacts, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).Artifacts(context.Background(), "LEGION-5")
	if err != nil {
		t.Fatalf("artifacts: %v", err)
	}
	want := []Artifact{
		{ID: "artifact-1", Slug: "spec", Kind: "doc", Primary: true, LatestVersion: 3},
		{ID: "artifact-2", Slug: "verification-md", Kind: "doc", Role: ArtifactRoleVerification, LatestVersion: 2},
		{ID: "artifact-3", Slug: "plan-md", Kind: "doc", Role: "plan"},
		{ID: "artifact-4", Slug: "screenshot-png", Kind: "image", LatestVersion: 1},
	}
	if !reflect.DeepEqual(artifacts, want) {
		t.Fatalf("artifacts = %#v, want %#v", artifacts, want)
	}
	if !artifacts[0].Document() || artifacts[3].Document() {
		t.Fatalf("Document = %t, %t; want the spec a document and the image none", artifacts[0].Document(), artifacts[3].Document())
	}
}

func TestReviewsReadsEveryReviewOfADocumentNewestFirst(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		if r.URL.Path != "/api/v2/artifacts/artifact-6/reviews" {
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "ARTIFACT_NOT_FOUND", "error": "artifact not found"})
			return
		}
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"id": "review-3", "artifact_id": "artifact-6", "version": 4, "state": "approved", "kind": "person",
				"actor": map[string]any{"kind": "user", "id": "alice"}, "reason": nil, "ask_id": "ask-approval",
				"created_at": "2026-11-13T18:00:00.123456Z", "content_sha256": "abc", "content_sha256_source": "markdown"},
			{"id": "review-2", "artifact_id": "artifact-6", "version": 3, "state": "changes_requested", "kind": "person",
				"actor": map[string]any{"kind": "user", "id": "alice"}, "reason": "name the rollback path", "ask_id": nil,
				"created_at": "2026-11-12T09:30:00Z"},
			{"id": "review-1", "artifact_id": "artifact-6", "version": 2, "state": "approved", "kind": "person",
				"actor": map[string]any{"kind": "session", "id": "ses_architect", "origin": map[string]any{"title": "architect"}}, "ask_id": nil,
				"created_at": "2026-11-11T08:00:00+02:00"},
		}))
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	reviews, err := client.Reviews(context.Background(), "artifact-6")
	if err != nil {
		t.Fatalf("reviews: %v", err)
	}
	want := []Review{
		{Version: 4, State: "approved", Actor: Actor{Kind: "user", ID: "alice"}, At: time.Date(2026, 11, 13, 18, 0, 0, 123456000, time.UTC),
			Kind: new("person")},
		{Version: 3, State: "changes_requested", Actor: Actor{Kind: "user", ID: "alice"}, At: time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC),
			Reason: "name the rollback path", Kind: new("person")},
		{Version: 2, State: "approved", Actor: Actor{Kind: "session", ID: "ses_architect"}, At: time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC),
			Kind: new("person")},
	}
	if !reflect.DeepEqual(reviews, want) {
		t.Fatalf("reviews = %#v, want %#v", reviews, want)
	}
	if _, err := client.Reviews(context.Background(), "artifact-404"); !Missing(err) {
		t.Fatalf("reviews of an unknown document = %v, want Dispatch's 404", err)
	}
}

func TestDocumentVersionReadsTheMarkdownOfOneVersion(t *testing.T) {
	const markdown = ":::requirement{#r1}\nThe requirement.\n:::\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/artifacts/artifact-6/versions/3":
			writeJSON(t, w, map[string]any{
				"markdown": markdown, "number": 3, "named": true, "summary": "Name the requirement", "authors": []any{},
				"created_at": "2026-11-13T18:00:00Z", "size": len(markdown), "sha256": "abc",
			})
		case "/api/v2/artifacts/artifact-7/versions/1":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Disposition", `attachment; filename="diagram.png"; filename*=UTF-8''diagram.png`)
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
		case "/api/v2/artifacts/artifact-8/versions/1":
			writeJSON(t, w, map[string]any{"number": 1})
		case "/api/v2/artifacts/artifact-9/versions/1":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", `attachment; filename="plan-v1.md"; filename*=UTF-8''plan-v1.md`)
			_, _ = w.Write([]byte(`{"markdown":"","number":1,"version":{"number":1},"blocks":[]}`))
		case "/api/v2/artifacts/artifact-9/versions/2":
			writeJSON(t, w, map[string]any{"markdown": "", "number": 2})
		default:
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "not found"})
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	got, err := client.DocumentVersion(context.Background(), "artifact-6", 3)
	if err != nil || got != markdown {
		t.Fatalf("document version = %q, %v; want version 3's markdown %q", got, err, markdown)
	}
	if _, err := client.DocumentVersion(context.Background(), "artifact-6", 4); !Missing(err) {
		t.Fatalf("a version the document does not have = %v, want Dispatch's 404", err)
	}
	if got, err := client.DocumentVersion(context.Background(), "artifact-7", 1); !errors.Is(err, ErrStoredFile) {
		t.Fatalf("an image's version = %q, %v; want ErrStoredFile, never a document", got, err)
	}
	if got, err := client.DocumentVersion(context.Background(), "artifact-8", 1); err == nil {
		t.Fatalf("an answer with no markdown = %q, want an error", got)
	}
	if got, err := client.DocumentVersion(context.Background(), "artifact-9", 1); !errors.Is(err, ErrStoredFile) {
		t.Fatalf("a file saved as JSON = %q, %v; want ErrStoredFile, never a document", got, err)
	}
	if got, err := client.DocumentVersion(context.Background(), "artifact-9", 2); err != nil || got != "" {
		t.Fatalf("a version that holds \"\" = %q, %v; want \"\"", got, err)
	}
}

func TestUploadArtifactSendsTheDocumentUnderTheDaemonSessionAndReadsItsSlug(t *testing.T) {
	const content = "# The full list\n\n```\nabc first commit\n```\n"
	const key = "legion-LEGION-outbox-61-document"
	answers := []func(w http.ResponseWriter){
		func(w http.ResponseWriter) {
			writeJSONStatus(t, w, http.StatusCreated, map[string]any{
				"artifact": map[string]any{"id": "artifact-3", "slug": "rescue-pod-9d3f0c7a", "name": "rescue-pod-9d3f0c7a", "kind": "doc"},
				"version":  map[string]any{"number": 1},
			})
		},
		func(w http.ResponseWriter) {
			writeJSONStatus(t, w, http.StatusCreated, map[string]any{"version": map[string]any{"number": 1}})
		},
		func(w http.ResponseWriter) {
			writeJSONStatus(t, w, http.StatusRequestEntityTooLarge, map[string]string{"code": "CAP_EXCEEDED", "error": "a markdown document is at most 1 MiB"})
		},
		func(w http.ResponseWriter) {
			writeJSONStatus(t, w, http.StatusCreated, map[string]any{"artifact": map[string]any{"slug": "rescue-pod-9d3f0c7a"}})
		},
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-5/artifacts" {
			t.Fatalf("request = %s %s, want POST /api/v2/issues/LEGION-5/artifacts", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json, the upload Dispatch reads as a markdown document", got)
		}
		if got := r.Header.Get(IdempotencyKeyHeader); got != key {
			t.Fatalf("%s = %q, want %q", IdempotencyKeyHeader, got, key)
		}
		if requests < len(answers)-1 {
			w.Header().Set(IdempotencyKeyHeader, key)
		}
		var body map[string]json.RawMessage
		decodeJSON(t, r, &body)
		fields := make([]string, 0, len(body))
		for field := range body {
			fields = append(fields, field)
		}
		slices.Sort(fields)
		if want := []string{"actor", "content", "name"}; !slices.Equal(fields, want) {
			t.Fatalf("upload fields = %v, want %v: Dispatch refuses any field it does not read", fields, want)
		}
		var name, got string
		if err := json.Unmarshal(body["name"], &name); err != nil || name != "rescue-pod-9d3f0c7a" {
			t.Fatalf("upload name = %s (%v), want rescue-pod-9d3f0c7a", body["name"], err)
		}
		if err := json.Unmarshal(body["content"], &got); err != nil || got != content {
			t.Fatalf("upload content = %s (%v), want %q", body["content"], err, content)
		}
		var actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(body["actor"], &actor); err != nil {
			t.Fatalf("decode actor: %v", err)
		}
		if actor.Kind != "session" || actor.ID != "legion-daemon:LEGION" {
			t.Fatalf("upload actor = %#v, want legion daemon session", actor)
		}
		answers[requests](w)
		requests++
	}))
	defer server.Close()

	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	slug, err := client.UploadArtifact(context.Background(), "LEGION-5", "rescue-pod-9d3f0c7a", content, key)
	if err != nil || slug != "rescue-pod-9d3f0c7a" {
		t.Fatalf("upload = %q, %v; want the slug Dispatch filed the document under", slug, err)
	}
	if slug, err := client.UploadArtifact(context.Background(), "LEGION-5", "rescue-pod-9d3f0c7a", content, key); err == nil {
		t.Fatalf("an answer with no artifact gave slug %q, want an error", slug)
	}
	_, err = client.UploadArtifact(context.Background(), "LEGION-5", "rescue-pod-9d3f0c7a", content, key)
	if refusal, permanent := PermanentRefusal(err); !permanent || refusal.Code != "CAP_EXCEEDED" {
		t.Fatalf("a refused upload = %v, want Dispatch's permanent CAP_EXCEEDED refusal", err)
	}
	if slug, err := client.UploadArtifact(context.Background(), "LEGION-5", "rescue-pod-9d3f0c7a", content, key); slug != "" || VerdictOf(err) != Unsettled {
		t.Fatalf("a 201 that names no key gave slug %q, %v; want an error that leaves the upload unsettled", slug, err)
	}
}

var approvedAtLatestBody = map[string]any{"id": "artifact-6", "issue_key": "LEGION-6", "approval": map[string]any{
	"state": "approved", "latest_version": 3, "version": 3, "at": "2026-10-23T18:00:00.123456Z", "seq": 12,
	"by": map[string]any{"kind": "user", "id": "alice"}}}

func TestApprovalReturnsCurrentDocumentApproval(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/artifacts/artifact-6":
			writeJSON(t, w, approvedAtLatestBody)
		case "/api/v2/artifacts/artifact-7":
			writeJSON(t, w, map[string]any{"id": "artifact-7", "issue_key": "LEGION-7", "approval": map[string]any{
				"state": "awaiting", "latest_version": 4, "version": 3, "at": "2026-10-23T17:00:00Z"}})
		case "/api/v2/artifacts/artifact-8":
			writeJSON(t, w, map[string]any{"id": "artifact-8", "issue_key": "LEGION-8", "approval": map[string]any{"state": "draft", "latest_version": 1}})
		default:
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	approval, err := client.Approval(context.Background(), "artifact-6")
	if err != nil {
		t.Fatalf("read approval: %v", err)
	}
	if approval.IssueKey != "LEGION-6" || approval.State != "approved" || approval.LatestVersion != 3 || approval.Version == nil || *approval.Version != 3 || approval.ApprovedLatest() != 3 ||
		!approval.At.Equal(time.Date(2026, 10, 23, 18, 0, 0, 123456000, time.UTC)) || approval.Seq != 12 ||
		approval.By != (Actor{Kind: "user", ID: "alice"}) || approval.By.Name() != "user:alice" {
		t.Fatalf("approval = %#v, want LEGION-6's document approved at version 3 by user:alice, the review at sequence 12", approval)
	}
	awaiting, err := client.Approval(context.Background(), "artifact-7")
	if err != nil {
		t.Fatalf("read awaiting approval: %v", err)
	}
	if awaiting.State != "awaiting" || awaiting.ApprovedLatest() != 0 || awaiting.By != (Actor{}) ||
		!awaiting.At.Equal(time.Date(2026, 10, 23, 17, 0, 0, 0, time.UTC)) || awaiting.Seq != 0 {
		t.Fatalf("awaiting approval = %#v, want an open request reviewed by nobody, its review's time and no sequence", awaiting)
	}
	draft, err := client.Approval(context.Background(), "artifact-8")
	if err != nil {
		t.Fatalf("read draft approval: %v", err)
	}
	if !draft.At.IsZero() || draft.Seq != 0 {
		t.Fatalf("draft approval = %#v, want no review time or sequence", draft)
	}
}

func TestApprovalNamesOnlyAnOpenRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/artifacts/artifact-7":
			writeJSON(t, w, map[string]any{"id": "artifact-7", "issue_key": "LEGION-7", "approval": map[string]any{
				"state": "awaiting", "latest_version": 4, "ask_id": "ask-approval", "waiting_on": "agent"}})
		case "/api/v2/artifacts/artifact-9":
			writeJSON(t, w, map[string]any{"id": "artifact-9", "issue_key": "LEGION-9", "approval": map[string]any{
				"state": "changes_requested", "latest_version": 4, "version": 4, "reason": "why", "ask_id": "ask-answered"}})
		default:
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	awaiting, err := client.Approval(context.Background(), "artifact-7")
	if err != nil {
		t.Fatalf("read awaiting approval: %v", err)
	}
	if awaiting.AskID != "ask-approval" || awaiting.WaitingOn != "agent" {
		t.Fatalf("awaiting approval = %#v, want the open request ask-approval waiting on the agent", awaiting)
	}
	answered, err := client.Approval(context.Background(), "artifact-9")
	if err != nil {
		t.Fatalf("read answered approval: %v", err)
	}
	if answered.AskID != "" || answered.WaitingOn != "" {
		t.Fatalf("answered approval = %#v, want no open request named", answered)
	}
}

func TestReadsCarryTheClaimHolder(t *testing.T) {
	claimed := map[string]any{"actor": map[string]any{"kind": "user", "id": "alice"}, "at": "2026-10-23T18:00:00Z"}
	actorless := map[string]any{"actor": map[string]any{"kind": "user"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch row := r.URL.RawQuery == "exclude=artifacts"; {
		case r.URL.Path == "/api/v2/issues":
			writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
				{"key": "LEGION-1", "status": "todo", "rank": "a", "claim": claimed},
				{"key": "LEGION-2", "status": "todo", "rank": "b", "claim": nil},
				{"key": "LEGION-3", "status": "todo", "rank": "c", "claim": actorless},
			}))
		case row && r.URL.Path == "/api/v2/issues/LEGION-1":
			writeJSON(t, w, map[string]any{"key": "LEGION-1", "status": "todo", "rank": "a", "claim": claimed})
		case row && r.URL.Path == "/api/v2/issues/LEGION-2":
			writeJSON(t, w, map[string]any{"key": "LEGION-2", "status": "todo", "rank": "b", "claim": nil})
		case row && r.URL.Path == "/api/v2/issues/LEGION-3":
			writeJSON(t, w, map[string]any{"key": "LEGION-3", "status": "todo", "rank": "c", "claim": actorless})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	listed, err := client.ListIssues(context.Background(), "LEGION", nil)
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	if len(listed) != 3 || listed[0].ClaimedBy != "user:alice" || listed[0].ClaimUnread || listed[1].ClaimedBy != "" || listed[1].ClaimUnread ||
		listed[2].ClaimedBy != "" || !listed[2].ClaimUnread {
		t.Fatalf("listed claims = %#v, want user:alice, then nobody, then an unread claim", listed)
	}
	held, err := client.IssueRow(context.Background(), "LEGION-1")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if got := held.Claim.Holder(); got != "user:alice" || held.ClaimUnread {
		t.Fatalf("claim = %q (unread %t), want user:alice", got, held.ClaimUnread)
	}
	unclaimed, err := client.IssueRow(context.Background(), "LEGION-2")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if unclaimed.Claim != nil || unclaimed.ClaimUnread {
		t.Fatalf("claim = %#v (unread %t), want nobody", unclaimed.Claim, unclaimed.ClaimUnread)
	}
	unread, err := client.IssueRow(context.Background(), "LEGION-3")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if unread.Claim != nil || !unread.ClaimUnread {
		t.Fatalf("claim = %#v (unread %t), want an unread claim", unread.Claim, unread.ClaimUnread)
	}
}

func TestChangesRequestedLatestNamesOnlyTheLatestVersion(t *testing.T) {
	reason := "name the rollback path"
	if version, got := (Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), Reason: &reason}).ChangesRequestedLatest(); version != 4 || got != reason {
		t.Fatalf("changes requested on the latest version = %d %q, want 4 with the reason", version, got)
	}
	if version, _ := (Approval{State: "changes_requested", LatestVersion: 5, Version: new(4)}).ChangesRequestedLatest(); version != 0 {
		t.Fatalf("changes requested on an older version = %d, want 0", version)
	}
	if version, got := (Approval{State: "changes_requested", LatestVersion: 4, Version: new(4)}).ChangesRequestedLatest(); version != 4 || got == "" {
		t.Fatalf("changes requested with no reason = %d %q, want 4 with Dispatch's default reason", version, got)
	}
}

func TestAskReadsTheStateAndWhoClosedIt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v2/asks/ask-resolved":
			writeJSON(t, w, map[string]any{"id": "ask-resolved", "kind": "approval", "state": "resolved",
				"resolution": map[string]any{"kind": "resolved", "reason": "The request is withdrawn.",
					"actor": map[string]any{"kind": "session", "id": "ses_architect", "origin": map[string]any{"title": "architect"}}, "at": "2026-11-24T18:00:00Z"}})
		case "/api/v2/asks/ask-answered":
			writeJSON(t, w, map[string]any{"id": "ask-answered", "kind": "approval", "state": "answered",
				"answer": map[string]any{"id": "b4", "user": "alice", "selected": []string{"Request changes"}, "text": "Name the rollback path.",
					"at": "2026-11-24T18:00:00Z"}})
		case "/api/v2/asks/ask-open":
			writeJSON(t, w, map[string]any{"id": "ask-open", "kind": "approval", "state": "open"})
		case "/api/v2/asks/ask-stateless":
			writeJSON(t, w, map[string]any{"id": "ask-stateless"})
		default:
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "ask not found"})
		}
	}))
	defer server.Close()

	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	resolved, err := client.Ask(context.Background(), "ask-resolved")
	if want := (Ask{State: "resolved", ClosedBy: Actor{Kind: "session", ID: "ses_architect"}}); err != nil || resolved != want {
		t.Fatalf("the resolved ask = %#v, %v; want %#v", resolved, err, want)
	}
	answered, err := client.Ask(context.Background(), "ask-answered")
	if want := (Ask{State: "answered", ClosedBy: Actor{Kind: "user", ID: "alice"}}); err != nil || answered != want {
		t.Fatalf("the answered ask = %#v, %v; want %#v", answered, err, want)
	}
	open, err := client.Ask(context.Background(), "ask-open")
	if want := (Ask{State: "open"}); err != nil || open != want {
		t.Fatalf("the open ask = %#v, %v; want %#v", open, err, want)
	}
	if stateless, err := client.Ask(context.Background(), "ask-stateless"); err == nil {
		t.Fatalf("an ask answered with no state = %#v, want an error", stateless)
	}
	if _, err := client.Ask(context.Background(), "ask-unknown"); !Missing(err) {
		t.Fatalf("an unknown ask = %v, want Dispatch's 404", err)
	}
}

func TestClientReturnsDispatchErrorForCoded4xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(t, w, http.StatusConflict, map[string]string{"code": "ISSUE_CLOSED", "error": "issue is closed"})
	}))
	defer server.Close()

	_, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).Whoami(context.Background())
	var dispatchErr *Error
	if !errors.As(err, &dispatchErr) {
		t.Fatalf("read handoff error = %T %v, want *dispatch.Error", err, err)
	}
	if dispatchErr.Status != http.StatusConflict || dispatchErr.Code != "ISSUE_CLOSED" || dispatchErr.Message != "issue is closed" {
		t.Fatalf("Dispatch error = %#v, want 409 ISSUE_CLOSED", dispatchErr)
	}
}

func TestClientReturnsDispatchErrorFor5xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(t, w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance"})
	}))
	defer server.Close()

	_, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).SetStatusAt(context.Background(), Issue{Key: "LEGION-10", Status: "todo", LastSeq: 3}, "testing")
	var dispatchErr *Error
	if !errors.As(err, &dispatchErr) {
		t.Fatalf("set status error = %T %v, want *dispatch.Error", err, err)
	}
	if dispatchErr.Status != http.StatusServiceUnavailable || dispatchErr.Code != "" || dispatchErr.Message != "maintenance" {
		t.Fatalf("Dispatch error = %#v, want 503 with no code", dispatchErr)
	}
}

func TestClientBoundsEveryCall(t *testing.T) {
	t.Parallel()
	const want = 10 * time.Second
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	var requestDeadline, sentAt time.Time
	transport := roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		requestDeadline, _ = request.Context().Deadline()
		sentAt = time.Now()
		return http.DefaultTransport.RoundTrip(request)
	})
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, transport))
	ctx, cancel := context.WithTimeout(t.Context(), want+2*time.Second)
	defer cancel()
	callerDeadline, _ := ctx.Deadline()
	began := time.Now()
	_, err := client.IssueRow(ctx, "LEGION-11")
	elapsed := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) || elapsed < want || !requestDeadline.Before(callerDeadline) ||
		requestDeadline.Before(began.Add(want)) || requestDeadline.After(sentAt.Add(want)) {
		t.Fatalf("held Dispatch call returned %v after %s (request deadline offset %s, sent at offset %s, caller deadline offset %s), want the client's own %s deadline",
			err, elapsed, requestDeadline.Sub(began), sentAt.Sub(began), callerDeadline.Sub(began), want)
	}
	select {
	case <-started:
	default:
		t.Fatal("server never received the bounded request")
	}
	t.Logf("The client's own %s deadline ended the held HTTP call after %s.", want, elapsed)
}

func TestSelectedRequestClockBoundsTheRealHTTPCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		caller bool
	}{
		{name: "client timeout"},
		{name: "earlier caller deadline", caller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			received := make(chan string, 1)
			canceled := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
				received <- request.URL.Path
				<-request.Context().Done()
				canceled <- request.Context().Err()
			}))
			defer server.Close()

			start := time.Now()
			requestClock := clocktest.New(start)
			callerClock := clocktest.New(start)
			ctx, cancel := callerClock.WithTimeout(t.Context(), time.Second)
			defer cancel()
			client := New(server.URL, dispatchtest.Contract, nil, WithRequestClock(func(method, path string) clock.Clock {
				if method == http.MethodGet && strings.HasPrefix(path, "/api/v2/issues/LEGION-11?") {
					return requestClock
				}
				return nil
			}))
			result := make(chan error, 1)
			go func() {
				_, err := client.IssueRow(ctx, "LEGION-11")
				result <- err
			}()

			if path := testwait.Receive(t, "the actual HTTP handler to receive an issue read", received); path != "/api/v2/issues/LEGION-11" {
				t.Fatalf("issue read used path %q", path)
			}
			if timers := requestClock.Armed(); len(timers) != 1 || !timers[0].Equal(start.Add(requestTimeout)) {
				t.Fatalf("request timers = %v, want the client's %v deadline", timers, requestTimeout)
			}
			if tc.caller {
				callerClock.Advance(time.Second)
			} else {
				requestClock.Advance(requestTimeout)
			}
			if err := testwait.Receive(t, "the HTTP client to return its deadline error", result); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("read issue error = %v, want context deadline exceeded", err)
			}
			if err := testwait.Receive(t, "the HTTP handler to observe the disconnect", canceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("server request error = %v, want context canceled", err)
			}
		})
	}
}

func TestTheBearerReachesNoOtherHostARedirectNames(t *testing.T) {
	var mu sync.Mutex
	presented := map[string]string{}
	answer := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented[r.Host+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		writeJSON(t, w, map[string]any{"key": path.Base(r.URL.Path), "title": "Moved", "status": "todo"})
	}
	other := httptest.NewServer(http.HandlerFunc(answer))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch row := r.URL.RawQuery == "exclude=artifacts"; {
		case row && r.URL.Path == "/api/v2/issues/LEGION-12":
			http.Redirect(w, r, "http://other.example/api/v2/issues/LEGION-12?exclude=artifacts", http.StatusTemporaryRedirect)
		case row && r.URL.Path == "/api/v2/issues/LEGION-13":
			http.Redirect(w, r, "/api/v2/issues/LEGION-14?exclude=artifacts", http.StatusTemporaryRedirect)
		default:
			answer(w, r)
		}
	}))
	defer server.Close()
	otherAddress := strings.TrimPrefix(other.URL, "http://")
	base := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "other.example:80" {
			address = otherAddress
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	defer base.CloseIdleConnections()

	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, base))
	for _, key := range []string{"LEGION-12", "LEGION-13"} {
		if _, err := client.IssueRow(context.Background(), key); err != nil {
			t.Fatalf("read %s through its redirect: %v", key, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got := presented[strings.TrimPrefix(server.URL, "http://")+"/api/v2/issues/LEGION-14"]; got != "Bearer "+dispatchToken {
		t.Fatalf("a redirect to Dispatch's own host carried Authorization %q, want the bearer", got)
	}
	if got, reached := presented["other.example/api/v2/issues/LEGION-12"]; !reached || got != "" {
		t.Fatalf("a redirect to another host was reached=%t with Authorization %q, want it reached with none", reached, got)
	}
}

func assertBearer(t *testing.T, r *http.Request) {
	t.Helper()
	if got := r.Header.Get("Authorization"); got != "Bearer "+dispatchToken {
		t.Fatalf("Authorization = %q, want Dispatch bearer", got)
	}
	if got := r.Header.Get("Accept"); got != "application/json" {
		t.Fatalf("Accept = %q, want application/json", got)
	}
}

func decodeJSON(t *testing.T, r *http.Request, into any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		t.Fatalf("decode request: %v", err)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	writeJSONStatus(t, w, http.StatusOK, body)
}

func writeJSONStatus(t *testing.T, w http.ResponseWriter, status int, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Fatalf("write response: %v", err)
	}
}

func mustJSON(t *testing.T, body any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	return string(encoded)
}

func TestNoticeBodiesSincePagesNewestFirstUntilTheOutboxWindow(t *testing.T) {
	since := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/LEGION-5/events" {
			t.Fatalf("request = %s %s, want GET /api/v2/issues/LEGION-5/events", r.Method, r.URL.Path)
		}
		assertBearer(t, r)
		requests++
		switch requests {
		case 1:
			if got := r.URL.Query(); got.Get("sort") != "-seq" || got.Get("limit") != "200" || got.Get("before") != "" {
				t.Fatalf("first query = %s, want newest-first page", r.URL.RawQuery)
			}
			events := make([]map[string]any, 200)
			for i := range events {
				events[i] = map[string]any{"seq": 202 - i, "type": "issue.updated", "created_at": "2026-09-23T01:01:00Z", "payload": map[string]string{"status": "testing"}}
			}
			events[0] = map[string]any{"seq": 202, "type": "comment.created", "created_at": "2026-09-23T01:02:00Z",
				"actor":   map[string]string{"kind": "session", "id": "legion-daemon:LEGION"},
				"payload": map[string]string{"body": "A daemon notice posted as a comment."}}
			events[1] = map[string]any{"seq": 201, "type": "message.created", "created_at": "2026-09-23T01:01:30Z",
				"actor":   map[string]string{"kind": "session", "id": "legion-daemon:OTHER"},
				"payload": map[string]string{"body": "A notice from another project daemon."}}
			events[2] = map[string]any{"seq": 200, "type": "comment.created", "created_at": "2026-09-23T01:01:20Z",
				"actor":   map[string]string{"kind": "session", "id": "legion-daemon:LEGION", "owner": "person@example.invalid"},
				"payload": map[string]string{"body": "A person named the daemon's session."}}
			writeJSON(t, w, dispatchtest.Page(nil, events))
		case 2:
			if got := r.URL.Query(); got.Get("sort") != "-seq" || got.Get("limit") != "200" || got.Get("before") != "3" {
				t.Fatalf("second query = %s, want next newest-first page", r.URL.RawQuery)
			}
			writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
				{"seq": 2, "type": "comment.created", "created_at": "2026-09-23T00:59:59Z", "payload": map[string]string{"body": "Outside the outbox window."}},
			}))
		default:
			t.Fatalf("unexpected request %d", requests)
		}
	}))
	defer server.Close()

	bodies, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).NoticeBodiesSince(context.Background(), "LEGION-5", since)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	want := []NoticeBody{
		{Event: "comment.created", Body: "A daemon notice posted as a comment.", ByWriter: true},
		{Event: "message.created", Body: "A notice from another project daemon."},
		{Event: "comment.created", Body: "A person named the daemon's session."},
	}
	if requests != 2 || !slices.Equal(bodies, want) {
		t.Fatalf("requests=%d bodies=%#v, want all three posts and only the daemon's author", requests, bodies)
	}
}

func TestNoticeBodiesSinceReadsACutBodyFromItsPost(t *testing.T) {
	since := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	comment := strings.Repeat("c", 40000) + "\n\n<!-- legion-outbox:8 -->"
	message := strings.Repeat("m", 40000) + "\n\n<!-- legion-outbox:7 -->"
	reads := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path {
		case "/api/v2/issues/LEGION-5/events":
			writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
				{"seq": 10, "type": "comment.created", "created_at": "2026-09-23T01:03:00Z",
					"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000003", "body": comment[:32000], "body_truncated": true}},
				{"seq": 9, "type": "message.created", "created_at": "2026-09-23T01:02:00Z",
					"payload": map[string]any{"id": "f1c0ffee-0000-4000-8000-000000000001", "body": message[:32000], "body_truncated": true}},
				{"seq": 8, "type": "comment.created", "created_at": "2026-09-23T01:01:00Z",
					"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000002", "body": "A short daemon notice."}},
			}))
		case "/api/v2/comments/c0ffee00-0000-4000-8000-000000000003":
			reads[r.URL.Path]++
			writeJSON(t, w, map[string]any{"id": "c0ffee00-0000-4000-8000-000000000003", "body": comment, "replies": []any{}})
		case "/api/v2/messages/f1c0ffee-0000-4000-8000-000000000001":
			reads[r.URL.Path]++
			writeJSON(t, w, map[string]any{"id": "f1c0ffee-0000-4000-8000-000000000000", "body": "The conversation's first message.",
				"replies": []map[string]any{{"id": "f1c0ffee-0000-4000-8000-000000000001", "body": message}}})
		default:
			t.Fatalf("request = %s %s, want the issue's events or a cut post", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	bodies, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).NoticeBodiesSince(context.Background(), "LEGION-5", since)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	want := []NoticeBody{
		{Event: "comment.created", Body: comment},
		{Event: "message.created", Body: message},
		{Event: "comment.created", Body: "A short daemon notice."},
	}
	if len(reads) != 2 || reads["/api/v2/comments/c0ffee00-0000-4000-8000-000000000003"] != 1 || !slices.Equal(bodies, want) {
		t.Fatalf("post reads=%v bodies=%d, want each cut body read whole from its post once and the short one from its event alone", reads, len(bodies))
	}
}

func TestNoticeBodiesSinceReadsACutMessageAsACommentOnlyWhereTheAddressEnded(t *testing.T) {
	const id = "f1c0ffee-0000-4000-8000-000000000001"
	const message, comment = "/api/v2/messages/" + id, "/api/v2/comments/" + id
	body := strings.Repeat("m", 40000) + "\n\n<!-- legion-outbox:7 -->"
	writer := map[string]any{"kind": "session", "id": "legion-daemon:LEGION", "proven": true}
	for _, tc := range []struct {
		name, code    string
		status        int
		commentStatus int
		edited        any
		asked         []string
		byWriter      bool
		refusal       int
	}{
		{name: "a message that Dispatch answers", status: http.StatusOK, asked: []string{message}, byWriter: true},
		{name: "an address that ended", status: http.StatusGone, code: "API_ROUTE_ENDED", commentStatus: http.StatusOK,
			asked: []string{message, comment}, byWriter: true},
		{name: "an address that ended, and a comment that was edited", status: http.StatusGone, code: "API_ROUTE_ENDED", commentStatus: http.StatusOK,
			edited: "2026-09-24T01:02:00Z", asked: []string{message, comment}},
		{name: "an address that ended, and a comment that Dispatch does not have", status: http.StatusGone, code: "API_ROUTE_ENDED",
			commentStatus: http.StatusNotFound, asked: []string{message, comment}, refusal: http.StatusNotFound},
		{name: "a message that Dispatch does not have", status: http.StatusNotFound, code: "MESSAGE_NOT_FOUND", asked: []string{message}, refusal: http.StatusNotFound},
		{name: "a caller that may not read it", status: http.StatusForbidden, code: "FORBIDDEN", asked: []string{message}, refusal: http.StatusForbidden},
		{name: "a Dispatch that failed", status: http.StatusInternalServerError, code: "INTERNAL", asked: []string{message}, refusal: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				if r.URL.Path == "/api/v2/issues/LEGION-5/events" {
					writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{{"seq": 9, "type": "message.created", "created_at": "2026-09-23T01:02:00Z",
						"actor": writer, "payload": map[string]any{"id": id, "body": body[:32000], "body_truncated": true}}}))
					return
				}
				asked = append(asked, r.URL.Path)
				status, code := tc.status, tc.code
				if r.URL.Path == comment {
					status, code = tc.commentStatus, "COMMENT_NOT_FOUND"
				}
				if status != http.StatusOK {
					writeJSONStatus(t, w, status, map[string]string{"code": code, "error": "refused"})
					return
				}
				writeJSON(t, w, map[string]any{"id": id, "body": body, "edited_at": tc.edited, "replies": []any{}})
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil), WritesAs("legion-daemon:LEGION"))
			bodies, err := client.NoticeBodiesSince(context.Background(), "LEGION-5", time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC))
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("addresses asked = %v, want %v", asked, tc.asked)
			}
			if tc.refusal != 0 {
				var refusal *Error
				if !errors.As(err, &refusal) || refusal.Status != tc.refusal {
					t.Fatalf("the read = %v, want Dispatch's %d", err, tc.refusal)
				}
				return
			}
			if want := []NoticeBody{{Event: "message.created", Body: body, ByWriter: tc.byWriter}}; err != nil || !slices.Equal(bodies, want) {
				t.Fatalf("the read = %d posts, %v, want the whole message with ByWriter %t", len(bodies), err, tc.byWriter)
			}
		})
	}
}

func TestNoticeBodiesSincePassesOverADeletedPostAndASuggestion(t *testing.T) {
	since := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	deleted := map[string]any{"deleted_at": "2026-09-23T01:03:00Z", "deleted_by": map[string]string{"kind": "user", "id": "alice"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.URL.Path != "/api/v2/issues/LEGION-5/events" {
			t.Fatalf("request = %s %s, want the issue's events", r.Method, r.URL.Path)
		}
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
			{"seq": 12, "type": "comment.created", "created_at": "2026-09-23T01:05:00Z",
				"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000005", "body": "A notice quoted.\n\n<!-- legion-outbox:7 -->", "suggestion": map[string]string{"replace_with": "widgets"}}},
			{"seq": 11, "type": "comment.created", "created_at": "2026-09-23T01:04:00Z",
				"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000004", "body": "", "suggestion": map[string]string{"replace_with": "widgets"}}},
			{"seq": 10, "type": "comment.created", "created_at": "2026-09-23T01:03:30Z",
				"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000003", "deleted_at": deleted["deleted_at"], "deleted_by": deleted["deleted_by"]}},
			{"seq": 9, "type": "message.deleted", "created_at": "2026-09-23T01:03:00Z",
				"payload": map[string]any{"id": "f1c0ffee-0000-4000-8000-000000000001", "deleted_at": deleted["deleted_at"], "deleted_by": deleted["deleted_by"]}},
			{"seq": 8, "type": "message.created", "created_at": "2026-09-23T01:02:00Z",
				"payload": map[string]any{"id": "f1c0ffee-0000-4000-8000-000000000001", "deleted_at": deleted["deleted_at"], "deleted_by": deleted["deleted_by"]}},
			{"seq": 7, "type": "comment.created", "created_at": "2026-09-23T01:01:00Z",
				"payload": map[string]any{"id": "c0ffee00-0000-4000-8000-000000000002", "body": "A short daemon notice."}},
		}))
	}))
	defer server.Close()

	bodies, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).NoticeBodiesSince(context.Background(), "LEGION-5", since)
	if err != nil {
		t.Fatalf("list posts beside a deleted one and a suggestion: %v", err)
	}
	if len(bodies) != 1 || bodies[0].Body != "A short daemon notice." {
		t.Fatalf("bodies = %#v, want the one notice that still stands", bodies)
	}
}

func TestNoticeBodiesSinceStillRefusesAStandingPostWithNoBody(t *testing.T) {
	for _, kind := range []string{"comment.created", "message.created"} {
		t.Run(kind, func(t *testing.T) {
			since := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{
					{"seq": 8, "type": kind, "created_at": "2026-09-23T01:02:00Z",
						"payload": map[string]any{"id": "f1c0ffee-0000-4000-8000-000000000001"}},
				}))
			}))
			defer server.Close()

			_, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).NoticeBodiesSince(context.Background(), "LEGION-5", since)
			if err == nil || !strings.Contains(err.Error(), "payload body is required") {
				t.Fatalf("err = %v, want the refusal of a %s event with no body", err, kind)
			}
		})
	}
}

func TestCarriesLegionLabelMatchesTheLabelInAnyCaseAndNothingElse(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   bool
	}{
		{labels: []string{"legion"}, want: true},
		{labels: []string{"frontend", "Legion"}, want: true},
		{labels: []string{"LEGION"}, want: true},
		{labels: nil},
		{labels: []string{"frontend"}},
		{labels: []string{"legion-smoke", "not legion"}},
	} {
		if got := CarriesLegionLabel(tc.labels); got != tc.want {
			t.Errorf("CarriesLegionLabel(%q) = %v, want %v", tc.labels, got, tc.want)
		}
	}
}

func TestEventsAfterPagesTheIssuesEventLogInOrder(t *testing.T) {
	var afters []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/issues/LEGION-1/events" || r.URL.Query().Get("limit") != "200" {
			t.Fatalf("request = %s %s", r.Method, r.URL.String())
		}
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		afters = append(afters, r.URL.Query().Get("after"))
		count := 200
		if after >= 200 {
			count = 3
		}
		page := make([]map[string]any, 0, count)
		for seq := after + 1; seq <= after+int64(count); seq++ {
			page = append(page, map[string]any{"seq": seq, "type": "comment.created", "issue_key": "LEGION-1"})
		}
		writeJSON(t, w, dispatchtest.Page(nil, page))
	}))
	defer server.Close()

	events, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).EventsAfter(context.Background(), "LEGION-1", 7)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if !reflect.DeepEqual(afters, []string{"7", "207"}) || len(events) != 203 {
		t.Fatalf("pages after %v gave %d events, want pages after 7 and 207 giving 203", afters, len(events))
	}
	var last struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal(events[len(events)-1], &last); err != nil || last.Seq != 210 {
		t.Fatalf("last event = %s (%v), want seq 210", events[len(events)-1], err)
	}

	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{{"seq": 7, "type": "comment.created"}}))
	}))
	defer stuck.Close()
	if _, err := New(stuck.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).EventsAfter(context.Background(), "LEGION-1", 7); err == nil || !strings.Contains(err.Error(), "non-ascending") {
		t.Fatalf("a page at the sequence already read = %v, want refused", err)
	}
}

type eventRange struct {
	log          []json.RawMessage
	ignoreBefore bool
	asked        []string
}

func (e *eventRange) serve(t *testing.T) *HTTPClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/api/v2/issues/LEGION-1/events" || query.Get("limit") != "200" {
			t.Errorf("request = %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		e.asked = append(e.asked, query.Get("after")+".."+query.Get("before"))
		after, _ := strconv.Atoi(query.Get("after"))
		before := len(e.log) + 1
		if query.Has("before") && !e.ignoreBefore {
			before, _ = strconv.Atoi(query.Get("before"))
		}
		from := min(after, len(e.log))
		writeJSON(t, w, dispatchtest.Page(query, e.log[from:max(from, min(before-1, len(e.log)))]))
	}))
	t.Cleanup(server.Close)
	return New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
}

func eventLog(last int64) []json.RawMessage {
	log := make([]json.RawMessage, 0, last)
	for seq := int64(1); seq <= last; seq++ {
		log = append(log, json.RawMessage(fmt.Sprintf(`{"seq":%d,"type":"comment.created","issue_key":"LEGION-1"}`, seq)))
	}
	return log
}

func visitUntil(t *testing.T, seen *[]int64, stopAt int64) func(int64, json.RawMessage) (bool, error) {
	return func(seq int64, event json.RawMessage) (bool, error) {
		var read Event
		if err := json.Unmarshal(event, &read); err != nil || read.Seq != seq {
			t.Errorf("visit of seq %d took %s (%v)", seq, event, err)
		}
		*seen = append(*seen, seq)
		return seq != stopAt, nil
	}
}

func seqsFrom(first, last int64) []int64 {
	var seqs []int64
	for seq := first; seq <= last; seq++ {
		seqs = append(seqs, seq)
	}
	return seqs
}

func TestEachEventBetweenAsksForOnePageOfTheRangeAtATime(t *testing.T) {
	for _, tc := range []struct {
		name                string
		after, upTo, stopAt int64
		asked               []string
		last                int64
	}{
		{name: "a range up to a sequence", after: 7, upTo: 410, asked: []string{"7..411", "207..411", "407..411"}, last: 410},
		{name: "a range that ends on a full page", after: 7, upTo: 407, asked: []string{"7..408", "207..408"}, last: 407},
		{name: "an open range", after: 7, asked: []string{"7..", "207..", "407.."}, last: 450},
		{name: "a visit that stops", after: 7, stopAt: 9, asked: []string{"7.."}, last: 9},
		{name: "a range with no event in it", after: 7, upTo: 7, last: 7},
		{name: "a range up to the sequence below the largest that Dispatch keeps", after: 7, upTo: math.MaxInt32 - 1,
			asked: []string{"7..2147483647", "207..2147483647", "407..2147483647"}, last: 450},
		{name: "a range up to the largest sequence that Dispatch keeps, which no before can name", after: 7, upTo: math.MaxInt32,
			asked: []string{"7..", "207..", "407.."}, last: 450},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := &eventRange{log: eventLog(450)}
			var seen []int64
			err := events.serve(t).EachEventBetween(t.Context(), "LEGION-1", tc.after, tc.upTo, visitUntil(t, &seen, tc.stopAt))
			if want := seqsFrom(tc.after+1, tc.last); err != nil || !slices.Equal(seen, want) || !slices.Equal(events.asked, tc.asked) {
				t.Fatalf("EachEventBetween(%d, %d) visited %v with pages %q, error %v; want %v with pages %q",
					tc.after, tc.upTo, seen, events.asked, err, want, tc.asked)
			}
		})
	}
}

func TestEachEventBetweenDecodesAnEventOnlyAsItReachesIt(t *testing.T) {
	events := &eventRange{log: eventLog(20)}
	events.log[8] = json.RawMessage(`{"seq":"9","type":17}`)
	client := events.serve(t)

	var seen []int64
	if err := client.EachEventBetween(t.Context(), "LEGION-1", 7, 0, visitUntil(t, &seen, 8)); err != nil || !slices.Equal(seen, []int64{8}) {
		t.Fatalf("a visit that stops before the event that does not decode visited %v, error %v; want [8] and no error", seen, err)
	}
	seen = nil
	err := client.EachEventBetween(t.Context(), "LEGION-1", 7, 0, visitUntil(t, &seen, 0))
	var unread *EventLogError
	if !errors.As(err, &unread) || unread.Event != 2 || unread.Seq != 0 || !slices.Equal(seen, []int64{8}) {
		t.Fatalf("a visit that reaches the event that does not decode visited %v, error %#v; want [8] and an *EventLogError naming event 2", seen, err)
	}

	events.ignoreBefore, seen = true, nil
	err = client.EachEventBetween(t.Context(), "LEGION-1", 10, 12, visitUntil(t, &seen, 0))
	if !errors.As(err, &unread) || unread.Event != 3 || unread.Seq != 13 || !slices.Equal(seen, []int64{11, 12}) {
		t.Fatalf("a page past the range visited %v, error %#v; want [11 12] and an *EventLogError naming event 3, seq 13", seen, err)
	}
}

type eventsAfterOnly struct {
	Client
	events []json.RawMessage
	after  []int64
}

func (c *eventsAfterOnly) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	c.after = append(c.after, after)
	return c.events, nil
}

func TestEachEventBetweenOfAClientWithoutTheMethodVisitsTheEventsItReadsInTheRange(t *testing.T) {
	reader := &eventsAfterOnly{events: eventLog(20)[5:]}
	var seen []int64
	if err := EachEventBetween(t.Context(), reader, "LEGION-1", 7, 12, visitUntil(t, &seen, 0)); err != nil || !slices.Equal(seen, seqsFrom(8, 12)) || !slices.Equal(reader.after, []int64{7}) {
		t.Fatalf("EachEventBetween(7, 12) visited %v after reading after %v, error %v; want 8 to 12 after reading after [7]", seen, reader.after, err)
	}
	seen = nil
	if err := EachEventBetween(t.Context(), reader, "LEGION-1", 7, 0, visitUntil(t, &seen, 9)); err != nil || !slices.Equal(seen, []int64{8, 9}) {
		t.Fatalf("a visit that stops at 9 visited %v, error %v; want [8 9]", seen, err)
	}

	events := &eventRange{log: eventLog(20)}
	seen = nil
	if err := EachEventBetween(t.Context(), events.serve(t), "LEGION-1", 7, 12, visitUntil(t, &seen, 0)); err != nil || !slices.Equal(seen, seqsFrom(8, 12)) || !slices.Equal(events.asked, []string{"7..13"}) {
		t.Fatalf("EachEventBetween of the HTTP client visited %v with pages %q, error %v; want 8 to 12 with the page 7..13", seen, events.asked, err)
	}
}

const daemonOfOther = `{"kind":"session","id":"legion-daemon:OTHER"}`

type clientWrite struct {
	method string
	call   func(ctx context.Context, client *HTTPClient) error
	route  string
	body   string
	answer string
}

func clientWrites() []clientWrite {
	const step = "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b"
	const plan = "5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e"
	retro := report.StepIdentity{Task: new("default"), Step: new(0), Kind: new("retro"), Role: new("implementer"), Type: new(""),
		Agent: new("legion-other-other-7-implementer"), Generation: new(int64(2))}
	const first, last = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	return []clientWrite{
		{
			method: "SetStatusAt", route: "PATCH /api/v2/issues/OTHER-7",
			call: func(ctx context.Context, client *HTTPClient) error {
				_, err := client.SetStatusAt(ctx, Issue{Key: "OTHER-7", Status: "todo", LastSeq: 12}, "in_progress")
				return err
			},
			body: `{"status":"in_progress","expected_sequence":12,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "SetStatusAtKeyed", route: "PATCH /api/v2/issues/OTHER-7",
			call: func(ctx context.Context, client *HTTPClient) error {
				_, err := client.SetStatusAtKeyed(ctx, Issue{Key: "OTHER-7", Status: "todo", LastSeq: 12}, "in_progress", "legion:set_status:OTHER-7:key")
				return err
			},
			body: `{"status":"in_progress","expected_sequence":12,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "ReleaseClaim", route: "DELETE /api/v2/issues/OTHER-7/claim",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.ReleaseClaim(ctx, "OTHER-7")
			},
			body: `{"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutGatedSteps", route: "PATCH /api/v2/projects/OTHER",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutGatedSteps(ctx, "OTHER", []string{"criteria", "spec"})
			},
			body: `{"gated_steps":["criteria","spec"],"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutProjectController", route: "PUT /api/internal/projects/OTHER/controller",
			call: func(ctx context.Context, client *HTTPClient) error {
				record, err := client.PutProjectController(ctx, "OTHER", ProjectControllerPublication{
					Session: new("ses-controller"), StatusSession: new("ses-controller"), Revision: 7,
				})
				if err == nil && (record.StatusSession == nil || *record.StatusSession != "ses-controller") {
					return fmt.Errorf("controller status session = %v, want ses-controller", record.StatusSession)
				}
				return err
			},
			body:   `{"session":"ses-controller","status_session":"ses-controller","revision":7,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
			answer: `{"session":"ses-controller","status_session":"ses-controller","written_at":"2026-11-16T23:00:00Z","revision":7}`,
		},
		{
			method: "PutProjectControllerWithoutP0", route: "PUT /api/internal/projects/OTHER/controller",
			call: func(ctx context.Context, client *HTTPClient) error {
				_, err := client.PutProjectController(ctx, "OTHER", ProjectControllerPublication{
					StatusSession: new("ses-controller"), Revision: 8,
				})
				return err
			},
			body:   `{"session":null,"status_session":"ses-controller","revision":8,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
			answer: `{"session":null,"written_at":null,"revision":8}`,
		},
		{
			method: "PutDesignGates", route: "PATCH /api/v2/issues/OTHER-7",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutDesignGates(ctx, "OTHER-7", []DesignGateDocument{{Step: "spec", ArtifactID: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"}}, new(true))
			},
			body: `{"design_gates":[{"step":"spec","artifact_id":"6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b","holds":null}],"design_gates_open":true,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutRoleHolders", route: "PUT /api/v2/issues/OTHER-7/role-holder-session-set",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutRoleHolders(ctx, "OTHER-7", []RoleHolder{{Role: "implementer", Session: "ses-implementer"}})
			},
			body: `{"holders":[{"role":"implementer","session":"ses-implementer"}],"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutStep", route: "PUT /api/v2/issues/OTHER-7/steps/" + step,
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutStep(ctx, "OTHER-7", step, report.StepWrite{StepRun: report.StepRun{StepIdentity: retro,
					StartedAt: new(time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC)), ReturnedTo: new(0), Answers: &[]report.StepAnswerInput{}}})
			},
			body: `{"task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-other-other-7-implementer","generation":2,"answers":[],"started_at":"2026-11-16T23:00:00Z","returned_to":0,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutStepRating", route: "PUT /api/v2/issues/OTHER-7/steps/" + step + "/rating",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutStepRating(ctx, "OTHER-7", step, report.StepRatingWrite{StepRun: report.StepRun{StepIdentity: retro},
					Rating: new(4), RatingReason: new("The plan put the tests after the review.")})
			},
			body: `{"task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-other-other-7-implementer","generation":2,"rating":4,"rating_reason":"The plan put the tests after the review.","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutStepExperiment", route: "PUT /api/v2/issues/OTHER-7/steps/" + step + "/experiment",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutStepExperiment(ctx, "OTHER-7", step, report.StepExperimentWrite{StepRun: report.StepRun{StepIdentity: retro},
					Experiment: new("memory"), Variant: new("off")})
			},
			body: `{"task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-other-other-7-implementer","generation":2,"experiment":"memory","variant":"off","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutStepCommits", route: "PUT /api/v2/issues/OTHER-7/steps/" + step + "/commit-set",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutStepCommits(ctx, "OTHER-7", step, report.StepCommitsWrite{StepIdentity: retro, StartCommit: new(first), EndCommit: new(last)})
			},
			body: `{"task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-other-other-7-implementer","generation":2,"start_commit":"` + first + `","end_commit":"` + last + `","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutPlan", route: "PUT /api/v2/issues/OTHER-7/plans/" + plan,
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutPlan(ctx, "OTHER-7", plan, report.PlanWrite{Generation: new(int64(2)), Source: new("owner"),
					ArtifactID: new("6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"), Version: new(4), Tasks: []report.PlanTaskInput{
						{ID: "ui", Steps: []string{"tester", "implementer:ui"}, Needs: &[]string{}, Attesters: &[]report.PlanAttester{{Task: "api", Place: 1}}},
						{ID: "api", Steps: []string{"implementer"}}}})
			},
			body: `{"generation":2,"source":"owner","artifact_id":"6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b","version":4,"tasks":[{"id":"ui","steps":["tester","implementer:ui"],"needs":[],"attesters":[{"task":"api","place":1}]},{"id":"api","steps":["implementer"]}],"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PutAttestation", route: "PUT /api/v2/issues/OTHER-7/attestations/2/a/c/1",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PutAttestation(ctx, "OTHER-7", AttestationKey{Generation: 2, Task: "a", Attester: "c", Place: 1},
					report.AttestationWrite{Step: new(step), Entry: new(int64(3)), Attempt: new(int64(1)), SourceHead: new(first),
						ReadHead: new(last), Verdict: new("pass")})
			},
			body: `{"step":"` + step + `","entry":3,"attempt":1,"source_head":"` + first + `","read_head":"` + last + `","verdict":"pass","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "HandOver", route: "PATCH /api/v2/issues/OTHER-7",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.HandOver(ctx, Issue{Key: "OTHER-7", Status: "in_progress", LastSeq: 7}, "todo")
			},
			body: `{"status":"todo","labels_add":["legion"],"expected_sequence":7,"actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "PostComment", route: "POST /api/v2/issues/OTHER-7/comments",
			call: func(ctx context.Context, client *HTTPClient) error {
				return client.PostComment(ctx, "OTHER-7", "Pull request checks are blocked.", "")
			},
			body: `{"body":"Pull request checks are blocked.","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
		},
		{
			method: "UploadArtifact", route: "POST /api/v2/issues/OTHER-7/artifacts",
			call: func(ctx context.Context, client *HTTPClient) error {
				_, err := client.UploadArtifact(ctx, "OTHER-7", "rescue-pod-9d3f0c7a", "# The full list\n", "legion-OTHER-outbox-61-document")
				return err
			},
			body:   `{"name":"rescue-pod-9d3f0c7a","content":"# The full list\n","actor":{"kind":"session","id":"legion-daemon:OTHER"}}`,
			answer: `{"artifact":{"id":"artifact-3","slug":"rescue-pod-9d3f0c7a"}}`,
		},
	}
}

func TestEveryWriteNamesTheSessionItsClientWritesAs(t *testing.T) {
	for _, write := range clientWrites() {
		t.Run(write.method, func(t *testing.T) {
			if named := strings.Count(write.body, daemonOfOther); named != 1 {
				t.Fatalf("the row's body names the actor %s %d times, want once: %s", daemonOfOther, named, write.body)
			}
			for _, tc := range []struct {
				name   string
				client func(url string) *HTTPClient
				body   string
			}{
				{
					name: "a client made with no option",
					client: func(url string) *HTTPClient {
						return New(url, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
					},
					body: write.body,
				},
				{
					name: "a client made WritesAs legion-daemon:EXAMPLE",
					client: func(url string) *HTTPClient {
						return New(url, dispatchtest.Contract, BearerTransport(dispatchToken, nil), WritesAs("legion-daemon:EXAMPLE"))
					},
					body: strings.Replace(write.body, daemonOfOther, `{"kind":"session","id":"legion-daemon:EXAMPLE"}`, 1),
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var route, body string
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sent, err := io.ReadAll(r.Body)
						if err != nil {
							t.Errorf("read the body of %s %s: %v", r.Method, r.URL.EscapedPath(), err)
						}
						route, body = r.Method+" "+r.URL.EscapedPath(), string(sent)
						answer := write.answer
						if answer == "" {
							answer = "{}"
						}
						if key := r.Header.Get(IdempotencyKeyHeader); key != "" {
							w.Header().Set(IdempotencyKeyHeader, key)
						}
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, answer)
					}))
					defer server.Close()
					if err := write.call(context.Background(), tc.client(server.URL)); err != nil {
						t.Fatalf("%s: %v", write.method, err)
					}
					if route != write.route {
						t.Errorf("%s sent %s, want %s", write.method, route, write.route)
					}
					if body != tc.body {
						t.Errorf("%s sent the body\n%s\nwant\n%s", write.method, body, tc.body)
					}
				})
			}
		})
	}
}

func TestEventsAfterNamesTheEventOfAPageItCannotRead(t *testing.T) {
	undecoded := json.Unmarshal([]byte(`{"seq":"210"}`), new(Event))
	for _, tc := range []struct {
		name string
		bad  map[string]any
		seq  int64
		text string
	}{
		{name: "a seq that does not decode", bad: map[string]any{"seq": "210", "type": "comment.created"},
			text: "page issue events for LEGION-1: " + undecoded.Error()},
		{name: "a seq at the sequence already read", bad: map[string]any{"seq": 209, "type": "comment.created"}, seq: 209,
			text: "page issue events for LEGION-1: non-ascending sequence 209 after 209"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
				if after == 7 {
					page := make([]map[string]any, 0, 200)
					for seq := after + 1; seq <= after+200; seq++ {
						page = append(page, map[string]any{"seq": seq, "type": "comment.created", "issue_key": "LEGION-1"})
					}
					writeJSON(t, w, dispatchtest.Page(nil, page))
					return
				}
				writeJSON(t, w, dispatchtest.Page(nil, []map[string]any{{"seq": 208, "type": "comment.created"}, {"seq": 209, "type": "comment.created"}, tc.bad}))
			}))
			defer server.Close()

			events, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).EventsAfter(context.Background(), "LEGION-1", 7)
			var unread *EventLogError
			if !errors.As(err, &unread) || unread.Event != 203 || unread.Seq != tc.seq || err.Error() != tc.text || events != nil {
				t.Fatalf("EventsAfter = %d events, %#v; want an *EventLogError naming event 203, seq %d, with the text %q", len(events), err, tc.seq, tc.text)
			}
		})
	}
}
