package apitest

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReferencesAccessScalarsKeepDistinctValuesAndAliases(t *testing.T) {
	t.Parallel()
	world := scalarTestWorld()
	world.scalars = map[string]referencesAccessScalar{
		"issue/X/created_at":       scalarTestTime(1),
		"artifact/spec/created_at": scalarTestTime(2),
		"node/X/made_at":           scalarTestTime(1),
		"event/X/created/1":        {kind: "sequence", number: 11},
		"event/X/spec/1":           {kind: "sequence", number: 12},
		"reference/zero":           {kind: "sequence", number: 0},
	}
	PrepareReferencesAccessScalars(t, world)
	for _, test := range []struct {
		first, second string
		equal         bool
	}{
		{`{"created_at":"2026-12-25T12:00:00.000001Z"}`, `{"created_at":"2026-12-25T12:00:00.000002Z"}`, false},
		{`{"created_at":"2026-12-25T12:00:00.000001Z"}`, `{"created_at":"2026-12-25T13:00:00.000001+01:00"}`, true},
		{`{"source_seq":11}`, `{"source_seq":12}`, false},
		{`{"source_seq":null}`, `{"source_seq":0}`, false},
	} {
		first := world.Normalize(http.StatusOK, []byte(test.first))
		second := world.Normalize(http.StatusOK, []byte(test.second))
		if bytes.Contains(first, []byte("{UNLABELLED")) || bytes.Contains(second, []byte("{UNLABELLED")) {
			t.Fatalf("inventoried values were rejected: %s; %s", first, second)
		}
		if bytes.Equal(first, second) != test.equal {
			t.Errorf("Normalize(%s) = %s; Normalize(%s) = %s; equal want %t", test.first, first, test.second, second, test.equal)
		}
	}
}

func TestReferencesAccessScalarsRejectValuesAbsentLocally(t *testing.T) {
	t.Parallel()
	full, local := scalarTestWorld(), scalarTestWorld()
	local.full = full
	full.scalars = map[string]referencesAccessScalar{"private/time": scalarTestTime(4), "private/sequence": {kind: "sequence", number: 14}}
	local.scalars = map[string]referencesAccessScalar{"public/time": scalarTestTime(1), "public/sequence": {kind: "sequence", number: 11}}
	PrepareReferencesAccessScalars(t, full, local)
	for _, body := range []string{
		`{"created_at":"2026-12-25T12:00:00.000004Z"}`,
		`{"source_seq":14}`,
	} {
		if got := full.Normalize(http.StatusOK, []byte(body)); bytes.Contains(got, []byte("{UNLABELLED")) {
			t.Errorf("the full world's stored scalar was rejected: %s", got)
		}
	}
	for _, body := range []string{
		`{"created_at":"2026-12-25T12:00:00.000003Z"}`,
		`{"created_at":"2026-12-25T12:00:00.000004Z"}`,
		`{"created_at":"2026-11-01T00:00:00Z"}`,
		`{"source_seq":14}`,
	} {
		if got := local.Normalize(http.StatusOK, []byte(body)); !bytes.Contains(got, []byte("{UNLABELLED")) {
			t.Errorf("accepted a value absent from the local source inventory: %s", got)
		}
	}
}

func TestReferencesAccessScalarsOmissionsDoNotShiftAliases(t *testing.T) {
	t.Parallel()
	full, without := scalarTestWorld(), scalarTestWorld()
	without.full = full
	full.scalars = map[string]referencesAccessScalar{
		"a hidden-only alias": scalarTestTime(1),
		"retained creation":   scalarTestTime(1),
		"omitted write":       scalarTestTime(2),
		"retained later":      scalarTestTime(3),
		"retained event":      {kind: "sequence", number: 13},
	}
	without.scalars = map[string]referencesAccessScalar{
		"retained creation": scalarTestTime(4),
		"retained later":    scalarTestTime(5),
		"retained event":    {kind: "sequence", number: 11},
	}
	PrepareReferencesAccessScalars(t, full, without)
	first := full.Normalize(http.StatusOK, []byte(`{"made_at":"2026-12-25T12:00:00.000001Z","changed_at":"2026-12-25T12:00:00.000003Z","source_seq":13,"total":13,"offset":2}`))
	second := without.Normalize(http.StatusOK, []byte(`{"made_at":"2026-12-25T12:00:00.000004Z","changed_at":"2026-12-25T12:00:00.000005Z","source_seq":11,"total":13,"offset":2}`))
	if !bytes.Equal(first, second) {
		t.Fatalf("omitted writes changed retained scalar labels: %s; %s", first, second)
	}
	if !bytes.Contains(first, []byte(`"total":13`)) || !bytes.Contains(first, []byte(`"offset":2`)) {
		t.Fatalf("normalization changed counts or offsets: %s", first)
	}
}

func TestReferencesAccessScalarsDetectEqualityAndOrderChanges(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		first, second referencesAccessScalar
	}{
		{"time equality", scalarTestTime(1), scalarTestTime(1)},
		{"time order", scalarTestTime(2), scalarTestTime(1)},
		{"sequence equality", referencesAccessScalar{kind: "sequence", number: 11}, referencesAccessScalar{kind: "sequence", number: 11}},
		{"sequence order", referencesAccessScalar{kind: "sequence", number: 12}, referencesAccessScalar{kind: "sequence", number: 11}},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, second := scalarTestWorld(), scalarTestWorld()
			first.scalars = map[string]referencesAccessScalar{"first": scalarTestTime(1), "second": scalarTestTime(2)}
			if test.first.kind == "sequence" {
				first.scalars = map[string]referencesAccessScalar{"first": {kind: "sequence", number: 11}, "second": {kind: "sequence", number: 12}}
			}
			second.scalars = map[string]referencesAccessScalar{"first": test.first, "second": test.second}
			if err := prepareReferencesAccessScalars(first, second); err == nil || !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "second") {
				t.Fatalf("changed correspondence was not diagnosed with its source identities: %v", err)
			}
		})
	}
}

