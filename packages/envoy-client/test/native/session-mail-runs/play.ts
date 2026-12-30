import type { StartSessionRunClient } from "./client";
import { ms } from "./clock";
import type { Play, Runs } from "./data";
import type { MakeJudge } from "./judging";
import { Player } from "./player";
import type { Outcome, PlayOptions } from "./program";
import { schedule } from "./steps";

/** Plays one run to its end. Nothing in it waits for real, and the same run gives the same events. */
export async function playRun(
  runs: Runs,
  play: Play,
  start: StartSessionRunClient,
  makeJudge: MakeJudge,
  options: PlayOptions = {}
): Promise<Outcome> {
  const player = new Player(runs, play, start, makeJudge, options);
  schedule(player);
  const quiet = ms(runs.quiet_for);
  for (let end = 0; end < player.lastAt + quiet; ) {
    end = player.lastAt + quiet;
    await player.clock.runUntil(end);
  }
  player.tell({ kind: "finish" });
  return player.outcome();
}
