package projectaccess_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func memberKindTimeStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is unset")
	}
	url := storetest.URL(t)
	return url, openStore(t, url)
}

func checkStandingTime(t *testing.T, st *store.Store, held bool, at time.Time) {
	t.Helper()
	row, found, err := st.PersonStanding(t.Context(), keptAda)
	if err != nil || !found || row.Held != held || !row.AsOf.Equal(at) {
		t.Errorf("person_standing for %s = %+v (found %t), %v; want held=%t as_of=%s", keptAda, row, found, err, held, at)
	}
}

func TestADemotionIsKeptByTheTimeOfItsMemberKindRead(t *testing.T) {
	for _, row := range []struct {
		name      string
		olderHold bool
	}{
		{"standing read failed", false},
		{"older hold time", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			url, st := memberKindTimeStore(t)
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			r := keepingClientOf(dispatch, st)
			t2 := r.clock.read().Add(-time.Minute)
			t0, t1, t3 := t2.Add(-2*time.Second), t2.Add(-time.Second), t2.Add(time.Second)
			dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%q,"held":false,"as_of":%q}`, keptAda, t1.Format(time.RFC3339Nano), t2.Format(time.RFC3339Nano)))
			r.kindOf(t, keptAda, projectaccess.MemberFull, "before demotion")
			if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the first full answer"); !got.Equal(t1) {
				t.Errorf("first person_member_kind time = %s; want %s", got, t1)
			}
			checkStandingTime(t, st, false, t2)

			holdFields := ""
			if row.olderHold {
				holdFields = fmt.Sprintf(`,"held":false,"as_of":%q`, t0.Format(time.RFC3339Nano))
			}
			dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"restricted","member_kind_as_of":%q%s}`, keptAda, t3.Format(time.RFC3339Nano), holdFields))
			r.clock.advance(projectaccess.CacheTTL)
			r.kindOf(t, keptAda, projectaccess.MemberRestricted, "on the live demotion")
			member, found, err := st.KeptMemberKind(t.Context(), keptAda)
			if err != nil || !found || member.Kind != projectaccess.MemberRestricted || !member.AsOf.Equal(t3) {
				t.Errorf("person_member_kind after demotion = %+v (found %t), %v; want restricted at %s", member, found, err, t3)
			}
			checkStandingTime(t, st, false, t2)

			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			second := keepingClientOf(dispatch, openStore(t, url))
			for _, process := range []struct {
				name string
				rig  *keptRig
			}{{"first", r}, {"second", second}} {
				t.Run(process.name, func(t *testing.T) {
					process.rig.refused(t, keptAda, "during the outage after demotion")
				})
			}
		})
	}
}

var errRefusedMemberKindRemoval = errors.New("member-kind removal refused")

type keeperRefusingRemoval struct{ *store.Store }

func (keeperRefusingRemoval) ForgetMemberKind(context.Context, string, int64) error {
	return errRefusedMemberKindRemoval
}

