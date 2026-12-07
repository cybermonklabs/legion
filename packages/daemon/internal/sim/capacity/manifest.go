package capacity

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// ManifestVersion is the arrival manifest's own schema_version.
const ManifestVersion = 1

// RunPurpose is the purpose a run declares, the event contract's run_purpose, which chooses the
// arrival population its manifest must hold. A capacity run is the root proof of the capacity
// repository's queue under CapacityTarget arrivals; heldout_validation and settings_reading are
// the performance purposes, which replay one copy of each frozen observed arrival of their own
// repository and cohort.
type RunPurpose string

const (
	PurposeCapacity          RunPurpose = "capacity"
	PurposeHeldoutValidation RunPurpose = "heldout_validation"
	PurposeSettingsReading   RunPurpose = "settings_reading"
)

// CapacityTarget is the copies in all of a capacity run's arrival manifest: 9,440 ready pull
// requests for a recorded week.
const CapacityTarget = 9440

// ParseRunPurpose reads a run purpose, refusing a word that names none.
func ParseRunPurpose(word string) (RunPurpose, error) {
	purpose := RunPurpose(word)
	if err := purpose.validate(); err != nil {
		return "", err
	}
	return purpose, nil
}

// Performance says whether the purpose is a performance purpose, heldout_validation or
// settings_reading, rather than capacity.
func (p RunPurpose) Performance() bool {
	return p == PurposeHeldoutValidation || p == PurposeSettingsReading
}

func (p RunPurpose) validate() error {
	if p != PurposeCapacity && !p.Performance() {
		return fmt.Errorf("run purpose %q is none of %s, %s and %s", p, PurposeCapacity, PurposeHeldoutValidation, PurposeSettingsReading)
	}
	return nil
}

// target is the copies in all a run of the purpose expects of n ready sources: CapacityTarget for
// capacity, and n, one of each, for a performance purpose.
func (p RunPurpose) target(n int) int {
	if p.Performance() {
		return n
	}
	return CapacityTarget
}

// Manifest is the arrival manifest of a census reading: the window's digest and the cohort span
// the census read, the census reading's own digest (SourceDigest, the document it is drawn
// from), N, the seed and the target, each ready source in arrival order with its copy count, and
// the sources the remainder drew, in the order drawn. Each of the N ready sources has
// ⌊Target/N⌋ copies at its ready second, and the Target − N·⌊Target/N⌋ sources of the remainder
// one more. It names no census repository: the census reading it names by digest binds it, and
// every source is of the one repository that reading holds. Nor does it name a run purpose: the
// run that reads it declares one, and holds it to that purpose's population (ValidatePopulation).
type Manifest struct {
	CohortEnd        time.Time        `json:"cohort_end"`
	CohortFrom       time.Time        `json:"cohort_from"`
	N                int              `json:"n"`
	ProducerRevision string           `json:"producer_revision"`
	Remainder        []string         `json:"remainder"`
	SchemaVersion    int              `json:"schema_version"`
	Seed             Seed             `json:"seed"`
	SourceDigest     string           `json:"source_digest"`
	Sources          []ManifestSource `json:"sources"`
	Target           int              `json:"target"`
	WindowDigest     string           `json:"window_digest"`
}

// ManifestSource is one ready pull request of the census reading: its repository and number,
// its final head, its ready second and how many copies of it arrive there.
type ManifestSource struct {
	Copies     int       `json:"copies"`
	Head       string    `json:"head"`
	Number     int       `json:"number"`
	ReadyAt    time.Time `json:"ready_at"`
	Repository string    `json:"repository"`
}

// ID is the source's identity, <repository>#<number>, as the remainder names it.
func (s ManifestSource) ID() string { return s.Repository + "#" + strconv.Itoa(s.Number) }

// Seed is the remainder draw's seed. The file writes it as a decimal string, since a JSON
// number above 2^53 does not survive a reader that holds numbers as doubles, as jq does; 0 is a
// seed like any other, and a manifest without one is refused rather than read as 0.
type Seed uint64

