package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

type ordinaryResumeProbe struct {
	OrdinaryGradeReads
	calls [][3]string
}

func (p *ordinaryResumeProbe) ResumeOrdinaryGradeObservation(_ context.Context, admission, observation, previous string) (ordinarygrade.ForwardContinuation, error) {
	p.calls = append(p.calls, [3]string{admission, observation, previous})
	if admission != "fixture-admission" || observation != "fixture-current" || previous != "fixture-closed" {
		return ordinarygrade.ForwardContinuation{}, ordinarygrade.ErrForwardDenied
	}
	at := time.Date(2026, 1, 1, 1, 0, 1, 125000000, time.FixedZone("fixture", 3600))
	return ordinarygrade.ForwardContinuation{RepositoryID: 42, Ref: "refs/heads/runs/fixture/progress", Position: 41,
		FromPosition: 39, From: ordinarygrade.ForwardPush{ID: "156", Type: "push", At: at.Add(-time.Second),
			Before: strings.Repeat("d", 40), After: strings.Repeat("e", 40)},
		Push: ordinarygrade.ForwardPush{ID: "170", Type: "push", At: at,
			Before: strings.Repeat("a", 40), After: strings.Repeat("b", 40)},
		Tip: strings.Repeat("c", 40), Cutoff: at.Add(time.Minute)}, nil
}

func TestOrdinaryGradeDiscoveryResumesOnlyForTheAuthorizedWriter(t *testing.T) {
	probe := new(ordinaryResumeProbe)
	const issuer = "https://example.test/broker"
	writer := requests.SessionPrincipal{Kind: "pod", Service: "grade-writer", Issuer: issuer, Subject: "fixture-writer"}
	s := server{deps: Deps{OrdinaryGrades: &OrdinaryGrades{Reads: probe, Continuations: probe, Writer: OrdinaryGradeWriter{
		Service: writer.Service, Issuer: issuer, Subject: writer.Subject,
	}}}}
	out := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, ordinaryInstallRoute+
		"?admission=fixture-admission&observation=fixture-current&previous=fixture-closed", nil)
	s.ordinaryGradeInstalls(out, request, writer)
	if out.Code != http.StatusOK {
		t.Fatalf("authorized resume = %d %s", out.Code, out.Body.String())
	}
	var body, want any
	if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	const wire = `{
		"admission_id":"fixture-admission",
		"read_id":"fixture-current",
		"previous_read_id":"fixture-closed",
		"continuation":{
			"from":{
				"repository_id":42,"ref":"refs/heads/runs/fixture/progress",
				"before":"dddddddddddddddddddddddddddddddddddddddd",
				"after":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
				"activity_type":"push","activity_id":"156","timestamp":"2026-01-01T00:00:00.125Z","position":39
			},
			"boundary":{
				"repository_id":42,"ref":"refs/heads/runs/fixture/progress",
				"before":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"after":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				"activity_type":"push","activity_id":"170","timestamp":"2026-01-01T00:00:01.125Z","position":41
			},
			"tip":"cccccccccccccccccccccccccccccccccccccccc","cutoff":"2026-01-01T00:01:01.125Z"
		}
	}`
	if err := json.Unmarshal([]byte(wire), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("resume wire response = %s, want %s", out.Body, wire)
	}
	wrong := writer
	wrong.Subject = "fixture-auditor"
	for _, tc := range []struct {
		name      string
		query     string
		principal requests.SessionPrincipal
		status    int
		calls     int
	}{
		{"wrong workload", request.URL.RawQuery, wrong, http.StatusForbidden, 1},
		{"wrong saved observation", "admission=fixture-admission&observation=fixture-current&previous=other", writer, http.StatusForbidden, 2},
		{"client-supplied position", request.URL.RawQuery + "&position=41", writer, http.StatusBadRequest, 2},
		{"duplicate old ticket", request.URL.RawQuery + "&previous=other", writer, http.StatusBadRequest, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := httptest.NewRecorder()
			s.ordinaryGradeInstalls(out, httptest.NewRequest(http.MethodGet, ordinaryInstallRoute+"?"+tc.query, nil), tc.principal)
			if out.Code != tc.status || len(probe.calls) != tc.calls {
				t.Fatalf("status %d, backend calls %v; want %d, %d calls", out.Code, probe.calls, tc.status, tc.calls)
			}
		})
	}
}