func TestAnAnswerWithNoMemberKindTimeKeepsNothing(t *testing.T) {
	for _, name := range []string{"missing time", "zero time", "removal refused"} {
		t.Run(name, func(t *testing.T) {
			url, st := memberKindTimeStore(t)
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			var keeper projectaccess.Keeper = st
			if name == "removal refused" {
				keeper = keeperRefusingRemoval{st}
			}
			r := keepingClientOf(dispatch, keeper)
			t2 := r.clock.read().Add(-time.Minute)
			t1, t3 := t2.Add(-time.Second), t2.Add(time.Second)
			dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%q,"held":true,"as_of":%q}`, keptAda, t1.Format(time.RFC3339Nano), t2.Format(time.RFC3339Nano)))
			r.kindOf(t, keptAda, projectaccess.MemberFull, "before the old answer")
			if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the first full answer"); !got.Equal(t1) {
				t.Errorf("first person_member_kind time = %s; want %s", got, t1)
			}
			checkStandingTime(t, st, true, t2)

			field := ""
			if name == "zero time" {
				field = `,"member_kind_as_of":"0001-01-01T00:00:00Z"`
			}
			dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","held":false,"as_of":%q%s}`, keptAda, t3.Format(time.RFC3339Nano), field))
			r.clock.advance(projectaccess.CacheTTL)
			r.kindOf(t, keptAda, projectaccess.MemberFull, "from the old live answer")
			if answer, err := r.client.Person(t.Context(), keptAda); !errors.Is(err, projectaccess.ErrNoHeldField) {
				t.Errorf("Person(%s) from the old answer = %+v, %v; want ErrNoHeldField", keptAda, answer, err)
			}
			if name == "removal refused" {
				lines := r.warned("broker: Dispatch's person answer carries no member_kind_as_of, and the member kind kept for the person could not be removed", keptAda)
				if len(lines) != 1 || lines[0]["error"] != errRefusedMemberKindRemoval.Error() {
					t.Errorf("failed removal WARN for %s = %v; want one line naming the person and error", keptAda, lines)
				}
				if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the refused removal"); !got.Equal(t1) {
					t.Errorf("person_member_kind time after refused removal = %s; want %s", got, t1)
				}
			} else if member, found, err := st.KeptMemberKind(t.Context(), keptAda); err != nil || found {
				t.Errorf("person_member_kind for %s still present or unreadable after the old answer: %+v (found %t), %v; want no row", keptAda, member, found, err)
			}
			checkStandingTime(t, st, true, t2)

			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			second := keepingClientOf(dispatch, openStore(t, url))
			for _, process := range []struct {
				name string
				rig  *keptRig
			}{{"first", r}, {"second", second}} {
				t.Run(process.name, func(t *testing.T) {
					hold, found, err := process.rig.client.KeptHold(t.Context(), keptAda)
					if err != nil || !found || !hold.Held || !hold.AsOf.Equal(t2) || hold.Unkept != nil {
						t.Errorf("KeptHold(%s) during the outage = %+v (found %t), %v; want the kept hold at %s", keptAda, hold, found, err, t2)
					}
					if name == "removal refused" && process.name == "second" {
						process.rig.kindOf(t, keptAda, projectaccess.MemberFull, "from the earlier full row in the other process")
					} else {
						process.rig.refused(t, keptAda, "during the outage after the old answer")
					}
				})
			}
			if name == "removal refused" {
				dispatch.SetDown(false)
				dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%q}`, keptAda, t3.Format(time.RFC3339Nano)))
				r.clock.advance(projectaccess.CacheTTL)
				r.kindOf(t, keptAda, projectaccess.MemberFull, "from a new timestamped answer")
				dispatch.SetDown(true)
				r.clock.advance(projectaccess.CacheTTL)
				r.kindOf(t, keptAda, projectaccess.MemberFull, "after successfully keeping a new answer")
			}
		})
	}
}

func TestFailedRemovalSurvivesANoopTimedWrite(t *testing.T) {
	for _, withHold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold=%t", withHold), func(t *testing.T) {
			_, st := memberKindTimeStore(t)
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			r := keepingClientOf(dispatch, keeperRefusingRemoval{st})
			t2 := r.clock.read().Add(-time.Minute)
			t1, t3 := t2.Add(-time.Second), t2.Add(time.Second)
			holdAt := t1
			reply := func(kind string, at time.Time) {
				fields := ""
				if !at.IsZero() {
					fields = fmt.Sprintf(`,"member_kind_as_of":%q`, at.Format(time.RFC3339Nano))
				}
				if withHold {
					holdAt = holdAt.Add(time.Second)
					fields += fmt.Sprintf(`,"held":false,"as_of":%q`, holdAt.Format(time.RFC3339Nano))
				}
				dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":%q%s}`, keptAda, kind, fields))
				dispatch.SetDown(false)
				r.clock.advance(projectaccess.CacheTTL)
				r.kindOf(t, keptAda, kind, "from the live reply")
			}
			stopDispatch := func() {
				dispatch.SetDown(true)
				r.clock.advance(projectaccess.CacheTTL)
			}

			reply(projectaccess.MemberFull, t2)
			reply(projectaccess.MemberFull, time.Time{})
			stopDispatch()
			r.refused(t, keptAda, "after the failed removal")

			reply(projectaccess.MemberRestricted, t1)
			if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the no-op write of t1"); !got.Equal(t2) {
				t.Fatalf("kind time = %v; want still t2 %v", got, t2)
			}
			if withHold {
				checkStandingTime(t, st, false, holdAt)
			}
			stopDispatch()
			t.Run("no-op does not clear refusal", func(t *testing.T) {
				r.refused(t, keptAda, "after a no-op write did not replace the t2 full row")
			})

			reply(projectaccess.MemberFull, t3)
			if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the recovery write"); !got.Equal(t3) {
				t.Fatalf("kind time = %v; want t3 %v", got, t3)
			}
			stopDispatch()
			t.Run("actual write clears refusal", func(t *testing.T) {
				r.kindOf(t, keptAda, projectaccess.MemberFull, "after a write replaced t2")
			})
		})
	}
}

