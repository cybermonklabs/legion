//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// A TourHolds checks a step's answer in the contract walk of the route tour (TourRequest.Holds): the
// answer holds what the step's own setup made, so what the step reads is its own and not another
// step's write.
type TourHolds func(t *testing.T, tour *RouteTour, answer *httptest.ResponseRecorder)

// TourHoldsItem wants the array at list (a "."-separated path of members; "items" for a page) to
// hold an element whose member (also "."-separated) is value.
func TourHoldsItem(list, member, value string) TourHolds {
	return func(t *testing.T, _ *RouteTour, answer *httptest.ResponseRecorder) {
		t.Helper()
		items, isList := tourMember(t, answer, list).([]any)
		if !isList {
			t.Fatalf("the answer holds no array at %s: %s", list, apitest.CutBody(answer.Body.String()))
		}
		for _, item := range items {
			if found, held := tourPath(item, member); held && fmt.Sprint(found) == value {
				return
			}
		}
		t.Fatalf("the answer's %s hold %d elements and none whose %s is %q, which the step's own setup made: %s",
			list, len(items), member, value, apitest.CutBody(answer.Body.String()))
	}
}

// TourHoldsAtLeast wants the number at member (a "."-separated path) to be least or more.
func TourHoldsAtLeast(member string, least float64) TourHolds {
	return func(t *testing.T, _ *RouteTour, answer *httptest.ResponseRecorder) {
		t.Helper()
		if number, isNumber := tourMember(t, answer, member).(float64); !isNumber || number < least {
			t.Fatalf("the answer's %s is %v, want %v or more, which the step's own setup made: %s",
				member, tourMember(t, answer, member), least, apitest.CutBody(answer.Body.String()))
		}
	}
}

// TourHoldsAll runs each of holds.
func TourHoldsAll(holds ...TourHolds) TourHolds {
	return func(t *testing.T, tour *RouteTour, answer *httptest.ResponseRecorder) {
		t.Helper()
		for _, hold := range holds {
			hold(t, tour, answer)
		}
	}
}

func tourMember(t *testing.T, answer *httptest.ResponseRecorder, path string) any {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(answer.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode the answer: %v: %s", err, apitest.CutBody(answer.Body.String()))
	}
	found, _ := tourPath(decoded, path)
	return found
}

func tourPath(value any, path string) (any, bool) {
	for _, name := range strings.Split(path, ".") {
		object, isObject := value.(map[string]any)
		if !isObject {
			return nil, false
		}
		if value, isObject = object[name]; !isObject {
			return nil, false
		}
	}
	return value, true
}