// MarshalJSON writes the seed as its decimal string.
func (s Seed) MarshalJSON() ([]byte, error) { return json.Marshal(strconv.FormatUint(uint64(s), 10)) }

// UnmarshalJSON reads the seed from its decimal string, refusing a number, a sign, a leading
// zero and a value above 2^64 − 1.
func (s *Seed) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil || strconv.FormatUint(value, 10) != text {
		return fmt.Errorf("seed %q is no decimal from 0 to 18446744073709551615", text)
	}
	*s = Seed(value)
	return nil
}

// Copy is one arrival of a manifest: copy Ordinal (k, from 1) of Source, at its ready second,
// with the identity <repository>#<number>/<k>. Drawn says the remainder draw added it: it is
// copy ⌊Target/N⌋+1 of a source the remainder drew.
type Copy struct {
	ID      string
	Source  ManifestSource
	Ordinal int
	Drawn   bool
}

// Copies is every copy of a manifest BuildManifest or ReadManifest gave, Target of them, in
// arrival order: by ready second, then repository, then number, then k. The sources are already
// in that order but for k.
func (m Manifest) Copies() []Copy {
	base := m.Target / m.N
	copies := make([]Copy, 0, m.Target)
	for _, source := range m.Sources {
		id := source.ID()
		for k := 1; k <= source.Copies; k++ {
			copies = append(copies, Copy{ID: id + "/" + strconv.Itoa(k), Source: source, Ordinal: k, Drawn: k > base})
		}
	}
	return copies
}

// BuildManifest draws the arrival manifest of census, the census reading whose bytes have the
// SHA-256 censusDigest, for target copies, recording producerRevision. It refuses, before it
// counts N: a census it does not read as valid, a row of another repository than
// census_repository among them; discovery that is not complete, with its reasons, however
// few rows the census holds; and any incomplete row, by name, since a manifest that left one out
// would understate N's arrivals. Then N is the ready rows alone, carry_in and never_ready rows
// counting for nothing, and it refuses N = 0, which has no arrival to copy, and a target below N.
// It reads no network and draws nothing but the remainder. BuildPurposeManifest is the draw of
// the target a run purpose expects.
func BuildManifest(census Census, censusDigest string, seed uint64, target int, producerRevision string) (Manifest, error) {
	ready, err := readySources(census, censusDigest)
	if err != nil {
		return Manifest{}, err
	}
	return drawManifest(census, censusDigest, ready, seed, target, producerRevision)
}

// BuildPurposeManifest draws the arrival manifest of census that a run of purpose expects
// (ValidatePopulation), refusing for every purpose what BuildManifest refuses: for capacity,
// CapacityTarget copies of the census's N ready sources; for a performance purpose, one copy of
// each of them, N in all, so its census's repository and cohort are its own and its seed draws no
// remainder, though the manifest names it. Its wire is R1's, and no member of it names the
// purpose: the run that reads it declares it.
func BuildPurposeManifest(purpose RunPurpose, census Census, censusDigest string, seed uint64, producerRevision string) (Manifest, error) {
	if err := purpose.validate(); err != nil {
		return Manifest{}, fmt.Errorf("arrival manifest: %w", err)
	}
	ready, err := readySources(census, censusDigest)
	if err != nil {
		return Manifest{}, err
	}
	return drawManifest(census, censusDigest, ready, seed, purpose.target(len(ready)), producerRevision)
}

