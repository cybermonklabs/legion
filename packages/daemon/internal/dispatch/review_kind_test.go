package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

// reviewsCapture is one answer of testdata/reviews, as a real Dispatch served it (its README names
// each file, the build that served it and the writes before it).
func reviewsCapture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "reviews", name))
	if err != nil {
		t.Fatalf("read the capture %s: %v", name, err)
	}
	return body
}

// capturedDocument is a client of a stand-in Dispatch that serves one document's two reads:
// reviews as its review list (GET /api/v1/artifacts/{id}/reviews) and artifact as its artifact read
// (GET /api/v1/artifacts/{id}), under the id artifact names, which it returns. Any other request
// fails the test.
func capturedDocument(t *testing.T, reviews, artifact []byte) (*HTTPClient, string) {
	t.Helper()
	var head struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(artifact, &head); err != nil || head.ID == "" {
		t.Fatalf("the artifact read %s names the id %q (%v), want a document's", artifact, head.ID, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		switch {
		case r.Method != http.MethodGet:
		case r.URL.Path == "/api/v1/artifacts/"+head.ID+"/reviews":
			body = reviews
		case r.URL.Path == "/api/v1/artifacts/"+head.ID:
			body = artifact
		}
		if body == nil {
			t.Errorf("request = %s %s, want a read of document %s", r.Method, r.URL.Path, head.ID)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)), head.ID
}

// changedCapture is body, a capture, with key of the one object at finds in it set to value, the
// whole of a synthetic row's change; the capture must hold key there, so only its value changes.
func changedCapture(t *testing.T, body []byte, at func(capture any) (map[string]any, bool), key string, value json.RawMessage) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var capture any
	if err := decoder.Decode(&capture); err != nil {
		t.Fatalf("read the capture %s: %v", body, err)
	}
	object, ok := at(capture)
	if !ok {
		t.Fatalf("the capture %s holds no object to change", body)
	}
	if _, ok := object[key]; !ok {
		t.Fatalf("the capture's object %v holds no %s to change", object, key)
	}
	object[key] = value
	changed, err := json.Marshal(capture)
	if err != nil {
		t.Fatalf("write the changed capture: %v", err)
	}
	return changed
}

