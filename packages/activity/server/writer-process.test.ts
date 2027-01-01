import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { openModel, openReadModel } from "./model";
import type { Sources } from "./sources/types";
import { superviseWriter } from "./writer-process";

// The writer migrates and publishes a SQLite file, so a busy shared disk would set the row's time.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const tempRoot = temporaryDirectory("activity-writer", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const temp = (suffix?: string) => mkdtempSync(join(tempRoot, `${suffix ?? "row"}-`));
const empty: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

test("an unexpected writer exit keeps the saved generation, reports failure, and starts a replacement", async () => {
  const path = join(await temp(), "model.sqlite");
  const model = openModel(path);
  const lifetime = new AbortController();
  const before = await model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, lifetime.signal);
  model.close();
  const reader = openReadModel(path);
  let starts = 0;
  const replacement = Promise.withResolvers<void>();
  const supervised = superviseWriter(
    {
      database: path,
      retryMs: 0,
      spawn() {
        starts++;
        // The supervisor sees only how a child ends, so a shell's exit stands in for the writer's
        // crash. The replacement only has to exist until the row stops the supervisor.
        if (starts === 1)
          return Bun.spawn({
            cmd: ["/bin/sh", "-c", "exit 17"],
            stdin: "ignore",
            stdout: "ignore",
            stderr: "ignore",
          });
        replacement.resolve();
        const ended = Promise.withResolvers<number>();
        return { exited: ended.promise, kill: () => ended.resolve(143) };
      },
    },
    lifetime.signal
  );
  try {
    await replacement.promise;
    const after = reader.current();
    expect(after?.id).toBe(before.id);
    expect(after?.refreshError).toBeTruthy();
  } finally {
    lifetime.abort();
    await supervised;
    reader.close();
  }
  expect(starts).toBe(2);
});

test("a writer that exits 0, as it does after a stop request, records no failure; a killed one does", async () => {
  // The supervisor sees only how each child ends, so a shell stands in for the writer: it starts in
  // milliseconds, where a second Bun process takes most of a second on a loaded machine. A shell's
  // start and end still wait for a loaded machine, so only the first start of each case, whose end
  // the row checks, is a process.
  const cases = [
    { command: "exit 0", recorded: false },
    { command: "kill -KILL $$", recorded: true },
  ];
  for (const { command, recorded } of cases) {
    const path = join(await temp(), "model.sqlite");
    openModel(path).close();
    const lifetime = new AbortController();
    const stops: string[] = [];
    let starts = 0;
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      await superviseWriter(
        {
          database: path,
          retryMs: 0,
          spawn() {
            starts++;
            if (starts === 1)
              return Bun.spawn({
                cmd: ["/bin/sh", "-c", command],
                stdin: "pipe",
                stdout: "ignore",
                stderr: "ignore",
              });
            // The service's stop arrives after the supervisor handled the first exit. The second
            // writer only has to end when the supervisor asks, as a real one does on SIGTERM.
            lifetime.abort();
            const ended = Promise.withResolvers<number>();
            return { exited: ended.promise, kill: () => ended.resolve(143) };
          },
          onStop: (reason) => stops.push(reason),
        },
        lifetime.signal
      );
    } finally {
      errors.mockRestore();
    }
    const reader = openReadModel(path, { preload: false });
    try {
      expect([command, reader.failure() !== null]).toEqual([command, recorded]);
    } finally {
      reader.close();
    }
    expect([command, stops.length]).toEqual([command, recorded ? 1 : 0]);
  }
});