// readySources is the ready sources of census, in its row order, once the census decides N:
// BuildManifest's refusals but the target's.
func readySources(census Census, censusDigest string) ([]ManifestSource, error) {
	if err := census.validate(); err != nil {
		return nil, fmt.Errorf("arrival manifest: %w", err)
	}
	if !inputDigest(censusDigest) {
		return nil, fmt.Errorf("arrival manifest: census digest %q is no SHA-256", censusDigest)
	}
	var refusals []string
	if census.DiscoveryStatus != DiscoveryComplete {
		reasons := make([]string, len(census.DiscoveryReasons))
		for i, reason := range census.DiscoveryReasons {
			reasons[i] = strings.TrimSpace(reason.Code + " " + reason.Repository + " " + reason.Source)
		}
		refusals = append(refusals, fmt.Sprintf("discovery is %s (%s)", census.DiscoveryStatus, strings.Join(reasons, ", ")))
	}
	ready := make([]ManifestSource, 0, len(census.Rows))
	for _, row := range census.Rows {
		switch row.Status {
		case CensusIncomplete:
			refusals = append(refusals, fmt.Sprintf("row %s is incomplete (%s)", row.ID(), *row.Reason))
		case CensusReady:
			ready = append(ready, ManifestSource{Head: *row.Head, Number: row.Number, ReadyAt: *row.ReadyAt, Repository: row.Repository})
		}
	}
	if len(refusals) > 0 {
		return nil, fmt.Errorf("arrival manifest: census reading %s does not decide N: %s", censusDigest, strings.Join(refusals, "; "))
	}
	if len(ready) == 0 {
		return nil, fmt.Errorf("arrival manifest: census reading %s has no ready row, and an empty cohort has no arrival to copy", censusDigest)
	}
	return ready, nil
}

// drawManifest is the manifest of census's N ready sources for target copies: each source has
// ⌊target/N⌋ copies, and the sources the remainder draws one more. It refuses a target below N.
func drawManifest(census Census, censusDigest string, ready []ManifestSource, seed uint64, target int, producerRevision string) (Manifest, error) {
	n := len(ready)
	if target < n {
		return Manifest{}, fmt.Errorf("arrival manifest: target %d is below N = %d ready rows, each of which arrives at least once", target, n)
	}
	slices.SortFunc(ready, compareArrivals)
	base, extra := target/n, target%n
	m := Manifest{CohortEnd: census.CohortEnd, CohortFrom: census.CohortFrom, N: n, ProducerRevision: producerRevision,
		Remainder: make([]string, 0, extra), SchemaVersion: ManifestVersion, Seed: Seed(seed), SourceDigest: censusDigest,
		Sources: ready, Target: target, WindowDigest: census.WindowDigest}
	for i := range m.Sources {
		m.Sources[i].Copies = base
	}
	for _, i := range drawRemainder(seed, n, extra) {
		m.Sources[i].Copies++
		m.Remainder = append(m.Remainder, m.Sources[i].ID())
	}
	return m, nil
}

// compareArrivals is arrival order: by ready second, then repository, then number.
func compareArrivals(a, b ManifestSource) int {
	return cmp.Or(a.ReadyAt.Compare(b.ReadyAt), strings.Compare(a.Repository, b.Repository), cmp.Compare(a.Number, b.Number))
}

