import { expect } from "bun:test";
import { mkdir, readdir } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { answerCachePath, openAnswerCache } from "./answer-cache";
import { experimentEntry } from "./experiment-entry.fixture";
import { start } from "./index";
import { processRow } from "./process-row";
import { childProcesses, serviceSettings } from "./service.fixture";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";

// The service writes its read model and answers file here: a busy shared disk must not set the
// time of the row.
const temp = temporaryDirectories("activity-answer-cache-service", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const warmCommand = "--surface experiment-answers";

/** The process ID of the service's warm process, or undefined while none runs. */
function warmProcess() {
  const line = childProcesses(process.pid)
    .split("\n")
    .find((row) => row.endsWith(warmCommand));
  return line === undefined ? undefined : Number(line.split(" ")[0]);
}

/** The nice value of each thread of a running process, from the 19th field of its stat lines. */
async function threadNices(pid: number) {
  const nices: number[] = [];
  for (const thread of await readdir(`/proc/${pid}/task`)) {
    // A thread that ended after the listing has no stat line left to read.
    const stat = await Bun.file(`/proc/${pid}/task/${thread}/stat`)
      .text()
      .catch(() => undefined);
    if (stat !== undefined)
      nices.push(Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[16]));
  }
  return nices;
}

processRow(
  "the service empties the answers file of an earlier start, and keeps the comparison's warm process running with every thread at the lowest CPU priority",
  async () => {
    const directory = await temp();
    // The path that the fixture's settings give the read model.
    const answers = answerCachePath(join(directory, "data", "model.sqlite"));
    await mkdir(join(directory, "data"), { recursive: true });
    const earlier = openAnswerCache(answers, "unversioned");
    earlier.keep("north", "g/0", "[1]", "[]");
    earlier.want("north", "/north");
    // Control: a process of the same revision reads the earlier start's rows.
    expect([earlier.has("north", "g/0"), earlier.wanted().length]).toEqual([true, 1]);
    earlier.close();
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    try {
      // The Experiment surface alone, whose warm process this row watches, so each child process
      // loads one surface's modules; and the warm process starts again at once, not after the
      // production wait of one second. The row keeps each count of stops in a row that the service
      // gives that wait.
      const stopsInRow: number[] = [];
      const service = await start(await serviceSettings(directory, store.url), experimentEntry, {
        backgroundRestartMs: (failures) => {
          stopsInRow.push(failures);
          return 0;
        },
      });
      try {
        await settled("the service to start serving", service.ready);
        const reopened = openAnswerCache(answers, "unversioned");
        expect([reopened.has("north", "g/0"), reopened.wanted()]).toEqual([false, []]);
        reopened.close();
        await until("the warm process to start", () => warmProcess() !== undefined);
        const first = warmProcess() ?? 0;
        // Linux's lowest CPU priority; a thread that kept the service's own value shows 0 here.
        const lowest = 19;
        await until("each thread of the warm process to lower its priority", async () => {
          const nices = await threadNices(first);
          return nices.length > 1 && nices.every((nice) => nice === lowest);
        });
        process.kill(first, "SIGKILL");
        await until("the warm process to start again", () => (warmProcess() ?? first) !== first);
        // One stop in a row, so production waits its shortest time, one second, before this start.
        expect(stopsInRow).toEqual([1]);
      } finally {
        await service.stop();
      }
    } finally {
      await store.stop(true);
    }
    expect(warmProcess()).toBeUndefined();
  }
);
