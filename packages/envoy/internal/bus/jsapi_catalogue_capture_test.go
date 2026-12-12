package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The catalogue of the JetStream API counter bank's compiled tables
// (loadtest/envoyload/testdata/api-catalogue-v1.schema.json, the side of the load harness that reads
// the bank's series binds each label value to it): apiCatalogueFile is the copy committed under
// testdata/, and apiCatalogueExport the name a capture writes into the directory apiProofDirEnv
// names, where a capture Job keeps it beside the native proof's export.
const (
	apiCatalogueFile   = "jetstream-api-catalogue.json"
	apiCatalogueExport = "catalogue.json"
	apiProofDirEnv     = "ENVOY_API_PROOF_DIR"
)

// loadClusterServerVersion is the nats-server the load harness's three-server cluster runs, which
// the catalogue names beside the version whose error codes the bank compiles: a code that server
// sends and the compiled list does not hold counts as other. No table of this package holds it.
const loadClusterServerVersion = "v2.15.3"

// apiCatalogue is the catalogue: its provenance, then the compiled tables. Every table field is
// read from the package as it is compiled (compiledAPICatalogue); the provenance only a capture
// writes.
type apiCatalogue struct {
	Schema            int                        `json:"schema"`
	SourceCommit      string                     `json:"source_commit"`
	CapturedBy        apiCatalogueCapture        `json:"captured_by"`
	ServerVersions    apiCatalogueServerVersions `json:"server_versions"`
	Series            map[string]apiCatalogueRow `json:"series"`
	Origins           []string                   `json:"origins"`
	Callers           []string                   `json:"callers"`
	Families          map[string]string          `json:"families"`
	RawRefusalCauses  map[string]string          `json:"raw_refusal_causes"`
	OperationKinds    []string                   `json:"operation_kinds"`
	OperationOutcomes []string                   `json:"operation_outcomes"`
	Codes             apiCatalogueCodes          `json:"codes"`
	CutValid          apiCatalogueValidity       `json:"cut_valid"`
}

// apiCatalogueCapture is the capture that wrote a catalogue: the test, its package and its
// command line, when it ran, and the test binary the tables were compiled into, by its name and
// SHA-256.
type apiCatalogueCapture struct {
	Test       string   `json:"test"`
	Package    string   `json:"package"`
	Argv       []string `json:"argv"`
	CapturedAt string   `json:"captured_at"`
	Object     string   `json:"object"`
	SHA256     string   `json:"sha256"`
}

// apiCatalogueServerVersions are the server whose error codes the bank compiles and the server of
// the load cluster.
type apiCatalogueServerVersions struct {
	CompiledCatalogue string `json:"compiled_catalogue"`
	LoadCluster       string `json:"load_cluster"`
}

// apiCatalogueRow is one series as the registry declares it: its type, its label names in the
// order its samples write them, and each label's list of values, other among them; part_values are
// the parts of the lifetime id each cut serves (metrics.LifetimeParts), which the schema names on
// their own.
type apiCatalogueRow struct {
	Type        string              `json:"type"`
	Labels      []string            `json:"labels"`
	PartValues  []string            `json:"part_values,omitempty"`
	LabelValues map[string][]string `json:"label_values,omitempty"`
}

// apiCatalogueCodes are the code label's values: the pinned server's error codes, none and other,
// and the values a DIRECT.GET answer takes from its Status header.
type apiCatalogueCodes struct {
	Ordinary  []string `json:"ordinary"`
	Extra     []string `json:"extra"`
	DirectGet []string `json:"direct_get"`
}

// apiCatalogueValidity is the value cut_valid serves for a valid cut, and each value it serves for
// a cut that is not.
type apiCatalogueValidity struct {
	Valid   float64   `json:"valid"`
	Invalid []float64 `json:"invalid"`
}

