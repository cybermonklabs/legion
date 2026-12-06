package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** capacityInputFixture reads real Actions jobs through raw.ParseJobs

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

func capacityInputFixture(t *testing.T) Inputs {
	t.Helper()
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	file, err := os.Open("../raw/testdata/captured/github/jobs-legion-47635913693.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	var jobs []raw.Job
	for {
		var page json.RawMessage
		if err := decoder.Decode(&page); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		_, more, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, more...)
	}
	return Inputs{SchemaVersion: InputVersion, SourceDigest: strings.Repeat("a", 64), WindowDigest: strings.Repeat("b", 64),
		ProducerRevision: strings.Repeat("c", 40), From: from, End: from.Add(24 * time.Hour), Missing: []InputGap{},
		OccupancyRepositories: []raw.OccupancyRepository{},
		PullRequestDiscovery:  notCollectedDiscovery(),
		Repositories: map[string]*raw.CapacityRepository{"cybermonklabs/legion": {
			Coverage: &raw.CapacityCoverage{Repository: "cybermonklabs/legion", From: from, End: from.Add(24 * time.Hour), ReadAt: from.Add(48 * time.Hour)},
			Jobs:     map[int64][]raw.Job{47635913693: jobs},
		}},
	}
}

func TestTheCapacityInputRoundTrips(t *testing.T) {
	in := capacityInputFixture(t)
	one, two := filepath.Join(t.TempDir(), "one.json.gz"), filepath.Join(t.TempDir(), "two.json.gz")
	digest, size, err := WriteInputs(one, in)
	if err != nil {
		t.Fatal(err)
	}
	read, got, err := ReadInputs(one, digest)
	if err != nil {
		t.Fatal(err)
	}
	if got != digest || size <= 0 || !reflect.DeepEqual(in, read) {
		t.Fatalf("capacity facts changed: digest=%s size=%d equal=%t", got, size, reflect.DeepEqual(in, read))
	}
	second, _, err := WriteInputs(two, read)
	if err != nil {
		t.Fatal(err)
	}
	if second != digest {
		t.Fatalf("repeat digest = %s, want %s", second, digest)
	}
	a, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(two)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("identical inputs did not round-trip byte for byte")
	}
	if _, _, err := ReadInputs(one, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted a different input digest")
	}
	for name, discovery := range discoveryReadings() {
		t.Run(name, func(t *testing.T) {
			value := in
			value.PullRequestDiscovery = discovery
			if discovery != nil {
				// A discovery record is the census repository's, which the input names.
				value.CensusRepository = "cybermonklabs/legion"
			}
			file := filepath.Join(t.TempDir(), "discovery.json.gz")
			digest, _, err := WriteInputs(file, value)
			if err != nil {
				t.Fatal(err)
			}
			read, _, err := ReadInputs(file, digest)
			if err != nil {
				t.Fatal(err)
			}
			want := discovery
			if want == nil {
				want = notCollectedDiscovery()
			}
			if !reflect.DeepEqual(read.PullRequestDiscovery, want) || read.CensusRepository != value.CensusRepository {
				t.Fatalf("discovery handoff changed:\n got %q %+v\nwant %q %+v", read.CensusRepository, read.PullRequestDiscovery, value.CensusRepository, want)
			}
		})
	}
	checkDiscoveryDerivation(t)
	// A missing field is not a complete empty inventory.
	text, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(text, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "pull_request_discovery")
	text, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json.gz")
	writeCapacityText(t, absent, text)
	missing, _, err := ReadInputs(absent, "")
	if err != nil || missing.PullRequestDiscovery == nil || missing.PullRequestDiscovery.Status != DiscoveryNotCollected {
		t.Fatalf("missing discovery became a known empty population: %+v %v", missing.PullRequestDiscovery, err)
	}
}

func TestTheCapacityInputRefusesAnUnknownField(t *testing.T) {
	in := capacityInputFixture(t)
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"top-level":        append([]byte(`{"unknown":true,`), data[1:]...),
		"nested-job":       bytes.Replace(data, []byte(`"name":"ci-ok"`), []byte(`"name":"ci-ok","unknown":true`), 1),
		"version":          bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1),
		"trailing":         append(bytes.Clone(data), []byte(` {}`)...),
		"nested-discovery": bytes.Replace(data, []byte(`"status":"not_collected"`), []byte(`"status":"not_collected","unknown":true`), 1),
	}
	for name, text := range malformedDiscoveryReadings(t, in) {
		cases[name] = text
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.json.gz")
			writeCapacityText(t, path, data)
			if _, _, err := ReadInputs(path, ""); err == nil {
				t.Fatal("accepted an unknown field, version or trailing JSON")
			}
		})
	}
}

func writeCapacityText(t *testing.T, path string, data []byte) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
