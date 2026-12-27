package api

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const servingSeriesSetting = "DISPATCH_FIRST_SERVING_SERIES"

const servingSeriesStep = 5 * time.Second

type servingSample struct {
	AtSeconds int                  `json:"at_seconds"`
	Series    []servingSampleValue `json:"series"`
}

type servingSampleValue struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Value  float64           `json:"value"`
}

type servingSeries struct {
	path  string
	head  string
	cases map[string][]servingSample
	lines map[string][]string
}

func newServingSeries(t *testing.T) *servingSeries {
	t.Helper()
	path := os.Getenv(servingSeriesSetting)
	if path == "" {
		return nil
	}
	revision, err := exec.Command("git", "rev-parse", "HEAD").Output()
	require.NoError(t, err, "read the head that %s names", servingSeriesSetting)
	s := &servingSeries{path: path, head: strings.TrimSpace(string(revision)), cases: map[string][]servingSample{}, lines: map[string][]string{}}
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{40}$`), s.head)

	started := time.Now()
	dispatch := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-dispatch", Dir: "../../../cmd/dispatch", Flags: []string{"-ldflags", "-X main.buildCommit=" + s.head},
	})
	t.Logf("the build of envoy-dispatch took %s", time.Since(started).Round(time.Millisecond))
	for name, build := range map[string]func(){
		"the listener":         func() { listenertest.Binary(t, listenertest.Build{}) },
		"catch-up":             func() { shippedCatchup.binary(t) },
		"catch-up's test form": func() { nativeCatchup.binary(t) },
	} {
		started := time.Now()
		build()
		t.Logf("the build of %s took %s", name, time.Since(started).Round(time.Millisecond))
	}
	s.writeSubcommands(t, dispatch)
	return s
}

func (s *servingSeries) writeSubcommands(t *testing.T, dispatch string) {
	t.Helper()
	output, err := exec.Command(dispatch, "no-such-subcommand").CombinedOutput()
	require.Error(t, err, "an unknown subcommand was taken: %s", output)
	_, listed, found := strings.Cut(string(output), "the subcommands are ")
	require.True(t, found, "%s", output)
	listed, _, found = strings.Cut(listed, ", and envoy-dispatch with no argument serves")
	require.True(t, found, "%s", output)
	s.replace(t, "envoy-dispatch-subcommands.txt", []byte("# legion head "+s.head+"\n"+strings.Join(strings.Split(listed, ", "), "\n")+"\n"))
}

func (s *servingSeries) replace(t *testing.T, name string, content []byte) {
	t.Helper()
	path := filepath.Join(filepath.Dir(s.path), name)
	require.NoError(t, os.WriteFile(path+".partial", content, 0o644))
	require.NoError(t, os.Rename(path+".partial", path))
}

func (s *servingSeries) write(t *testing.T) {
	t.Helper()
	series, err := json.Marshal(map[string]any{"legion_head": s.head, "step_seconds": int(servingSeriesStep / time.Second), "cases": s.cases})
	require.NoError(t, err)
	s.replace(t, filepath.Base(s.path), series)
	lines, err := json.Marshal(map[string]any{"legion_head": s.head, "cases": s.lines})
	require.NoError(t, err)
	s.replace(t, "dispatch-log-lines.json", lines)
}

func (s *servingSeries) sample(t *testing.T, name string, f *servingFrame) {
	t.Helper()
	if s == nil {
		return
	}
	registry, first := f.registry, time.Now()
	samples := []servingSample{{Series: servingSeriesOf(t, registry)}}
	testwait.Span(t, servingSeriesStep, "the reader of the series drops each first point, so a second point at 0 must stand before the case acts")
	samples = append(samples, servingSample{AtSeconds: int(servingSeriesStep / time.Second), Series: servingSeriesOf(t, registry)})
	for _, sample := range samples {
		for _, series := range sample.Series {
			require.Zero(t, series.Value, "%s %v before the case's first action", series.Name, series.Labels)
		}
	}
	ended, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for step := 2; ; step++ {
			<-time.After(time.Until(first.Add(time.Duration(step) * servingSeriesStep)))
			last := false
			select {
			case <-ended:
				last = true
			default:
			}
			samples = append(samples, servingSample{AtSeconds: step * int(servingSeriesStep/time.Second), Series: servingSeriesOf(t, registry)})
			if last {
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(ended)
		<-stopped
		s.cases[name] = samples
		s.lines[name] = strings.Split(strings.TrimSuffix(f.logs.String(), "\n"), "\n")
		s.write(t)
	})
}

var servingLabelForm = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="([^"]*)"`)

func servingSeriesOf(t *testing.T, registry *metrics.Registry) []servingSampleValue {
	var values []servingSampleValue
	for _, name := range []string{removalUnavailableMetric, removalsOverdueMetric, removalsRefusedMetric} {
		for line := range strings.Lines(string(registry.Text(name))) {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			series, number, _ := strings.Cut(line[strings.LastIndex(line, "}")+1:], " ")
			value, err := strconv.ParseFloat(number, 64)
			if err != nil {
				t.Errorf("read the series %q: %v", line, err)
				continue
			}
			labels := map[string]string{}
			for _, label := range servingLabelForm.FindAllStringSubmatch(line, -1) {
				labels[label[1]] = label[2]
			}
			if series == "" {
				series, _, _ = strings.Cut(line, "{")
			}
			values = append(values, servingSampleValue{Name: series, Labels: labels, Value: value})
		}
	}
	return values
}