// drawRemainder is the remainder draw: extra of the n sources in arrival order, drawn without
// replacement and answered by index in the order drawn. It is a forward partial Fisher–Yates
// shuffle of 0..n-1 that stops after extra swaps, swap i exchanging index i with index
// i + uniformBelow(n − i), over math/rand/v2's PCG seeded (seed, 0).
func drawRemainder(seed uint64, n, extra int) []int {
	if extra == 0 {
		return nil
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	source := rand.NewPCG(seed, 0)
	for i := range extra {
		j := i + int(uniformBelow(source, uint64(n-i)))
		order[i], order[j] = order[j], order[i]
	}
	return order[:extra]
}

// uniformBelow is a uniform draw from [0, bound), bound > 0, read from source exactly as
// math/rand/v2's Rand.IntN reads it: a power of two masks the low bits of one output, and any
// other bound takes the high word of the output times bound, drawing again while the low word
// falls below 2^64 mod bound. PCG's output is fixed by its specification, and writing the
// reduction here keeps a later Go release's Rand from changing a manifest's draw.
func uniformBelow(source *rand.PCG, bound uint64) uint64 {
	if bound&(bound-1) == 0 {
		return source.Uint64() & (bound - 1)
	}
	hi, lo := bits.Mul64(source.Uint64(), bound)
	if lo < bound {
		threshold := -bound % bound
		for lo < threshold {
			hi, lo = bits.Mul64(source.Uint64(), bound)
		}
	}
	return hi
}

// WriteManifest writes a valid arrival manifest in canonical key order through
// window.WriteFile's atomic replacement, and answers its digest and size.
func WriteManifest(path string, m Manifest) (string, int64, error) {
	if err := m.validate(); err != nil {
		return "", 0, err
	}
	return WriteDocument("arrival manifest", path, m)
}

// ReadManifest reads an arrival manifest strictly and answers it with its digest: an unknown or
// a missing member, a null, another schema_version, sources of two repositories or out of
// arrival order, copy counts the target and N do not give, and a remainder that is not the
// seed's draw are each refused. A reader of a run's inputs then holds it to the population the
// run's purpose expects (ValidatePopulation).
func ReadManifest(path string) (Manifest, string, error) {
	var m Manifest
	digest, err := readDocument("arrival manifest", path, &m)
	if err != nil {
		return Manifest{}, "", err
	}
	if err := m.validate(); err != nil {
		return Manifest{}, "", fmt.Errorf("%w (%s)", err, path)
	}
	return m, digest, nil
}

// PopulationContext is what a run's inputs declare of the arrivals the run expects: its purpose,
// the repository whose queue it plays and, where the context has one, the cohort [CohortFrom,
// CohortEnd) its arrivals were ready in. A context with no cohort leaves both zero.
type PopulationContext struct {
	Purpose    RunPurpose
	Repository string
	CohortFrom time.Time
	CohortEnd  time.Time
}

// ValidatePopulation holds an arrival manifest to the population a run's context expects, as each
// reader of a run's inputs does once ReadManifest has read it: copies of the context's own
// repository, of its cohort where it declares one, CapacityTarget of them for capacity and one of
// each of the N sources for a performance purpose. So a capacity manifest stands in for no run of
// another repository and no performance run, and a performance manifest, or a manifest of any
// other target, for no capacity run. It refuses a context that names no purpose or repository, or
// half a cohort, and a manifest ReadManifest would refuse.
func (m Manifest) ValidatePopulation(ctx PopulationContext) error {
	if err := ctx.Purpose.validate(); err != nil {
		return fmt.Errorf("arrival manifest: %w", err)
	}
	if !raw.IsRepositoryName(ctx.Repository) {
		return fmt.Errorf("arrival manifest: a %s run declares the repository %q, which is no owner/name", ctx.Purpose, ctx.Repository)
	}
	if ctx.CohortFrom.IsZero() != ctx.CohortEnd.IsZero() {
		return fmt.Errorf("arrival manifest: a %s run declares one end of a cohort and not the other", ctx.Purpose)
	}
	if err := m.validate(); err != nil {
		return err
	}
	if repository := m.Sources[0].Repository; repository != ctx.Repository {
		return fmt.Errorf("arrival manifest: its copies are of %s, and a %s run of %s takes no copy of another repository", repository, ctx.Purpose, ctx.Repository)
	}
	if !ctx.CohortFrom.IsZero() && (!m.CohortFrom.Equal(ctx.CohortFrom) || !m.CohortEnd.Equal(ctx.CohortEnd)) {
		return fmt.Errorf("arrival manifest: its cohort is [%s, %s), and the %s run's is [%s, %s)", m.CohortFrom.Format(time.RFC3339),
			m.CohortEnd.Format(time.RFC3339), ctx.Purpose, ctx.CohortFrom.Format(time.RFC3339), ctx.CohortEnd.Format(time.RFC3339))
	}
	if want := ctx.Purpose.target(m.N); m.Target != want {
		if ctx.Purpose.Performance() {
			return fmt.Errorf("arrival manifest: target %d over N = %d sources, and a %s run expects %d, one copy of each source", m.Target, m.N, ctx.Purpose, want)
		}
		return fmt.Errorf("arrival manifest: target %d over N = %d sources, and a %s run expects %d copies", m.Target, m.N, ctx.Purpose, want)
	}
	return nil
}

func (m Manifest) validate() error {
	if m.SchemaVersion != ManifestVersion {
		return fmt.Errorf("arrival manifest: schema_version %d, want %d", m.SchemaVersion, ManifestVersion)
	}
	if !inputDigest(m.WindowDigest) || !inputDigest(m.SourceDigest) {
		return errors.New("arrival manifest: window_digest and source_digest must each be a SHA-256")
	}
	if m.ProducerRevision == "" {
		return errors.New("arrival manifest: producer_revision is empty")
	}
	if !isUTC(m.CohortFrom) || !isUTC(m.CohortEnd) || !m.CohortFrom.Before(m.CohortEnd) {
		return errors.New("arrival manifest: cohort_from and cohort_end must be UTC instants, cohort_from first")
	}
	if m.N < 1 || m.Target < m.N || len(m.Sources) != m.N {
		return fmt.Errorf("arrival manifest: n %d, target %d and %d sources do not agree: 1 <= n = sources <= target", m.N, m.Target, len(m.Sources))
	}
	if m.Remainder == nil {
		return errors.New("arrival manifest: remainder is null, and a remainder that drew nothing is empty")
	}
	repository := m.Sources[0].Repository
	base := m.Target / m.N
	numbers := make(map[int]struct{}, m.N)
	for i, source := range m.Sources {
		if !raw.IsRepositoryName(source.Repository) || source.Number < 1 || !raw.IsCommitSHA(source.Head) {
			return fmt.Errorf("arrival manifest: source %d lacks its repository, number or final head", i)
		}
		if source.Repository != repository {
			return fmt.Errorf("arrival manifest: source %s is not of %s, the repository of its other sources", source.ID(), repository)
		}
		if _, repeated := numbers[source.Number]; repeated {
			return fmt.Errorf("arrival manifest: source %s appears more than once", source.ID())
		}
		numbers[source.Number] = struct{}{}
		if !isUTC(source.ReadyAt) || !isSecond(source.ReadyAt) || source.ReadyAt.Before(m.CohortFrom) || !source.ReadyAt.Before(m.CohortEnd) {
			return fmt.Errorf("arrival manifest: source %s is not ready at a whole UTC second of the cohort", source.ID())
		}
		if i > 0 && compareArrivals(m.Sources[i-1], source) >= 0 {
			return fmt.Errorf("arrival manifest: source %s follows %s: sources are in arrival order, one each", source.ID(), m.Sources[i-1].ID())
		}
	}
	drawn := drawRemainder(uint64(m.Seed), m.N, m.Target%m.N)
	if len(m.Remainder) != len(drawn) {
		return fmt.Errorf("arrival manifest: remainder holds %d sources, and %d − %d·%d is %d", len(m.Remainder), m.Target, m.N, base, len(drawn))
	}
	extra := make([]bool, m.N)
	for k, i := range drawn {
		if m.Remainder[k] != m.Sources[i].ID() {
			return fmt.Errorf("arrival manifest: remainder entry %d is %q, and seed %d draws %s", k, m.Remainder[k], m.Seed, m.Sources[i].ID())
		}
		extra[i] = true
	}
	for i, source := range m.Sources {
		want := base
		if extra[i] {
			want++
		}
		if source.Copies != want {
			return fmt.Errorf("arrival manifest: source %s has %d copies, and the target, N and the remainder give it %d", source.ID(), source.Copies, want)
		}
	}
	return nil
}
