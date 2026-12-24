import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { openModel, openReadModel } from "./model";
import type { Sources } from "./sources/types";
import { superviseWriter } from "./writer-process";

// The writer migrates and publishes a SQLite file, so a busy shared disk would set the row's time.
const temp = temporaryDirectories("activity-writer", { root: memoryRoot({ need: 1024 * 1024 }) });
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
