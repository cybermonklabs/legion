import { expect } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { processRowWithSetup } from "../process-row";
import { NativeReads } from "./native-reads";

const temporary = temporaryDirectories("activity-sql-controls", { root: bunModuleRoot() });
const fixture = join(import.meta.dir, "testdata", "sql-controls-tq.ts");
const quoted = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;

// The reads run in this process. Starting sql-controls.ts as a command (Bun, then its import
// graph) is not what the row checks, and on a loaded host it was up to half of the setup's time.
processRowWithSetup(
  "the native SQL reads reap a child that ignores SIGTERM after an engine error",
  async () => {
    const cwd = temporary();
    const tq = join(cwd, "tq");
    // The reads' children start in this process's directory; the stand-in works in the row's.
    await writeFile(
      tq,
      `#!/bin/sh\ncd ${quoted(cwd)} && exec ${quoted(process.execPath)} ${quoted(fixture)} "$@"\n`
    );
    await chmod(tq, 0o755);
    const reads = new NativeReads([tq, "sql", "--format", "JSONEachRow"]);
    // As in the controls' workload, an error ends the `await using` scope, which stops each read
    // still running.
    let ended = false;
    const finished = (async () => {
      await using scope = reads;
      await Promise.all([
        scope.read("SELECT 'resists SIGTERM'"),
        scope.read("SELECT 'engine error'"),
      ]);
    })().then(
      () => undefined,
      (error: unknown) => error
    );
    void finished.then(() => {
      ended = true;
    });
    const stop = async () => {
      await reads.close();
      await finished;
    };
    const ready = join(cwd, "ready");
    try {
      await until("the resistant SQL child to arm", async () => {
        if (ended) throw new Error(`The reads ended before the child armed: ${await finished}`);
        return Bun.file(ready).exists();
      });
      const pid = await readFile(ready, "utf8");
      return { cwd, finished, pid, stop };
    } catch (error) {
      await stop();
      throw error;
    }
  },
  async ({ cwd, finished, pid }) => {
    await writeFile(join(cwd, "fail"), "");
    const error = await settled("the native SQL reads to end after the engine error", finished);
    expect(error).toBeInstanceOf(Error);
    expect((error as Error).message).toContain(
      "Synthetic ClickHouse read failed (46): fixture engine error"
    );
    expect(await readFile(join(cwd, "term"), "utf8")).toBe(pid);
    expect(() => process.kill(Number(pid), 0)).toThrow(expect.objectContaining({ code: "ESRCH" }));
    expect(await Bun.file(join(cwd, "emergency-exit")).exists()).toBe(false);
  },
  ({ stop }) => stop(),
  { useDefaultTimeout: true }
);