// TestCaptureAPIObservationCatalogue holds testdata/apiCatalogueFile to the tables this package
// compiles: the series the bank and the process lifetime register, with their types, labels and
// value lists (Registry.Series); the origins, callers and operation kinds and outcomes the bank
// counts under; the family each operation of the family table is served as; the cause each native
// refusal error is counted under (refusalCause); the code list; and the cut_valid values a valid
// cut and each kind of invalid cut serve. Under -capture it writes that catalogue, with the commit
// and the test binary it was read from, to apiCatalogueExport in the directory apiProofDirEnv names,
// or to testdata/apiCatalogueFile when that is unset, and compares nothing; the committed copy is
// then laid out as Biome lays out JSON, which changes no value:
//
//	go test -count=1 -run '^TestCaptureAPIObservationCatalogue$' ./internal/bus -capture
func TestCaptureAPIObservationCatalogue(t *testing.T) {
	t.Parallel()
	compiled := compiledAPICatalogue(t)
	if *captureFixtures {
		writeAPICatalogue(t, compiled)
		return
	}
	data, err := os.ReadFile(filepath.Join("testdata", apiCatalogueFile))
	if err != nil {
		t.Fatalf("read the committed catalogue: %v", err)
	}
	var committed apiCatalogue
	if err := json.Unmarshal(data, &committed); err != nil {
		t.Fatalf("decode testdata/%s: %v", apiCatalogueFile, err)
	}
	if !regexp.MustCompile(`\A[0-9a-f]{40}\z`).MatchString(committed.SourceCommit) || committed.CapturedBy.Test != t.Name() {
		t.Errorf("testdata/%s names the commit %q and the test %q: want the 40-digit commit and %s that captured it", apiCatalogueFile, committed.SourceCommit, committed.CapturedBy.Test, t.Name())
	}
	committed.SourceCommit, committed.CapturedBy = "", apiCatalogueCapture{}
	tables := reflect.ValueOf(compiled)
	held := reflect.ValueOf(committed)
	for i := range tables.NumField() {
		if !reflect.DeepEqual(tables.Field(i).Interface(), held.Field(i).Interface()) {
			field := tables.Type().Field(i)
			t.Errorf("testdata/%s holds %s %+v; the compiled tables hold %+v; capture it again (go test -count=1 -run '^%s$' ./internal/bus -capture)",
				apiCatalogueFile, field.Tag.Get("json"), held.Field(i).Interface(), tables.Field(i).Interface(), t.Name())
		}
	}
}

// compiledAPICatalogue is the catalogue of the tables this package compiles, with no provenance.
func compiledAPICatalogue(t *testing.T) apiCatalogue {
	t.Helper()
	families := make(map[string]string, familyCount)
	for i, family := range apiFamilies {
		families[family.operation] = jetStreamAPIFamilies[i]
	}
	families[metrics.Other] = jetStreamAPIFamilies[familyOther]
	causes := make(map[string]string, 3)
	for name, err := range map[string]error{
		"ErrConnectionDraining":   nats.ErrConnectionDraining,
		"ErrMaxPayload":           nats.ErrMaxPayload,
		"ErrReconnectBufExceeded": nats.ErrReconnectBufExceeded,
	} {
		cause, proved := refusalCause(err)
		if !proved {
			t.Fatalf("nats.%s proves no raw refusal", name)
		}
		causes[name] = causeNames[cause]
	}
	return apiCatalogue{
		Schema:            1,
		ServerVersions:    apiCatalogueServerVersions{CompiledCatalogue: "v" + capturedServerVersion, LoadCluster: loadClusterServerVersion},
		Series:            servedAPISeries(t),
		Origins:           []string{originNames[originSDK], originNames[originRaw]},
		Callers:           slices.Clone(callerNames[:]),
		Families:          families,
		RawRefusalCauses:  causes,
		OperationKinds:    []string{kindNames[OperationAPI.kind()], kindNames[OperationPublish.kind()]},
		OperationOutcomes: []string{outcomeNames[outcomeSuccess], outcomeNames[outcomeCodedError], outcomeNames[outcomeReturnedError]},
		Codes: apiCatalogueCodes{
			Ordinary:  slices.Clone(jetStreamAPICodes[codeFirstError:codeFirstStatus]),
			Extra:     []string{jetStreamAPICodes[codeNone], jetStreamAPICodes[codeOther]},
			DirectGet: append(slices.Clone(jetStreamAPICodes[codeFirstStatus:codeOther]), jetStreamAPICodes[codeNone], jetStreamAPICodes[codeOther]),
		},
		CutValid: servedCutValidity(t),
	}
}