func TestAZeroHoldTimeWritesNoStanding(t *testing.T) {
	_, st := memberKindTimeStore(t)
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	r := keepingClientOf(dispatch, st)
	at := r.clock.read().Add(-time.Minute)
	dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%q,"held":true,"as_of":"0001-01-01T00:00:00Z"}`, keptAda, at.Format(time.RFC3339Nano)))
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while the hold time is zero")
	if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the zero-hold-time answer"); !got.Equal(at) {
		t.Errorf("kind time = %v; want %v", got, at)
	}
	if row, found, err := st.PersonStanding(t.Context(), keptAda); err != nil || found {
		t.Fatalf("zero hold time wrote person_standing: %+v (found %t), %v; want no row", row, found, err)
	}
}

func TestEqualTimesKeepTheFirstAnswerAcrossRestart(t *testing.T) {
	url, st := memberKindTimeStore(t)
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	first := keepingClientOf(dispatch, st)
	kindAt := first.clock.read().Add(-time.Minute)
	holdAt := kindAt.Add(time.Second)
	reply := func(kind string, held bool) {
		dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":%q,"member_kind_as_of":%q,"held":%t,"as_of":%q}`,
			keptAda, kind, kindAt.Format(time.RFC3339Nano), held, holdAt.Format(time.RFC3339Nano)))
	}
	reply(projectaccess.MemberRestricted, true)
	first.kindOf(t, keptAda, projectaccess.MemberRestricted, "on the first answer")
	checkStandingTime(t, st, true, holdAt)

	reply(projectaccess.MemberFull, false)
	first.clock.advance(projectaccess.CacheTTL)
	first.kindOf(t, keptAda, projectaccess.MemberFull, "on the conflicting live answer at equal times")
	dispatch.SetDown(true)

	reopened := openStore(t, url)
	restarted := keepingClientOf(dispatch, reopened)
	hold, found, err := restarted.client.KeptHold(t.Context(), keptAda)
	if err != nil || !found || !hold.Held || !hold.AsOf.Equal(holdAt) || hold.Unkept != nil {
		t.Errorf("KeptHold after restart = %+v (found %t), %v; want the first hold at %s", hold, found, err, holdAt)
	}
	kind, found, err := reopened.KeptMemberKind(t.Context(), keptAda)
	if err != nil || !found || kind.Kind != projectaccess.MemberRestricted || !kind.AsOf.Equal(kindAt) {
		t.Errorf("person_member_kind after restart = %+v (found %t), %v; want restricted at %s", kind, found, err, kindAt)
	}
	restarted.refused(t, keptAda, "after restart and the conflicting equal-time write")
}

func TestAnUnwrittenDemotionUsesTheMemberKindTime(t *testing.T) {
	_, st := memberKindTimeStore(t)
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	r := keepingClientOf(dispatch, st)
	t1 := r.clock.read().Add(-time.Minute)
	t0, t2, t3 := t1.Add(-time.Second), t1.Add(time.Second), t1.Add(2*time.Second)
	reply := func(kind string, kindAt, holdAt time.Time) {
		dispatch.SetAnswer(http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":%q,"member_kind_as_of":%q,"held":false,"as_of":%q}`,
			keptAda, kind, kindAt.Format(time.RFC3339Nano), holdAt.Format(time.RFC3339Nano)))
	}
	reply(projectaccess.MemberFull, t1, t2)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "before demotion")
	t.Cleanup(refuseKeeps(t, st))
	reply(projectaccess.MemberRestricted, t3, t0)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberRestricted, "on the demotion whose write fails")
	if got := keptKind(t, st, keptAda, projectaccess.MemberFull, "the failed demotion write"); !got.Equal(t1) {
		t.Fatalf("kept full time = %v; want %v", got, t1)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "during the outage after the unwritten demotion")
}
