// Holds of the pod store end with their holder (lib/holds.mjs): the kill test.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { isHeld, processAlive, procStat } from "../lib/holds.mjs";
import { HERE, tmpdir } from "./helpers.mjs";

const HOLDS = path.join(HERE, "..", "lib", "holds.mjs");

// A holder in a process group of its own, as a pod step is: it takes a shared hold on file and keeps running.
async function holder(file) {
  const code = `const { lockFile } = await import(${JSON.stringify(HOLDS)});
    globalThis.hold = await lockFile(${JSON.stringify(file)}, { shared: true });
    process.stdout.write("held\\n"); setInterval(() => {}, 1000);`;
  const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
    detached: true,
    stdio: ["ignore", "pipe", "inherit"],
  });
  await new Promise((resolve, reject) => {
    child.stdout.on("data", (d) => String(d).includes("held") && resolve());
    child.on("close", () => reject(new Error("the holder ended before it held")));
  });
  return child;
}

async function until(predicate, ms = 5000) {
  const deadline = Date.now() + ms;
  while (!predicate()) {
    if (Date.now() > deadline) return false;
    await sleep(20);
  }
  return true;
}

function killGroup(pgid) {
  try {
    process.kill(-pgid, "SIGKILL");
  } catch {}
}

test("a hold ends when its holder dies, by SIGKILL or by a kill of its process group, and a paused holder keeps it", async () => {
  const dir = tmpdir("cgb-holds.");
  const file = path.join(dir, "base.lock");
  assert.equal(isHeld(file), false, "CONTROL: nobody holds a new file");
  const alone = await holder(file);
  const group = await holder(path.join(dir, "other.lock"));
  try {
    assert.equal(isHeld(file), true, "the holder holds");
    const start = procStat(alone.pid).startTicks;
    assert.equal(processAlive(alone.pid, start), true);
    assert.equal(processAlive(alone.pid, "1"), false, "another start time is another process");

    process.kill(alone.pid, "SIGSTOP");
    await sleep(300);
    assert.equal(isHeld(file), true, "a paused holder keeps its hold");
    process.kill(alone.pid, "SIGKILL");
    assert.ok(await until(() => !isHeld(file)), "the hold ends when the holder alone is killed");
    assert.ok(await until(() => !processAlive(alone.pid, start)), "and the holder reads as dead");

    assert.equal(isHeld(path.join(dir, "other.lock")), true);
    killGroup(group.pid);
    assert.ok(
      await until(() => !isHeld(path.join(dir, "other.lock"))),
      "the hold ends when the holder's process group is killed"
    );
  } finally {
    killGroup(alone.pid);
    killGroup(group.pid);
  }
});
