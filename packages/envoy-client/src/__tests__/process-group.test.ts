import { afterAll, expect, setDefaultTimeout, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { timeLeft } from "@legion/test-fixtures/wait";
import { killGroup } from "../process-group";

setDefaultTimeout(HANG_GUARD_MS);

const WAIT_MODULE = Bun.resolveSync("@legion/test-fixtures/wait", import.meta.dir);

const scratch = mkdtempSync(path.join(tmpdir(), "process-group-"));
afterAll(() => rmSync(scratch, { recursive: true, force: true }));

test("a watched command spawned without a group of its own kills nothing of its caller's", async () => {
  useRowGuard(20_000);
  const proofDeadline = String(Date.now() + timeLeft());
  const caller = `
import { readdirSync, readFileSync } from "node:fs";
import { until } from ${JSON.stringify(WAIT_MODULE)};
import { groupWatchedBy } from ${JSON.stringify(path.resolve(import.meta.dir, "../process-group.ts"))};
/** How many live processes other than this one are in its group, which it leads: each /proc name
 *  once, since gVisor's /proc can list a pid twice (google/gvisor#15504). */
const others = () => {
  let live = 0;
  for (const entry of new Set(readdirSync("/proc"))) {
    if (!/^[0-9]+$/.test(entry) || Number(entry) === process.pid) continue;
    let stat;
    try {
      stat = readFileSync("/proc/" + entry + "/stat", "utf-8");
    } catch {
      continue; // Gone since the directory was read.
    }
    // "pid (comm) state ppid pgrp ...": comm can hold spaces and parentheses, so the fields are
    // read after its last ")".
    const [state, , group] = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    if (Number(group) === process.pid && state !== "Z") live += 1;
  }
  return live;
};
const child = Bun.spawn(groupWatchedBy(["/bin/sh", "-c", "exit 0"]), {
  stdin: "pipe",
  stdout: "ignore",
  stderr: "ignore",
});
await child.exited;
void child.stdin.end();
await until("watched child process group to exit", () => others() === 0);
console.log("caller survived");
`;
  const run = Bun.spawn([process.execPath, "-e", caller], {
    cwd: scratch,
    env: { PATH: process.env.PATH ?? "", LEGION_PROOF_DEADLINE_MS: proofDeadline },
    stdout: "pipe",
    stderr: "pipe",
    detached: true,
  });
  try {
    const [out, err] = await Promise.all([
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
      run.exited,
    ]);
    expect(run.signalCode).toBeNull();
    expect(out, err).toBe("caller survived\n");
  } finally {
    killGroup(run.pid);
  }
}, 20_000);
