package launcher

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/testdbcost"
)

func TestAnUnchangedServerKeepsItsReadingWindowAfterADiagnosticFailure(t *testing.T) {
	// Not parallel: the synthetic readings stay in a private DATABASE_COST_DIR, never Divert.
	const original, replacement = "own:original", "own:replacement"
	type reading struct {
		server string
		read   testdbcost.Counters
	}
	type recorded struct {
		Server  string              `json:"server"`
		Phase   string              `json:"phase"`
		Reading testdbcost.Counters `json:"reading"`
	}
	initial := testdbcost.Counters{InstanceID: "original", NumRequested: 3, ReadStart: 1, ReadEnd: 2}
	prior := reading{original, testdbcost.Counters{InstanceID: "original", NumRequested: 5, ReadStart: 3, ReadEnd: 4}}
	same := reading{original, testdbcost.Counters{InstanceID: "original", NumRequested: 7, ReadStart: 5, ReadEnd: 6}}
	changed := reading{replacement, testdbcost.Counters{InstanceID: "replacement", NumRequested: 11, ReadStart: 5, ReadEnd: 6}}
	failed := reading{"own:unread", testdbcost.Counters{Unread: testdbcost.UnreadTimeout, ReadStart: 3, ReadEnd: 4}}
	refused := reading{"own:unread", testdbcost.Counters{Unread: testdbcost.UnreadConnectFailed, ReadStart: 3, ReadEnd: 4}}
	unread := reading{"own:unread", testdbcost.Counters{Unread: testdbcost.UnreadConnectFailed, ReadStart: 5, ReadEnd: 6}}
	for _, c := range []struct {
		name        string
		pre, post   reading
		serving     string
		transitions []recorded
	}{
		{name: "same instance after timeout", pre: failed, post: same, serving: original},
		{name: "same instance after refused connection", pre: refused, post: same, serving: original},
		{name: "replacement", pre: prior, post: changed, serving: replacement, transitions: []recorded{
			{original, "after", prior.read}, {replacement, "before", changed.read},
		}},
		{name: "replacement after failed diagnostic", pre: failed, post: changed, serving: replacement, transitions: []recorded{
			{original, "after", failed.read}, {replacement, "before", changed.read},
		}},
		{name: "unread server", pre: prior, post: unread, transitions: []recorded{{original, "after", prior.read}}},
		{name: "unread server after failed diagnostic", pre: failed, post: unread, transitions: []recorded{{original, "after", failed.read}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DATABASE_COST_DIR", dir)
			t.Setenv("RUNNER_TEMP", "")
			load := func() []recorded {
				t.Helper()
				files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				var lines []recorded
				for _, file := range files {
					data, err := os.Open(file)
					if err != nil {
						t.Fatal(err)
					}
					defer data.Close()
					decoder := json.NewDecoder(data)
					for {
						var line struct {
							Test, Kind, Key string
							Error           bool
							Attrs           recorded
						}
						if err := decoder.Decode(&line); err == io.EOF {
							break
						} else if err != nil {
							t.Fatal(err)
						}
						if line.Test != t.Name() || line.Kind != "server_reading" || line.Key != "own_server" || line.Error != (line.Attrs.Reading.Unread != "") {
							t.Fatalf("unexpected reading record: %+v", line)
						}
						lines = append(lines, line.Attrs)
					}
				}
				return lines
			}
			samples := []reading{c.pre, c.post}
			final := testdbcost.Counters{InstanceID: "original", NumRequested: 13, ReadStart: 7, ReadEnd: 8}
			if c.serving == replacement {
				final.InstanceID = "replacement"
			}
			if c.serving != "" {
				samples = append(samples, reading{c.serving, final})
			}
			reads := 0
			r := &pgDiskRig{t: t, instanceID: original, read: func(string) (string, testdbcost.Counters) {
				if reads >= len(samples) {
					t.Fatal("the rig took an extra reading")
				}
				sample := samples[reads]
				reads++
				return sample.server, sample.read
			}}
			testdbcost.ServerReading(t, original, "before", initial)
			calls := 0
			r.aroundServerChange(func() {
				calls++
				if reads != 1 || r.server() != original {
					t.Fatalf("fn ran after %d readings with server %q", reads, r.server())
				}
			})
			if calls != 1 || reads != 2 || r.server() != c.serving {
				t.Fatalf("fn calls %d, readings %d, serving %q; want 1, 2, %q", calls, reads, r.server(), c.serving)
			}
			want := append([]recorded{{original, "before", initial}}, c.transitions...)
			if got := load(); !reflect.DeepEqual(got, want) {
				t.Fatalf("server transitions = %+v, want %+v", got, want)
			}
			r.endReading()
			r.endReading()
			if reads != len(samples) || r.server() != "" {
				t.Fatalf("cleanup took %d readings, want %d, and left server %q", reads, len(samples), r.server())
			}
			if c.serving != "" {
				want = append(want, recorded{c.serving, "after", final})
			}
			if got := load(); !reflect.DeepEqual(got, want) {
				t.Fatalf("completed windows = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("recorder off", func(t *testing.T) {
		t.Setenv("DATABASE_COST_DIR", "")
		t.Setenv("RUNNER_TEMP", "")
		r := &pgDiskRig{t: t, instanceID: original, read: func(string) (string, testdbcost.Counters) {
			t.Fatal("the disabled recorder took a reading")
			return "", testdbcost.Counters{}
		}}
		calls := 0
		r.aroundServerChange(func() { calls++ })
		r.endReading()
		if calls != 1 || r.server() != original {
			t.Fatalf("disabled recorder ran fn %d times and left server %q", calls, r.server())
		}
	})
}
