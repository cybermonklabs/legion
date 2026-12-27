package topology

import (
	"context"
	"errors"
	"io"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
)

var ApplyWhileMomentary = applyWhileMomentary

const MomentaryPause = momentaryPause

const ProbeSubject = probeSubject

var ErrConflict = errConflict

var ListingJSON = listingJSON

func CommandWithClock(ctx context.Context, args []string, stdout, stderr io.Writer, c waitClock) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: c, configMap: inClusterConfigMap})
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

func (f *FakeRecord) read(context.Context) (recordObject, error) {
	f.Reads++
	if f.BeforeRead != nil {
		f.BeforeRead(f, f.Reads)
	}
	return recordObject{data: maps.Clone(f.Data), version: strconv.Itoa(f.Version)}, nil
}

func (f *FakeRecord) write(_ context.Context, object recordObject) error {
	f.attempts++
	if f.BeforeWrite != nil {
		f.BeforeWrite(f, f.attempts)
	}
	if object.version != strconv.Itoa(f.Version) {
		return errConflict
	}
	f.Data, f.Writes, f.Version = maps.Clone(object.data), f.Writes+1, f.Version+1
	return nil
}

func CommandWithRecord(ctx context.Context, args []string, stdout, stderr io.Writer, record *FakeRecord) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: clock.Real(), configMap: func(name configMapName) configMaps {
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
	return f.CommandWithClock(ctx, args, stdout, stderr, &fixtureClock{Fake: clocktest.New(time.Now())})
}

func (f Fixture) CommandWithClock(ctx context.Context, args []string, stdout, stderr io.Writer, c waitClock) int {
	return run(ctx, args, stdout, stderr, surroundings{clock: c, families: tableOf(f.Families, f.Builders),
		configMap: func(name configMapName) configMaps {
			held, ok := f.ConfigMaps[name.String()]
			if !ok {
				return absentConfigMap{name}
			}
			held.Named = name.String()
			return held
		}})
}

type fixtureClock struct {
	*clocktest.Fake
}

func (c *fixtureClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

type absentConfigMap struct{ name configMapName }

func (a absentConfigMap) read(context.Context) (recordObject, error) {
	return recordObject{}, errors.New("read the ConfigMap " + a.name.String() + ": status 404: not found")
}

func (a absentConfigMap) write(context.Context, recordObject) error {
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
	var held *jobHold
	if generations != nil {
		held = &jobHold{Hold: hold, RunID: runID, Generations: generations}
	}
	return endData(startData(nil, runID, digest, held), outcomeOf(changes, err))
}

var NewRunID = newRunID

type ClusterRecord struct {
	client *clusterConfigMap
	last   recordObject
}

func NewClusterRecord(namespace, name, host, port, tokenFile, caFile string) *ClusterRecord {
	env := map[string]string{"KUBERNETES_SERVICE_HOST": host, "KUBERNETES_SERVICE_PORT": port}
	return &ClusterRecord{client: &clusterConfigMap{name: configMapName{namespace, name}, getenv: func(key string) string { return env[key] },
		tokenFile: tokenFile, caFile: caFile}}
}

func (c *ClusterRecord) Read(ctx context.Context) (map[string]string, error) {
	object, err := c.client.read(ctx)
	c.last = object
	return object.data, err
}

func (c *ClusterRecord) Write(ctx context.Context, data map[string]string) error {
	object := c.last
	object.data = data
	return c.client.write(ctx, object)
}
