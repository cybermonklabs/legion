import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { setPriority } from "node:os";
import { join } from "node:path";
import { linuxPrioritySteps, lowerCpuPriority, type PrioritySteps } from "./comparison-warm";

let warn: Mock<typeof console.warn>;
beforeEach(() => {
  warn = spyOn(console, "warn").mockImplementation(() => undefined);
});
afterEach(() => warn.mockRestore());

/** Steps over three threads that record each call; `refuse` names the threads whose step throws. */
function recordedSteps(refuse: number[] = []) {
  const calls: number[] = [];
  const steps: PrioritySteps = {
    threads: () => [11, 12, 13],
    nice(thread) {
      if (refuse.includes(thread)) throw new Error("Permission denied");
      calls.push(thread);
    },
  };
  return { steps, calls };
}

test("the warm process gives each of its threads nice 19", () => {
  const { steps, calls } = recordedSteps();
  expect(lowerCpuPriority(steps)).toBe(true);
  expect(calls).toEqual([11, 12, 13]);
  expect(warn).not.toHaveBeenCalled();
});

test("a thread that Linux refuses keeps its priority, the others still take nice 19, and one warning says so", () => {
  const { steps, calls } = recordedSteps([11, 12]);
  expect(lowerCpuPriority(steps)).toBe(false);
  expect(calls).toEqual([13]);
  expect(warn).toHaveBeenCalledTimes(1);
  expect(warn.mock.calls[0]).toEqual([
    "The Activity warm process could not lower the CPU priority of each of its threads.",
    "Permission denied",
  ]);
});

test("on Linux every thread takes nice 19, and so does a thread started afterwards", async () => {
  // In a child process: an unprivileged process cannot raise its priority again.
  const script = `
    import { readdirSync, readFileSync } from "node:fs";
    const { lowerCpuPriority } = await import(${JSON.stringify(join(import.meta.dir, "comparison-warm.ts"))});
    const nices = () => Object.fromEntries(readdirSync("/proc/self/task").map((task) => {
      const stat = readFileSync("/proc/self/task/" + task + "/stat", "utf8");
      return [task, Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[16])];
    }));
    const before = nices();
    const lowered = lowerCpuPriority();
    const after = nices();
    // A worker runs on a thread of its own; its listener keeps that thread running.
    const worker = new Worker(URL.createObjectURL(new Blob(["onmessage = () => {}; postMessage(0);"])));
    const started = Promise.withResolvers();
    worker.addEventListener("message", started.resolve, { once: true });
    await started.promise;
    console.log(JSON.stringify({ before, lowered, after, working: nices() }));
    process.exit(0);
  `;
  const child = Bun.spawn([process.execPath, "-e", script], { stdout: "pipe", stderr: "inherit" });
  const output = JSON.parse(await new Response(child.stdout).text());
  expect(await child.exited).toBe(0);
  const [before, after, working] = [output.before, output.after, output.working].map(
    (byThread: Record<string, number>) => Object.values(byThread)
  );
  const started = Object.keys(output.working).filter((thread) => !(thread in output.after));
  // Control: the runtime's helper threads exist before, at a higher priority than nice 19.
  expect(before?.length).toBeGreaterThan(1);
  expect(before?.every((nice) => nice < 19)).toBe(true);
  expect(output.lowered).toBe(true);
  expect(new Set(after)).toEqual(new Set([19]));
  expect(started.length).toBeGreaterThan(0);
  expect(new Set(working)).toEqual(new Set([19]));
});

test("on Linux a thread that has ended is skipped", () => {
  // No thread has the ID pid_max: Linux gives out IDs below it.
  const ended = Number(readFileSync("/proc/sys/kernel/pid_max", "utf8"));
  // Control: Linux reports that thread as gone.
  expect(() => setPriority(ended, 19)).toThrow(/ESRCH/);
  expect(() => linuxPrioritySteps.nice(ended)).not.toThrow();
});
