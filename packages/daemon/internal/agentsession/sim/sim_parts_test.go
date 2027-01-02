//go:build simparts

package sim

import "testing"

// Bazel selects one top-level test per part. Native Go runs the same groups through TestSimulation.
func TestSimulationQuint1(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint2(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint3(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint4(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint5(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint6(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint7(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint8(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint9(t *testing.T)  { testSimulationQuint(t) }
func TestSimulationQuint10(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint11(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint12(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint13(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint14(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint15(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint16(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint17(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint18(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint19(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint20(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint21(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint22(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint23(t *testing.T) { testSimulationQuint(t) }
func TestSimulationQuint24(t *testing.T) { testSimulationQuint(t) }

func TestSimulationRandom1(t *testing.T) { testSimulationRandom(t) }
func TestSimulationRandom2(t *testing.T) { testSimulationRandom(t) }
func TestSimulationRandom3(t *testing.T) { testSimulationRandom(t) }
func TestSimulationRandom4(t *testing.T) { testSimulationRandom(t) }
func TestSimulationRandom5(t *testing.T) { testSimulationRandom(t) }
func TestSimulationRandom6(t *testing.T) { testSimulationRandom(t) }

func TestSimulationSaved1(t *testing.T) { testSimulationSaved(t) }
func TestSimulationSaved2(t *testing.T) { testSimulationSaved(t) }
func TestSimulationSaved3(t *testing.T) { testSimulationSaved(t) }
func TestSimulationSaved4(t *testing.T) { testSimulationSaved(t) }

func TestSimulationSweep1(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep2(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep3(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep4(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep5(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep6(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep7(t *testing.T) { testSimulationSweep(t) }
func TestSimulationSweep8(t *testing.T) { testSimulationSweep(t) }

func TestSimulationExtensions(t *testing.T) { replayExtensions(t) }