func TestReferencesAccessScalarsKeepStoredNullAndZero(t *testing.T) {
	t.Parallel()
	first, second := scalarTestWorld(), scalarTestWorld()
	first.scalars = map[string]referencesAccessScalar{"reference/sequence": {kind: "sequence", null: true}}
	second.scalars = map[string]referencesAccessScalar{"reference/sequence": {kind: "sequence", number: 0}}
	if err := prepareReferencesAccessScalars(first, second); err == nil {
		t.Fatal("a stored null sequence and NoEvent compared alike")
	}
}

func TestReferencesAccessScalarsKeepPublicationAnchorsOutOfResponseLookup(t *testing.T) {
	t.Parallel()
	world := scalarTestWorld()
	world.scalars = scalarsFromInventory(nil, map[string]int64{
		"events/unused/id":              11,
		"events/used/id":                12,
		"text_links/mention/source_seq": 12,
	})
	PrepareReferencesAccessScalars(t, world)
	unused := world.Normalize(http.StatusOK, []byte(`{"source_seq":11}`))
	if !bytes.Contains(unused, []byte("{UNLABELLED source_seq ")) {
		t.Fatalf("a publication absent from stored reference source columns was accepted: %s", unused)
	}
	used := world.Normalize(http.StatusOK, []byte(`{"source_seq":12}`))
	if bytes.Contains(used, []byte("{UNLABELLED")) {
		t.Fatalf("a publication present in a stored reference source column was rejected: %s", used)
	}
}

func TestReferencesAccessScalarsRejectFullRangeTimeAliases(t *testing.T) {
	t.Parallel()
	world := scalarTestWorld()
	at := time.Date(2026, 11, 16, 12, 33, 54, 0, time.UTC)
	world.scalars = scalarsFromInventory(map[string]*time.Time{"catalogue/made_at": &at}, nil)
	PrepareReferencesAccessScalars(t, world)
	known := world.Normalize(http.StatusOK, []byte(`{"made_at":"2026-11-16T12:33:54Z"}`))
	if bytes.Contains(known, []byte("{UNLABELLED")) {
		t.Fatalf("the stored catalogue time was rejected: %s", known)
	}
	for _, body := range []string{
		`{"made_at":"1442-04-28T12:59:20.290448384Z"}`,
		`{"text":"Unknown time 1442-04-28T12:59:20.290448384Z."}`,
	} {
		if got := world.Normalize(http.StatusOK, []byte(body)); !bytes.Contains(got, []byte("{UNLABELLED time ")) {
			t.Errorf("a full-range unknown time aliased the stored catalogue time: %s", got)
		}
	}
}

func TestReferencesAccessScalarsPreserveFullRangeTimeCorrespondence(t *testing.T) {
	t.Parallel()
	ancient := referencesAccessScalar{kind: scalarKindTime, at: time.Date(1442, 4, 28, 12, 59, 20, 290448384, time.UTC)}
	known := referencesAccessScalar{kind: scalarKindTime, at: time.Date(2026, 11, 16, 12, 33, 54, 0, time.UTC)}
	later := referencesAccessScalar{kind: scalarKindTime, at: time.Date(2026, 11, 16, 12, 33, 55, 0, time.UTC)}
	t.Run("chronological order", func(t *testing.T) {
		first, second := scalarTestWorld(), scalarTestWorld()
		first.scalars = scalarsFromInventory(map[string]*time.Time{"first": &ancient.at, "second": &known.at}, nil)
		second.scalars = scalarsFromInventory(map[string]*time.Time{"first": &known.at, "second": &later.at}, nil)
		if err := prepareReferencesAccessScalars(first, second); err != nil {
			t.Fatalf("the same chronological order failed correspondence: %v", err)
		}
		early := first.Normalize(http.StatusOK, []byte(`{"made_at":"1442-04-28T12:59:20.290448384Z"}`))
		late := first.Normalize(http.StatusOK, []byte(`{"made_at":"2026-11-16T12:33:54Z"}`))
		if bytes.Contains(early, []byte("{UNLABELLED")) || bytes.Contains(late, []byte("{UNLABELLED")) || bytes.Equal(early, late) {
			t.Fatalf("distinct stored full-range times lost their lookup identities: %s; %s", early, late)
		}
	})
	t.Run("changed equality", func(t *testing.T) {
		first, second := scalarTestWorld(), scalarTestWorld()
		first.scalars = scalarsFromInventory(map[string]*time.Time{"first": &known.at, "second": &known.at}, nil)
		second.scalars = scalarsFromInventory(map[string]*time.Time{"first": &ancient.at, "second": &known.at}, nil)
		if err := prepareReferencesAccessScalars(first, second); err == nil {
			t.Fatal("distinct full-range times preserved a false equality")
		}
	})
}

func scalarTestWorld() *ReferencesAccessWorld {
	world := &ReferencesAccessWorld{seed: "scalar test", values: map[string]string{}}
	world.full = world
	return world
}

func scalarTestTime(microseconds int) referencesAccessScalar {
	return referencesAccessScalar{kind: "time", at: time.Date(2026, 12, 25, 12, 0, 0, microseconds*1000, time.UTC)}
}
