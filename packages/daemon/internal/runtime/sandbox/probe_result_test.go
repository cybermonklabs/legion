package sandbox

import (
	"strings"
	"testing"
)

func TestVirtualProbeRequiresOneCompleteResult(t *testing.T) {
	t.Parallel()

	const old = "probe-image: OK (/opt/omp/bin/omp) session-storage=skipped agent-models=resolved capabilities=checked model-fallback=off omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken"
	const marked = "probe-image: OK (/opt/omp/bin/omp) session-storage=skipped agent-models=resolved capabilities=checked model-fallback=off omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken vwsd=runnable"
	const incomplete = "probe-image: OK (unrelated) session-storage=skipped omp-resume-in-cwd=taken vwsd=runnable"
	const pathFields = "probe-image: OK (/opt/omp/bin/omp agent-models=resolved capabilities=checked wrapper) session-storage=skipped omp-resume-in-cwd=taken vwsd=runnable"
	const suffix = ") session-storage=skipped agent-models=resolved capabilities=checked model-fallback=off omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken"
	conflict := strings.Replace(marked, "model-fallback=off", "model-fallback=on", 1)
	for _, tc := range []struct {
		name, log string
		wantPass  bool
	}{
		{name: "canonical marked result", log: marked, wantPass: true},
		{name: "plain old result", log: old},
		{name: "incomplete marked line alone", log: incomplete},
		{name: "incomplete marked line before old result", log: incomplete + "\n" + old},
		{name: "marked line before old result", log: marked + "\n" + old},
		{name: "old line before marked result", log: old + "\n" + marked},
		{name: "existing check fields inside the path", log: pathFields},
		{name: "identical results", log: marked + "\n" + marked},
		{name: "conflicting result after the correct one", log: marked + "\n" + conflict},
		{name: "conflicting result before the correct one", log: conflict + "\n" + marked},
		{name: "bare label beside a valid result", log: marked + "\nprobe-image: OK"},
		{name: "a result of an earlier release beside a valid result", log: lineBeforeTheResumeMark + "\n" + marked},
		{name: "missing model fallback", log: strings.Replace(marked, " model-fallback=off", "", 1)},
		{name: "reordered observations", log: strings.Replace(marked, "agent-models=resolved capabilities=checked", "capabilities=checked agent-models=resolved", 1)},
		{name: "leading whitespace", log: " " + marked},
		{name: "legacy multiline path", log: "probe-image: OK (/first\n" + marked + "\nlast" + suffix},
		{name: "detached suffix", log: marked + "\nlast" + suffix},
		{name: "detached fields without a path", log: marked + "\n" + strings.TrimPrefix(suffix, ") ")},
		{name: "warns before and after the result", log: "warning: agent-models=skipped vwsd=runnable\n" + marked + "\nother warning", wantPass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newProbeRig(t, nil, withOptions(func(o *Options) {
				o.Sandbox = virtualSandbox(testVirtual())
			})).succeeds(tc.log)
			err := g.probe(probeOptions(t))
			if tc.wantPass && err != nil {
				t.Fatalf("ProbeImage refused a single complete result: %v", err)
			}
			if !tc.wantPass && err == nil {
				t.Fatalf("ProbeImage accepted without one complete marked result: %q", tc.log)
			}
		})
	}
}

func TestProbeImageRequiresOneOrderedNATSCompanion(t *testing.T) {
	t.Parallel()
	const user = "UDAEMONSUSERPUBLICKEY"
	const matching = "probe-image: nats-nkey-user=" + user + "\n"
	const other = "probe-image: nats-nkey-user=UANOTHERUSERPUBLICKEY\n"
	const malformed = "probe-image: nats-nkey-user=not a key\n"
	ok := okLine() + "\n"
	for _, tc := range []struct {
		name, log, want string
		configured      bool
	}{
		{name: "matching", log: matching + ok, configured: true},
		{name: "absent without user configured", log: ok},
		{name: "missing", log: ok, configured: true, want: "named no nkey user"},
		{name: "mismatched", log: other + ok, configured: true, want: "put that seed in that key"},
		{name: "duplicate identical", log: matching + matching + ok, configured: true, want: "nats-nkey-user"},
		{name: "conflicting second line", log: matching + other + ok, configured: true, want: "nats-nkey-user"},
		{name: "malformed", log: malformed + ok, want: "nats-nkey-user"},
		{name: "malformed before matching", log: malformed + matching + ok, configured: true, want: "nats-nkey-user"},
		{name: "after result", log: ok + matching, configured: true, want: "nats-nkey-user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newProbeRig(t, nil, withOptions(func(o *Options) {
				if tc.configured {
					o.LaunchSecrets = append(o.LaunchSecrets, "NATS_NKEY_SEED")
					o.ProvidersSecrets, o.NATSUser = []string{"NATS_NKEY_SEED"}, user
				}
			})).succeeds(tc.log)
			err := g.probe(probeOptions(t))
			if tc.want != "" {
				wantContains(t, err, tc.want)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
