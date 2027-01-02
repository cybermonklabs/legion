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
		runs  [][]EditCase
		want  any
		twice any
		ran   any
	}{
		"no case":                             {[][]EditCase{nil}, nil, nil, nil},
		"an edit that names no case":          {[][]EditCase{{""}}, nil, nil, nil},
		"a case after one with none":          {[][]EditCase{{"", EditNewSchema}}, "new_schema", true, nil},
		"two cases one after another":         {[][]EditCase{{EditReplacedHistory, EditNewSchema}}, "replaced_history", true, nil},
		"a case of a run that stored nothing": {[][]EditCase{{EditReplacedHistory, EditNewSchema}, {""}}, nil, nil, 2.0},
		"a case of the last of three runs":    {[][]EditCase{{EditReplacedHistory}, nil, {EditUnfitUpdate}}, "unfit_update", nil, 3.0},
	} {
		t.Run(name, func(t *testing.T) {
			logged := capture(t)
			HandlerOn("/edit", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				for _, cases := range test.runs {
					edit := StartEdit(r.Context())
					for _, why := range cases {
						edit.WorkedAgain(why)
						edit.LoadsUnderLock()
					}
				}
			}), clocktest.New(time.Time{}), nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edit", nil))
			got := members(t, line(t, logged))
			if got["edit_again_under_lock"] != test.want || got["edit_loaded_twice"] != test.twice || got["edit_runs"] != test.ran {
				t.Errorf("the line names the case %v, a second load %v and %v runs, want %v, %v and %v", got["edit_again_under_lock"], got["edit_loaded_twice"], got["edit_runs"], test.want, test.twice, test.ran)
			}
		})
	}
}

func TestTheEditLineAddsUpTheWholeTextsThatTheEditReadBack(t *testing.T) {
	for name, test := range map[string]struct {
		reads []int
		want  any
	}{
		"an edit that did not come to read": {nil, nil},
		"an edit that read only its change": {[]int{0}, 0.0},
		"a read before the lock and two":    {[]int{1, 2}, 3.0},
	} {
		t.Run(name, func(t *testing.T) {
			logged := capture(t)
			HandlerOn("/edit", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				edit := StartEdit(r.Context())
				for _, count := range test.reads {
					edit.ReadWhole(count)
				}
			}), clocktest.New(time.Time{}), nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edit", nil))
			if got := members(t, line(t, logged))["edit_whole_reads"]; got != test.want {
				t.Errorf("the line counts %v whole reads, want %v", got, test.want)
			}
		})
	}
}