// servedAPISeries are the series a process that registers its lifetime and its bank serves, as
// its registry declares them, by name.
func servedAPISeries(t *testing.T) map[string]apiCatalogueRow {
	t.Helper()
	process := metrics.NewProcessIdentity()
	r := metrics.New()
	metrics.RegisterProcessLifetime(r, process)
	NewJetStreamAPIBank(process).Register(r)
	names := append([]string{metrics.LifetimeIDMetric, metrics.LifetimeStartMetric}, jetStreamBankMetrics...)
	rows := make(map[string]apiCatalogueRow, len(names))
	for _, series := range r.Series() {
		if !slices.Contains(names, series.Name) {
			continue
		}
		if _, twice := rows[series.Name]; twice {
			t.Fatalf("the registry serves %s twice", series.Name)
		}
		row := apiCatalogueRow{Type: series.Type, Labels: []string{}}
		for _, label := range series.Labels {
			row.Labels = append(row.Labels, label.Name)
			if row.LabelValues == nil {
				row.LabelValues = map[string][]string{}
			}
			row.LabelValues[label.Name] = slices.Clone(label.Values)
		}
		if series.Name == metrics.LifetimeIDMetric {
			row.PartValues = slices.Clone(metrics.LifetimeParts)
		}
		rows[series.Name] = row
	}
	for _, name := range names {
		if _, served := rows[name]; !served {
			t.Fatalf("the registry serves no %s", name)
		}
	}
	return rows
}

// servedCutValidity is the cut_valid value a bank at zero serves, and the values it serves for
// each kind of cut that is not valid: an answer with no attempt (R > A), a cut whose clock reads
// before the lifetime's start, and a count past the largest uint64.
func servedCutValidity(t *testing.T) apiCatalogueValidity {
	t.Helper()
	served := func(bank *JetStreamAPIBank, change func()) float64 {
		r := metrics.New()
		bank.Register(r)
		change()
		value, err := strconv.ParseFloat(readBank(t, r).valid, 64)
		if err != nil {
			t.Fatalf("cut_valid holds no number: %v", err)
		}
		return value
	}
	const info = "$JS.API.STREAM.INFO." + Stream
	valid := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	validity := apiCatalogueValidity{Valid: served(valid, func() {})}

	unanswered := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	process := metrics.NewProcessIdentity()
	early := NewJetStreamAPIBank(process)
	before := process.Snapshot().Start().Add(-time.Second)
	early.now = func() time.Time { return before }
	wrapped := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	for _, value := range []float64{
		served(unanswered, func() { unanswered.SDKAnswer(info, nil, nil) }),
		served(early, func() {}),
		served(wrapped, func() {
			wrapped.SDKAttempt(info)
			wrapped.mu.Lock()
			wrapped.attempts.counts[0] = math.MaxUint64
			wrapped.totals[familyOf(info)].attempts = math.MaxUint64
			wrapped.mu.Unlock()
			wrapped.SDKAttempt(info)
		}),
	} {
		if value == validity.Valid {
			t.Fatalf("a cut that is not valid serves cut_valid %v, as a valid one does", value)
		}
		if !slices.Contains(validity.Invalid, value) {
			validity.Invalid = append(validity.Invalid, value)
		}
	}
	return validity
}

// writeAPICatalogue writes catalogue, with its provenance, where a capture writes it
// (TestCaptureAPIObservationCatalogue): the commit the checkout's HEAD names, read by git in this
// package's directory with no git setting the environment carries, and the command and test binary
// of this run.
func writeAPICatalogue(t *testing.T, catalogue apiCatalogue) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("find this package's directory: %v", err)
	}
	head := exec.Command("git", "rev-parse", "HEAD")
	head.Dir = dir
	head.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	out, err := head.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("read the commit the capture runs at (git rev-parse HEAD in %s): %v: %s", dir, err, exit.Stderr)
		}
		t.Fatalf("read the commit the capture runs at (git rev-parse HEAD in %s): %v", dir, err)
	}
	catalogue.SourceCommit = strings.TrimSpace(string(out))
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	file, err := os.Open(binary)
	if err != nil {
		t.Fatalf("open the test binary: %v", err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatalf("hash the test binary: %v", err)
	}
	argv := slices.Clone(os.Args)
	argv[0] = filepath.Base(argv[0])
	catalogue.CapturedBy = apiCatalogueCapture{
		Test:       t.Name(),
		Package:    "./internal/bus",
		Argv:       argv,
		CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Object:     filepath.Base(binary),
		SHA256:     hex.EncodeToString(digest.Sum(nil)),
	}
	data, err := json.MarshalIndent(catalogue, "", "  ")
	if err != nil {
		t.Fatalf("encode the catalogue: %v", err)
	}
	path := filepath.Join("testdata", apiCatalogueFile)
	if exported := os.Getenv(apiProofDirEnv); exported != "" {
		if err := os.MkdirAll(exported, 0o755); err != nil {
			t.Fatalf("make %s: %v", exported, err)
		}
		path = filepath.Join(exported, apiCatalogueExport)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write the catalogue: %v", err)
	}
	t.Logf("wrote %s at %s", path, catalogue.SourceCommit)
}
