import { type Draw, faultPlays, nameOf, type Play, readRuns } from "./data";
import { judgeOf } from "./judge";
import { playRun } from "./play";
import { startRightClient } from "./right-client";

const DRAWS: readonly Draw[] = ["shortest", "longest"];

async function main(slice: string, isAll: boolean): Promise<void> {
  const [part, parts] = slice.split("/").map(Number);
  if (!part || !parts || part > parts) throw new Error(`${slice} names no part, such as 3/8`);
  const runs = readRuns();
  const began = performance.now();
  let [index, played, found, left] = [0, 0, 0, 0];
  const isMine = () => index++ % parts === part - 1;
  const judge = (play: Play) => playRun(runs, play, startRightClient, judgeOf());
  const tell = (play: Play, { findings }: Awaited<ReturnType<typeof judge>>) => {
    played += 1;
    const [first] = findings;
    if (first === undefined) return;
    found += 1;
    console.log(`${nameOf(play)}: ${first.statement}, ${first.half}: ${first.text}`);
  };
  for (const script of runs.scripts) {
    for (const draw of DRAWS) {
      const plain = { script, draw };
      const outcome = await judge(plain);
      if (isMine()) tell(plain, outcome);
      for (const play of faultPlays(runs, script, draw, outcome.reached)) {
        const { target, nth } = play.fault;
        if (!isAll && target === "heartbeat" && outcome.quietHeartbeats.has(nth)) left += 1;
        else if (isMine()) tell(play, await judge(play));
      }
    }
  }
  const seconds = ((performance.now() - began) / 1_000).toFixed(1);
  console.log(
    `${played} of ${index} plays in ${seconds} s, ${found} with findings. ${left} more, at quiet heartbeats, are left out.`
  );
  if (found > 0) process.exitCode = 1;
}

const [slice = "1/1", which] = process.argv.slice(2);
await main(slice, which === "all");
