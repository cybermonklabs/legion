import { expect } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { processRowWithSetup } from "../process-row";
import { runNativeSqlWorkload } from "./sql-controls";
import { at } from "./sql-workload";

const temporary = temporaryDirectories("activity-sql-controls", { root: bunModuleRoot() });
const fixture = join(import.meta.dir, "testdata", "sql-controls-tq.ts");

/** `value` as one sh word. */
const shellWord = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`;

// The workload runs in this process, as the native SQL command runs it, so the row starts no Bun
// process for the command and its modules: only the read processes, which are this process's own.
processRowWithSetup(
  "the native SQL workload reaps a read process that ignores SIGTERM after an engine error",
  async () => {
    const cwd = temporary();
    const tq = join(cwd, "tq");
    const sleep = Bun.which("sleep");
    if (!sleep) throw new Error("The SQL fixture needs sleep on PATH");
    const cut = at + 140_000;
    const loadedSince = (value: number) =>
      `l.loaded_at >= fromUnixTimestamp64Milli(CAST(${value}, 'Int64'), 'UTC')`;
    // A read's process starts in this process's directory with its environment, so the stand-in
    // names its own. Only the reads at the certification cut start the fixture engine; the other
    // reads wait, as a slow engine does, until the workload stops them.
    await writeFile(
      tq,
      [
        "#!/bin/sh",
        `cd ${shellWord(cwd)} || exit 1`,
        `export FIXTURE_ARMED=${shellWord(loadedSince(cut - 1))}`,
        `export FIXTURE_FAILED=${shellWord(loadedSince(cut))}`,
        'case "$4" in',
        `*"$FIXTURE_ARMED"* | *"$FIXTURE_FAILED"*) exec ${shellWord(process.execPath)} ${shellWord(fixture)} "$@" ;;`,
        "esac",
        `exec ${shellWord(sleep)} 8`,
        "",
      ].join("\n")
    );
    await chmod(tq, 0o755);
    let ended = false;
    const finished = runNativeSqlWorkload(tq).then(
      () => new Error("The native SQL workload ended without the engine error."),
      (error: unknown) => error
    );
    void finished.then(() => {
      ended = true;
    });
    const ready = join(cwd, "ready");
    // Releases the engine error, so the workload ends and stops its reads, then ends the read
    // process that ignores SIGTERM if the workload left it.
    let stopping: Promise<void> | undefined;
    const stop = () =>
      (stopping ??= (async () => {
        await writeFile(join(cwd, "fail"), "");
        await settled("the native SQL workload to end", finished);
        const pid = await readFile(ready, "utf8").catch(() => undefined);
        try {
          if (pid) process.kill(Number(pid), "SIGKILL");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
        }
      })());
    try {
      await until("the resistant SQL read to arm", async () => {
        if (ended) throw await finished;
        return Bun.file(ready).exists();
      });
      const pid = await readFile(ready, "utf8");
      return { cwd, finished, pid, stop };
    } catch (error) {
      await stop();
      throw error;
    }
  },
  async ({ cwd, finished, pid, stop }) => {
    try {
      await writeFile(join(cwd, "fail"), "");
      const error = await settled(
        "the native SQL workload to fail after the engine error",
        finished
      );
      expect(error).toBeInstanceOf(Error);
      expect((error as Error).message).toContain(
        "Synthetic ClickHouse read failed (46): fixture engine error"
      );
      expect(await readFile(join(cwd, "term"), "utf8")).toBe(pid);
      expect(() => process.kill(Number(pid), 0)).toThrow(
        expect.objectContaining({ code: "ESRCH" })
      );
      expect(await Bun.file(join(cwd, "emergency-exit")).exists()).toBe(false);
    } finally {
      await stop();
    }
  },
  ({ stop }) => stop(),
  { useDefaultTimeout: true }
);
