package accesslog

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestAnEditKeepsItsFirstObservationAndAddsUpTheTimesOfItsTransactions(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(strconv.FormatBool(first), func(t *testing.T) {
			logged, fake := capture(t), clocktest.New(time.Time{})
			HandlerOn("/edit", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				edit := StartEdit(r.Context())
				edit.AwaitLock()(true)
				edit.FoundDocument(first)
				edit.FoundDocument(!first)
				fake.Advance(75 * time.Millisecond)
				edit.ReleaseLock()
				fake.Advance(25 * time.Millisecond)
				edit.ReleaseLock()
				ended := edit.AwaitLock()
				fake.Advance(3 * time.Millisecond)
				ended(false)
				edit.ReleaseLock()
				granted := edit.AwaitLock()
				fake.Advance(7 * time.Millisecond)
				granted(true)
				fake.Advance(5 * time.Millisecond)
				edit.ReleaseLock()
			}), fake, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edit", nil))
			got := members(t, line(t, logged))
			if got["edit_document_open"] != first {
				t.Errorf("first document observation = %v, want %v", got["edit_document_open"], first)
			}
			if got["edit_lock_wait_ms"] != float64(10) || got["edit_lock_held_ms"] != float64(80) {
				t.Errorf("three transactions waited %v ms for the lock and held it for %v ms, want 10 and 80", got["edit_lock_wait_ms"], got["edit_lock_held_ms"])
			}
		})
	}
}

func TestTheEditLineNamesTheFirstCaseOfWorkMadeAgain(t *testing.T) {
	for name, test := range map[string]struct {
		cases []EditCase
		want  any
		twice any
	}{
		"no case":                     {nil, nil, nil},
		"an edit that names no case":  {[]EditCase{""}, nil, nil},
		"a case after one with none":  {[]EditCase{"", EditNewSchema}, "new_schema", true},
		"two cases one after another": {[]EditCase{EditReplacedHistory, EditNewSchema}, "replaced_history", true},
	} {
		t.Run(name, func(t *testing.T) {
			logged := capture(t)
			HandlerOn("/edit", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				edit := StartEdit(r.Context())
				for _, why := range test.cases {
					edit.WorkedAgain(why)
					edit.LoadsUnderLock()
				}
			}), clocktest.New(time.Time{}), nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edit", nil))
			got := members(t, line(t, logged))
			if got["edit_again_under_lock"] != test.want || got["edit_loaded_twice"] != test.twice {
				t.Errorf("the line names the case %v and a second load %v, want %v and %v", got["edit_again_under_lock"], got["edit_loaded_twice"], test.want, test.twice)
			}
		})
	}
}
