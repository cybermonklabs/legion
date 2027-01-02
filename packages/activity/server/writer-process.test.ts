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
// row: a removal starts a process, and one after each row took much of this file's time.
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
        const child = Bun.spawn({
          cmd: [
            process.execPath,
            "-e",
            starts === 1 ? "process.exit(17)" : "await Bun.stdin.text()",
          ],
          stdin: "pipe",
          stdout: "ignore",
          stderr: "ignore",
        });
        if (starts === 2) replacement.resolve();
        return child;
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
  const cases = [
    { command: "process.exit(0)", recorded: false },
    { command: "process.kill(process.pid, 'SIGKILL')", recorded: true },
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
            // The service's stop arrives after the supervisor handled the first exit.
            if (starts === 2) lifetime.abort();
            return Bun.spawn({
              cmd: [process.execPath, "-e", starts === 1 ? command : "await Bun.stdin.text()"],
              stdin: "pipe",
              stdout: "ignore",
              stderr: "ignore",
            });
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
