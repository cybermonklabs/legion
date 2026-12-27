package event

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestUseBegunRoundTrip(t *testing.T) {
	t.Parallel()
	if !KindUseBegun.Valid() {
		t.Fatalf("%q is not a valid kind", KindUseBegun)
	}
	host := UseHelper{
		Incarnation: Incarnation{ExecutorID: "executor-1", Incarnation: uuid.MustParse("ad9c02f8-a43b-498d-a35c-7099065e3cad")},
		Generation:  3,
		AttemptID:   uuid.MustParse("0c61f1a4-38b4-4a3c-8d4e-5f2f3e6b9a10"),
	}
	sender := uuid.MustParse("5b0e4c2a-9d6f-4e21-b3a7-8c1d2e3f4a5b")
	viaHelper := UseBegun{UseID: uuid.MustParse("7f3a9b2c-1d4e-4f5a-8b6c-9d0e1f2a3b4c"), CallID: "call-1", Server: "github", Via: UseViaHelper, Helper: &host}
	viaDriver := UseBegun{UseID: uuid.MustParse("1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"), CallID: "call-2", Server: "search", Via: UseViaDriver, DriverIncarnation: &sender}
	for _, want := range []UseBegun{viaHelper, viaDriver} {
		if !want.Valid() {
			t.Fatalf("%+v is not valid", want)
		}
		ev, err := New(KindUseBegun, AuthorDriver, want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode[UseBegun](ev.Body)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("use_begun = %+v, %v; want %+v (body %s)", got, err, want, ev.Body)
		}
	}
	noTicket, noGeneration := host, host
	noTicket.AttemptID = uuid.Nil
	noGeneration.Generation = 0
	for name, bad := range map[string]UseBegun{
		"no use id":                      {CallID: "call-1", Server: "github", Via: UseViaHelper, Helper: &host},
		"no call":                        {UseID: viaHelper.UseID, Server: "github", Via: UseViaHelper, Helper: &host},
		"no server":                      {UseID: viaHelper.UseID, CallID: "call-1", Via: UseViaHelper, Helper: &host},
		"an unknown route":               {UseID: viaHelper.UseID, CallID: "call-1", Server: "github", Via: "executor", Helper: &host},
		"a helper route with no host":    {UseID: viaHelper.UseID, CallID: "call-1", Server: "github", Via: UseViaHelper},
		"a helper route naming a driver": {UseID: viaHelper.UseID, CallID: "call-1", Server: "github", Via: UseViaHelper, Helper: &host, DriverIncarnation: &sender},
		"a helper with no ticket":        {UseID: viaHelper.UseID, CallID: "call-1", Server: "github", Via: UseViaHelper, Helper: &noTicket},
		"a helper with no generation":    {UseID: viaHelper.UseID, CallID: "call-1", Server: "github", Via: UseViaHelper, Helper: &noGeneration},
		"a driver route with no sender":  {UseID: viaDriver.UseID, CallID: "call-2", Server: "search", Via: UseViaDriver},
		"a driver route naming a helper": {UseID: viaDriver.UseID, CallID: "call-2", Server: "search", Via: UseViaDriver, Helper: &host, DriverIncarnation: &sender},
	} {
		if bad.Valid() {
			t.Errorf("%s: %+v is valid", name, bad)
		}
	}
}
