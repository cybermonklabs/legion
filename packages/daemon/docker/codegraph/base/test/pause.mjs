// The test side of lib/testhooks.mjs: environment that pauses a command at named points, a wait for a command to
// reach a point, and the release that lets it go on.
import fs from "node:fs";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { tmpdir } from "./helpers.mjs";

// A pause directory and the environment that pauses a command at each named point.
export function pauseAt(...points) {
  const dir = tmpdir("cgb-pause.");
  return {
    dir,
    env: { CODEGRAPH_BASES_TEST_PAUSE_DIR: dir, CODEGRAPH_BASES_TEST_PAUSE_AT: points.join(",") },
  };
}

// Waits until a command reaches the point, and returns its PID. Throws after timeoutMs.
export async function reached(dir, point, timeoutMs = 20_000) {
  const file = path.join(dir, `${point}.reached`);
  const deadline = Date.now() + timeoutMs;
  while (!fs.existsSync(file)) {
    if (Date.now() > deadline) throw new Error(`no command reached pause point ${point}`);
    await sleep(20);
  }
  return Number(fs.readFileSync(file, "utf8").trim());
}

export function release(dir, point) {
  fs.writeFileSync(path.join(dir, `${point}.go`), "");
}
