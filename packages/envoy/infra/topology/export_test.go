package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
)

var ApplyWhileMomentary = applyWhileMomentary

const MomentaryPause = momentaryPause

const ProbeSubject = probeSubject

var ListingJSON = listingJSON

func CommandWithClock(ctx context.Context, args []string, stdout, stderr io.Writer, c waitClock) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: c, configMap: topologyrecord.InCluster})
}

// FakeRecord is the record's ConfigMap in memory, whose write, as the cluster's API's update,
// lands only on the version the run read. BeforeRead and BeforeWrite run before each read and
// each write is answered, with its number from 1, as another writer between the run's calls.
type FakeRecord struct {
	Data        map[string]string
	Version     int
	Named       string
	Reads       int
	Writes      int
	attempts    int
	BeforeRead  func(f *FakeRecord, read int)
	BeforeWrite func(f *FakeRecord, write int)
}

func (f *FakeRecord) Read(context.Context) (topologyrecord.Object, error) {
	f.Reads++
	if f.BeforeRead != nil {
		f.BeforeRead(f, f.Reads)
	}
	return topologyrecord.Object{Data: maps.Clone(f.Data), Version: strconv.Itoa(f.Version)}, nil
}

func (f *FakeRecord) Write(_ context.Context, object topologyrecord.Object) error {
	f.attempts++
	if f.BeforeWrite != nil {
		f.BeforeWrite(f, f.attempts)
	}
	if object.Version != strconv.Itoa(f.Version) {
		return topologyrecord.ErrConflict
	}
	f.Data, f.Writes, f.Version = maps.Clone(object.Data), f.Writes+1, f.Version+1
	return nil
}

func CommandWithRecord(ctx context.Context, args []string, stdout, stderr io.Writer, record *FakeRecord) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: clock.Real(), configMap: func(name topologyrecord.Name) topologyrecord.ConfigMap {
		record.Named = name.String()
		return record
	}})
}

// Fixture is what a test runs the command with in place of the release's family table and the
// cluster's API: the table's rows and builders, and each ConfigMap by <namespace>/<name>, the
// record among them. A ConfigMap it does not hold reads as the API's not found.
type Fixture struct {
	Families   []staticcensus.Family
	Builders   map[string]natsgrant.Permissions
	ConfigMaps map[string]*FakeRecord
}

func (f Fixture) Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: clock.Real(), families: tableOf(f.Families, f.Builders),
		configMap: func(name topologyrecord.Name) topologyrecord.ConfigMap {
			held, ok := f.ConfigMaps[name.String()]
			if !ok {
				return absentConfigMap{name}
			}
			held.Named = name.String()
			return held
		}})
}

type absentConfigMap struct{ name topologyrecord.Name }

func (a absentConfigMap) Read(context.Context) (topologyrecord.Object, error) {
	return topologyrecord.Object{}, errors.New("read the ConfigMap " + a.name.String() + ": status 404: not found")
}

func (a absentConfigMap) Write(context.Context, topologyrecord.Object) error {
	return errors.New("update the ConfigMap " + a.name.String() + ": status 404: not found")
}

var GatedFamilies = gatedFamilies

func ShortenProbeWait(t *testing.T, wait time.Duration) {
	t.Helper()
	held := probeWait
	probeWait = wait
	t.Cleanup(func() { probeWait = held })
}

// PlantReleasedFamilies stands families and builders in for the release's own family table, the
// one Command and staticcensus.ReleasedFamilies read, until the test ends.
func PlantReleasedFamilies(t *testing.T, families []staticcensus.Family, builders map[string]natsgrant.Permissions) {
	t.Helper()
	held := releasedBuilders
	restore := staticcensus.ReplaceReleasedFamiliesForTest(families)
	releasedBuilders = builders
	t.Cleanup(func() {
		restore()
		releasedBuilders = held
	})
}

// ExpectedGrantOf is the grant the pod input env expects, "pre-cut" or "post-cut", or "" where the
// run exits without acting, read as apply reads its environment.
func ExpectedGrantOf(env map[string]string) (string, error) {
	input, err := readPodInput(func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	})
	switch {
	case err != nil:
		return "", err
	case input.expect == preCut:
		return "pre-cut", nil
	case input.expect == postCut:
		return "post-cut", nil
	}
	return "", nil
}

// WrittenRecord is the record a run leaves after its first write, with its job-hold where
// generations is not nil, and its end write over changes and err.
func WrittenRecord(runID, digest, hold string, generations map[string]int64, changes []reconcile.Change, err error) map[string]string {
	var held *topologyrecord.JobHold
	if generations != nil {
		held = &topologyrecord.JobHold{Hold: hold, RunID: runID, Generations: generations}
	}
	record := &FakeRecord{}
	run := topologyrecord.Run{ConfigMap: record, ID: runID}
	if err := run.Start(context.Background(), digest, held); err != nil {
		panic(err)
	}
	if superseded, err := run.End(context.Background(), topologyrecord.OutcomeOf(changes, err)); superseded || err != nil {
		panic(fmt.Sprintf("superseded %t: %v", superseded, err))
	}
	return record.Data
}

func NewRunID() string { return topologyrecord.NewRun(nil).ID }
