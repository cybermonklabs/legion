//go:build simparts

package sim

import "testing"

// Native Go and the planted faults keep the unpartitioned entry points. Bazel
// runs the same cases in distinct parts with their shared binary's part flags.
func TestForkSimulationPart1(t *testing.T) { TestForkSimulation(t) }
func TestForkSimulationPart2(t *testing.T) { TestForkSimulation(t) }
func TestForkSimulationPart3(t *testing.T) { TestForkSimulation(t) }
func TestForkSimulationPart4(t *testing.T) { TestForkSimulation(t) }
func TestForkSimulationPart5(t *testing.T) { TestForkSimulation(t) }

func TestForkReplayPart1(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart2(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart3(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart4(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart5(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart6(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart7(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart8(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart9(t *testing.T)  { TestForkReplay(t) }
func TestForkReplayPart10(t *testing.T) { TestForkReplay(t) }
func TestForkReplayPart11(t *testing.T) { TestForkReplay(t) }
