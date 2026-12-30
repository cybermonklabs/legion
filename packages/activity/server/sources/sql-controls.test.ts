import { describe, expect, test } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { markRow } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { processFixture } from "../process-row";
import { at } from "./sql-workload";

const temporary = temporaryDirectories("activity-sql-controls", { root: bunModuleRoot() });
const controls = join(import.meta.dir, "sql-controls.ts");
const fixture = join(import.meta.dir, "testdata", "sql-controls-tq.ts");

describe("", () => {
  const getFixture = processFixture(
    "the native SQL command reaps a child that ignores SIGTERM after an engine error",
    async () => {
      const cwd = temporary();
      const tq = join(cwd, "tq");
      await writeFile(tq, '#!/bin/sh\nexec "$FIXTURE_BUN" "$FIXTURE_ENTRY" "$@"\n');
      await chmod(tq, 0o755);
      const command = Bun.spawn([process.execPath, controls], {
        cwd,
        detached: true,
        env: {
          PATH: cwd,
          FIXTURE_BUN: process.execPath,
          FIXTURE_ENTRY: fixture,
          FIXTURE_CERTIFICATION_CUT: String(at + 140_000),
        },
        stderr: "pipe",
        stdout: "ignore",
      });
      const finished = Promise.all([command.exited, new Response(command.stderr).text()]);
      const signalGroup = (signal: "SIGKILL" | 0) => {
        try {
          return process.kill(-command.pid, signal);
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
          return false;
        }
      };
      let stopping: Promise<boolean> | undefined;
      const stop = async () => {
        if (!stopping) {
          const signalled = signalGroup("SIGKILL");
          stopping = finished.then(() => signalled);
        }
        if (await stopping) {
          await until("the SQL fixture process group to exit", () => !signalGroup(0));
        }
      };
      const ready = join(cwd, "ready");
      try {
        await until("the resistant SQL child to arm", async () => {
          if (command.exitCode !== null) throw new Error((await finished)[1]);
          return Bun.file(ready).exists();
        });
        const pid = await readFile(ready, "utf8");
        return { cwd, finished, pid, stop };
      } catch (error) {
        await stop();
        throw error;
      }
    },
    ({ stop }) => stop()
  );
  test("the native SQL command reaps a child that ignores SIGTERM after an engine error", async () => {
    markRow();
    const { cwd, finished, pid, stop } = getFixture();
    try {
      await writeFile(join(cwd, "fail"), "");
      const [code, stderr] = await settled(
        "the native SQL command to exit after the engine error",
        finished
      );
      expect(code).toBe(1);
      expect(stderr).toContain("Synthetic ClickHouse read failed (46): fixture engine error");
      expect(await readFile(join(cwd, "term"), "utf8")).toBe(pid);
      expect(() => process.kill(Number(pid), 0)).toThrow(
        expect.objectContaining({ code: "ESRCH" })
      );
      expect(await Bun.file(join(cwd, "emergency-exit")).exists()).toBe(false);
    } finally {
      await stop();
    }
  });
});
