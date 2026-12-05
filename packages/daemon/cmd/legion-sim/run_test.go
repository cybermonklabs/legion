package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// `legion-sim run --models <fit>` takes every length and every outcome of the work from models
// fitted on other windows, as a forecast's own run does, in place of the window's own record:
// the output names each distribution it drew from, and a run with no models names none.
func TestLegionSimRunTakesItsLengthsFromTheModels(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	models := filepath.Join(t.TempDir(), "models.json")
	runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo,
		"--out", models, "--commit", "abc1234")

	drawn := runLegionSim(t, binary, "run", "--window", windowThree, "--models", models, "--seeds", "1-3")
	own := runLegionSim(t, binary, "run", "--window", windowThree, "--seeds", "1-3")
	if !strings.Contains(drawn, "drawn from:") {
		t.Errorf("`legion-sim run --models` names no distribution it drew a length from:\n%s", drawn)
	}
	if strings.Contains(own, "drawn from:") {
		t.Errorf("`legion-sim run` with no models drew a length from a model:\n%s", own)
	}
	if drawn == own {
		t.Error("`legion-sim run --models` gave what the window's own lengths give, so the models moved nothing")
	}
}

// `--seeds` names the seeds a run makes: a range that ends at the largest whole number ends,
// a range of more seeds than one run makes is refused by the bound its help names, and a seed
// named twice is refused, since a run of one seed twice weighs it twice in every mean.
func TestLegionSimRunRefusesSeedsItCannotRun(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, row := range []struct {
		name  string
		seeds string
		says  string
	}{
		{
			name:  "a range of more seeds than one run makes",
			seeds: "1-18446744073709551615",
			says:  "10000",
		},
		{
			name:  "a seed named twice",
			seeds: "1,1",
			says:  "twice",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out, code := runLegionSimFailing(t, binary, "run",
				"--window", filepath.Join("testdata", "window.json"), "--seeds", row.seeds)
			if code != 2 || !strings.Contains(out, row.says) {
				t.Errorf("`legion-sim run --seeds %s` exited %d saying\n%s\nwant 2 and a refusal naming %q",
					row.seeds, code, out, row.says)
			}
		})
	}
	help := runLegionSim(t, binary, "run", "--help")
	if !strings.Contains(help, "10000") {
		t.Errorf("`legion-sim run --help` names no bound on --seeds:\n%s", help)
	}
}

// The largest seed a range may end at runs, and the run ends: the counter of the range does not
// go round.
func TestLegionSimRunsTheLargestSeed(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	out := runLegionSim(t, binary, "run", "--window", filepath.Join("testdata", "window.json"),
		"--seeds", "18446744073709551614-18446744073709551615")
	if !strings.Contains(out, "seeds: 18446744073709551614-18446744073709551615") {
		t.Errorf("`legion-sim run` over the two largest seeds printed\n%s\nwant both named", out)
	}
}
