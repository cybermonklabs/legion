package consumernames

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

type familyCase struct {
	name, family, logical string
	record                Record
	served                bool
}

func familyCases() []familyCase {
	daemon := "daemon/p"
	return []familyCase{
		{"a session's own current", SessionFamily, "ses-A", Record{Current: "session~A", Start: 3}, true},
		{"a current that is the session's fixed name", SessionFamily, "ses-A", Record{Current: "s-ses-A", Start: 3}, false},
		{"a convert's open replace of s-ses-A", SessionFamily, "ses-A", Record{Start: 3, Op: &Op{Kind: OpReplace, Old: "s-ses-A", Candidate: "session~B", ReservedAt: testEpoch}}, true},
		{"another session's fixed name as the old name", SessionFamily, "ses-A", Record{Start: 3, Op: &Op{Kind: OpReplace, Old: "s-ses-B", Candidate: "session~B", ReservedAt: testEpoch}}, false},
		{"a retired fixed name", SessionFamily, "ses-A", Record{Current: "session~A", Start: 3, Retired: []string{"s-ses-A"}}, false},
		{"a session's current of the listener's durable", SessionFamily, "ses-A", Record{Current: "listener-m~A", Start: 3}, false},
		{"Dispatch's own current", DispatchFamily, "delivery-events", Record{Current: "delivery-events~A", Start: 3}, true},
		{"Dispatch's current of its other durable", DispatchFamily, "delivery-events", Record{Current: "delivery-jobs~A", Start: 3}, false},
		{"Dispatch's old name that is its fixed name", DispatchFamily, "delivery-events", Record{Start: 3, Op: &Op{Kind: OpReplace, Old: "delivery-events", Candidate: "delivery-events~B", ReservedAt: testEpoch}}, true},
		{"a daemon's own current", daemon, "legion-go-p-wake", Record{Current: "legion-go-p-wake~A", Start: 3}, true},
		{"a daemon's current of a session", daemon, "legion-go-p-wake", Record{Current: "session~A", Start: 3}, false},
	}
}

func TestCheckFamilyJudgesARecordAsItsFamilysCreator(t *testing.T) {
	for _, c := range familyCases() {
		t.Run(c.name, func(t *testing.T) {
			err := CheckFamily(c.family, c.logical, c.record)
			if c.served && err != nil || !c.served && !errors.Is(err, ErrMalformedRecord) {
				t.Fatalf("CheckFamily(%s, %s, %+v) = %v; want served %t", c.family, c.logical, c.record, err, c.served)
			}
		})
	}
	if err := CheckFamily("daemon", "legion-go-p-wake", Record{}); !errors.Is(err, ErrInvalidFamily) {
		t.Errorf("CheckFamily of the family daemon = %v, want ErrInvalidFamily", err)
	}
	if err := CheckFamily(SessionFamily, "durable.", Record{}); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("CheckFamily of the key durable. = %v, want ErrInvalidKey", err)
	}
}

func TestEveryFamilysNamingCarriesItsFixedName(t *testing.T) {
	for _, c := range []struct{ family, logical, fixed string }{
		{SessionFamily, "ses-A", "s-ses-A"},
		{DispatchFamily, "delivery-events", "delivery-events"},
		{"daemon/p", "legion-go-p-wake", "legion-go-p-wake"},
	} {
		naming, err := FamilyNaming(c.family, c.logical)
		switch {
		case err != nil:
			t.Errorf("FamilyNaming(%s, %s) = %v", c.family, c.logical, err)
		case naming.Fixed == nil:
			t.Errorf("FamilyNaming(%s, %s).Fixed is nil; want %q", c.family, c.logical, c.fixed)
		case naming.Fixed(c.logical) != c.fixed:
			t.Errorf("FamilyNaming(%s, %s).Fixed = %q, want %q", c.family, c.logical, naming.Fixed(c.logical), c.fixed)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestOwnsFamilyServesOnlyTheKeysOwnConsumers(t *testing.T) {
	consumer := func(name string, metadata map[string]string) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Name: name, Config: jetstream.ConsumerConfig{Durable: name, Metadata: metadata}}
	}
	families := []struct {
		family, logical, fixed, fresh string
		own, foreign                  map[string]string
	}{
		{SessionFamily, "ses-A", "s-ses-A", "session~A",
			map[string]string{LogicalMetadataKey: "ses-A", SessionIDMetadataKey: "ses-A"},
			map[string]string{LogicalMetadataKey: "ses-B", SessionIDMetadataKey: "ses-B"}},
		{DispatchFamily, "delivery-events", "delivery-events", "delivery-events~A",
			map[string]string{LogicalMetadataKey: "delivery-events"},
			map[string]string{LogicalMetadataKey: "delivery-jobs"}},
		{"daemon/p", "legion-go-p-wake", "legion-go-p-wake", "legion-go-p-wake~A",
			map[string]string{LogicalMetadataKey: "legion-go-p-wake"},
			map[string]string{LogicalMetadataKey: "legion-go-q-wake"}},
	}
	var controlDiffers []string
	for _, f := range families {
		naming, err := FamilyNaming(f.family, f.logical)
		if err != nil {
			t.Fatal(err)
		}
		hand := New(Config{
			Prefix:      func(string) string { return "other" },
			Fixed:       func(string) string { return "other" },
			Metadata:    naming.Metadata,
			CreateBound: testCreateBound,
		})
		for _, c := range []struct {
			name  string
			info  *jetstream.ConsumerInfo
			owned bool
		}{
			{"its own consumer", consumer(f.fresh, f.own), true},
			{"its fixed consumer, unmarked", consumer(f.fixed, nil), true},
			{"another key's consumer", consumer(f.fresh, f.foreign), false},
			{"an unmarked fresh consumer", consumer(f.fresh, nil), false},
		} {
			err := OwnsFamily(f.family, f.logical, c.info)
			if c.owned && err != nil || !c.owned && !errors.Is(err, ErrMalformedRecord) {
				t.Errorf("%s %s: OwnsFamily = %v; want owned %t", f.family, c.name, err, c.owned)
			}
			if (hand.Owns(f.logical, c.info) == nil) != (err == nil) {
				controlDiffers = append(controlDiffers, f.logical+" "+c.name)
			}
		}
	}
	if got := strings.Join(controlDiffers, "; "); !strings.Contains(got, "fixed consumer") {
		t.Errorf("control: the hand-built Config differs from OwnsFamily on %q; want it to on the fixed consumers", got)
	}
}