// firstReview is the newest review of a captured review list.
func firstReview(capture any) (map[string]any, bool) {
	list, ok := capture.([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	review, ok := list[0].(map[string]any)
	return review, ok
}

// capturedApproval is the approval of a captured artifact read.
func capturedApproval(capture any) (map[string]any, bool) {
	artifact, ok := capture.(map[string]any)
	if !ok {
		return nil, false
	}
	approval, ok := artifact["approval"].(map[string]any)
	return approval, ok
}

// reviewRecord is what the rule of who approved reads of one decoded review: its version, state
// and maker, its kind and carry as Dispatch records them, and whether it is a person's.
type reviewRecord struct {
	Version        int
	State          string
	Actor          Actor
	Kind           *string
	CarriesVersion *int
	CarryKnown     bool
	ByPerson       bool
}

// recordsOfReviews is the record of each review of reviews, in their order.
func recordsOfReviews(reviews []Review) []reviewRecord {
	records := make([]reviewRecord, 0, len(reviews))
	for _, review := range reviews {
		records = append(records, reviewRecord{Version: review.Version, State: review.State, Actor: review.Actor, Kind: review.Kind,
			CarriesVersion: review.CarriesVersion, CarryKnown: review.CarryKnown, ByPerson: review.ByPerson()})
	}
	return records
}

func (r reviewRecord) String() string {
	return fmt.Sprintf("{version %d %s by %q, kind %s, carries_version %s (key sent %t), a person's %t}",
		r.Version, r.State, r.Actor.Name(), shownString(r.Kind), shownInt(r.CarriesVersion), r.CarryKnown, r.ByPerson)
}

// approvalRecord is what the rule of who approved reads of one decoded approval: its state, the
// version it shows and the latest, who gave the review it shows, that review's kind and carry as
// Dispatch records them, and whether it is a person's.
type approvalRecord struct {
	State          string
	Version        *int
	LatestVersion  int
	By             Actor
	Kind           *string
	CarriesVersion *int
	CarryKnown     bool
	ByPerson       bool
}

func recordOfApproval(approval Approval) approvalRecord {
	return approvalRecord{State: approval.State, Version: approval.Version, LatestVersion: approval.LatestVersion, By: approval.By,
		Kind: approval.Kind, CarriesVersion: approval.CarriesVersion, CarryKnown: approval.CarryKnown, ByPerson: approval.ByPerson()}
}

func (r approvalRecord) String() string {
	return fmt.Sprintf("{%s version %s of latest %d by %q, kind %s, carries_version %s (key sent %t), a person's %t}",
		r.State, shownInt(r.Version), r.LatestVersion, r.By.Name(), shownString(r.Kind), shownInt(r.CarriesVersion), r.CarryKnown, r.ByPerson)
}

func shownString(value *string) string {
	if value == nil {
		return "absent"
	}
	return fmt.Sprintf("%q", *value)
}

func shownInt(value *int) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

// The client reads each review's `kind` and `carries_version` as Dispatch records them, on the
// review list (Reviews) and on the artifact read's approval (Approval), for every shape a real
// Dispatch served (testdata/reviews/README): a review with no `kind` key, the shape of a Dispatch
// before review kinds, reads a nil kind and is a person's where its maker is a person, since
// Dispatch's column defaults to `person`; a review with no `carries_version` key, the shape of a
// review stored before Dispatch recorded carries, reads CarryKnown false and is no carry; a
// present null is no carry, with the key sent; and a carry reads the version the person approved,
// which every carry of a carry names, the back-filled ones included. A plan review, whatever its
// maker, is no person's.
//
// The synthetic rows are a captured shape with one key changed, which no Dispatch writes: a `kind`
// that is present and empty, null or no string reads as the empty kind, which is no person's, and
// the read does not fail; a `carries_version` that is neither null nor a version of 1 or more fails
// the read with an error that names the document, so no such review reads as no carry.
func TestTheClientReadsKindAndCarriesVersionOfEachReview(t *testing.T) {
	smoke := Actor{Kind: "user", ID: "smoke"}
	planner := Actor{Kind: "session", ID: "00000000-0000-7000-8000-000000000001"}
	person, planReview := new("person"), new("plan_review")
	for _, tc := range []struct {
		shape    string
		reviews  []reviewRecord
		approval approvalRecord
	}{
		{shape: "person",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
			approval: approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
		{shape: "session",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
			approval: approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
		{shape: "plan-review",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: planner, Kind: planReview, CarryKnown: true}},
			approval: approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: planner, Kind: planReview, CarryKnown: true}},
		{shape: "changes-requested",
			reviews:  []reviewRecord{{Version: 1, State: "changes_requested", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
			approval: approvalRecord{State: "changes_requested", Version: new(1), LatestVersion: 1, By: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
		{shape: "awaiting",
			reviews:  []reviewRecord{},
			approval: approvalRecord{State: "awaiting", LatestVersion: 1, CarryKnown: true}},
		{shape: "stale",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
			approval: approvalRecord{State: "stale", Version: new(1), LatestVersion: 2, By: smoke, Kind: person, CarryKnown: true, ByPerson: true}},
		{shape: "no-review",
			reviews:  []reviewRecord{},
			approval: approvalRecord{State: "draft", LatestVersion: 1, CarryKnown: true}},
		{shape: "carry",
			reviews: []reviewRecord{
				{Version: 2, State: "approved", Actor: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true},
				{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true},
			},
			approval: approvalRecord{State: "approved", Version: new(2), LatestVersion: 2, By: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true}},
		{shape: "carried-twice",
			reviews: []reviewRecord{
				{Version: 3, State: "approved", Actor: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true},
				{Version: 2, State: "approved", Actor: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true},
				{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true},
			},
			approval: approvalRecord{State: "approved", Version: new(3), LatestVersion: 3, By: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true}},
		{shape: "carry-of-carry-535f64ce",
			reviews: []reviewRecord{
				{Version: 3, State: "approved", Actor: smoke, Kind: person, ByPerson: true},
				{Version: 2, State: "approved", Actor: smoke, Kind: person, ByPerson: true},
				{Version: 1, State: "approved", Actor: smoke, Kind: person, ByPerson: true},
			},
			approval: approvalRecord{State: "approved", Version: new(3), LatestVersion: 3, By: smoke, Kind: person, ByPerson: true}},
		{shape: "carry-of-carry",
			reviews: []reviewRecord{
				{Version: 3, State: "approved", Actor: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true},
				{Version: 2, State: "approved", Actor: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true},
				{Version: 1, State: "approved", Actor: smoke, Kind: person, CarryKnown: true, ByPerson: true},
			},
			approval: approvalRecord{State: "approved", Version: new(3), LatestVersion: 3, By: smoke, Kind: person, CarriesVersion: new(1), CarryKnown: true, ByPerson: true}},
		{shape: "prekind",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: smoke, ByPerson: true}},
			approval: approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: smoke, ByPerson: true}},
		{shape: "precarry",
			reviews:  []reviewRecord{{Version: 1, State: "approved", Actor: smoke, Kind: person, ByPerson: true}},
			approval: approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: smoke, Kind: person, ByPerson: true}},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			client, id := capturedDocument(t, reviewsCapture(t, tc.shape+"-reviews.json"), reviewsCapture(t, tc.shape+"-artifact.json"))
			reviews, err := client.Reviews(context.Background(), id)
			if err != nil {
				t.Fatalf("read the reviews of %s: %v", tc.shape, err)
			}
			if got := recordsOfReviews(reviews); !reflect.DeepEqual(got, tc.reviews) {
				t.Errorf("the reviews of %s read %v, want %v", tc.shape, got, tc.reviews)
			}
			approval, err := client.Approval(context.Background(), id)
			if err != nil {
				t.Fatalf("read the approval of %s: %v", tc.shape, err)
			}
			if got := recordOfApproval(approval); !reflect.DeepEqual(got, tc.approval) {
				t.Errorf("the approval of %s reads %v, want %v", tc.shape, got, tc.approval)
			}
		})
	}

	reviews, artifact := reviewsCapture(t, "person-reviews.json"), reviewsCapture(t, "person-artifact.json")
	for _, tc := range []struct {
		name string
		kind json.RawMessage
	}{
		{name: "a kind present and empty", kind: json.RawMessage(`""`)},
		{name: "a kind of null", kind: json.RawMessage(`null`)},
		{name: "a kind that is no string", kind: json.RawMessage(`1`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, id := capturedDocument(t, changedCapture(t, reviews, firstReview, "kind", tc.kind), changedCapture(t, artifact, capturedApproval, "kind", tc.kind))
			read, err := client.Reviews(context.Background(), id)
			if err != nil {
				t.Fatalf("read the reviews with the kind %s: %v, want them read", tc.kind, err)
			}
			want := []reviewRecord{{Version: 1, State: "approved", Actor: smoke, Kind: new(""), CarryKnown: true}}
			if got := recordsOfReviews(read); !reflect.DeepEqual(got, want) {
				t.Errorf("the reviews with the kind %s read %v, want %v: no person's", tc.kind, got, want)
			}
			approval, err := client.Approval(context.Background(), id)
			if err != nil {
				t.Fatalf("read the approval with the kind %s: %v, want it read", tc.kind, err)
			}
			wantApproval := approvalRecord{State: "approved", Version: new(1), LatestVersion: 1, By: smoke, Kind: new(""), CarryKnown: true}
			if got := recordOfApproval(approval); !reflect.DeepEqual(got, wantApproval) {
				t.Errorf("the approval with the kind %s reads %v, want %v: no person's", tc.kind, got, wantApproval)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		carries json.RawMessage
	}{
		{name: "a carries_version that is no number", carries: json.RawMessage(`"x"`)},
		{name: "a carries_version of 0", carries: json.RawMessage(`0`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, id := capturedDocument(t, changedCapture(t, reviews, firstReview, "carries_version", tc.carries),
				changedCapture(t, artifact, capturedApproval, "carries_version", tc.carries))
			if read, err := client.Reviews(context.Background(), id); err == nil || !strings.Contains(err.Error(), id) {
				t.Errorf("the reviews with the carries_version %s read %v, %v; want an error that names the document %s", tc.carries, recordsOfReviews(read), err, id)
			}
			if approval, err := client.Approval(context.Background(), id); err == nil || !strings.Contains(err.Error(), id) {
				t.Errorf("the approval with the carries_version %s reads %v, %v; want an error that names the document %s", tc.carries, recordOfApproval(approval), err, id)
			}
		})
	}
}
