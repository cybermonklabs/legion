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

/** `value` as one sh word. */
const shellWord = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`;

/** The PID that the stand-in engine wrote to `path`, once its line is whole. */
async function pidIn(path: string) {
  const text = await readFile(path, "utf8").catch(() => "");
  return text.endsWith("\n") ? Number(text.trim()) : undefined;
}

/** Sends `signal` to the PID in `path` if the file names one and that process still runs. */
async function signalPidIn(path: string, signal: NodeJS.Signals) {
  const pid = await pidIn(path);
  if (pid === undefined) return;
  try {
    process.kill(pid, signal);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
  }
}

// The workload runs in this process, as the native SQL command runs it, and its stand-in engine is
// a shell script, so the row starts no Bun process: only the read processes, this process's own.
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
    // A read's process starts in this process's directory, so the stand-in names its own. Of the
    // revision reads at the certification cut, the one just before the cut arms a process that
    // records a SIGTERM and stays until it is killed, and the one at the cut fails as the engine
    // does once the row releases it. Every other read waits, as a slow engine does, until the
    // workload stops it. Each wait is a child `sleep`, so a signal ends it at once; it holds none of
    // the read's output, which the workload reads to its end.
    await writeFile(
      tq,
      [
        "#!/bin/sh",
        `cd ${shellWord(cwd)} || exit 1`,
        `armed=${shellWord(loadedSince(cut - 1))}`,
        `failed=${shellWord(loadedSince(cut))}`,
        'case "$4" in',
        '*"AS unproven_batches"*)',
        '  case "$4" in',
        '  *"$armed"*)',
        `    trap 'printf %s "$$" > term' TERM`,
        `    ${shellWord(sleep)} 8 > /dev/null 2>&1 &`,
        `    printf '%s\\n' "$!" > armed-sleep`,
        `    printf '%s\\n' "$$" > ready`,
        "    # A SIGTERM ends the first wait; the second keeps this process until it is killed.",
        '    wait "$!"',
        '    wait "$!"',
        '    printf %s "$$" > emergency-exit',
        "    exit 47",
        "    ;;",
        '  *"$failed"*)',
        `    ${shellWord(sleep)} 8 > /dev/null 2>&1 &`,
        `    printf '%s\\n' "$!" > failing`,
        "    # The row releases the engine error: it writes fail, then ends this wait. The shell's",
        "    # word on the ended wait is not the engine's.",
        '    { [ -e fail ] || wait "$!"; kill "$!"; wait "$!"; } 2> /dev/null',
        '    read -r pid < ready && kill -0 "$pid" || exit 48',
        "    echo 'fixture engine error' >&2",
        "    exit 46",
        "    ;;",
        "  esac",
        "  ;;",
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
    // The failing read sees `fail` before its wait, or has its wait ended after it.
    const release = async () => {
      await writeFile(join(cwd, "fail"), "");
      await signalPidIn(join(cwd, "failing"), "SIGTERM");
    };
    // Releases the engine error, so the workload ends and stops its reads, then ends the read
    // process that ignores SIGTERM, and its wait, if the workload left them.
    let stopping: Promise<void> | undefined;
    const stop = () =>
      (stopping ??= (async () => {
        await release();
        await settled("the native SQL workload to end", finished);
        await signalPidIn(ready, "SIGKILL");
        await signalPidIn(join(cwd, "armed-sleep"), "SIGKILL");
      })());
    try {
      const pid = await until(
        "the resistant SQL read to arm and the failing read to wait",
        async () => {
          if (ended) throw await finished;
          const [armed, failing] = await Promise.all([pidIn(ready), pidIn(join(cwd, "failing"))]);
          return failing === undefined ? undefined : armed;
        }
      );
      return { cwd, finished, pid, release, stop };
    } catch (error) {
      await stop();
      throw error;
    }
  },
  async ({ cwd, finished, pid, release, stop }) => {
    try {
      await release();
      const error = await settled(
        "the native SQL workload to fail after the engine error",
        finished
      );
      expect(error).toBeInstanceOf(Error);
      expect((error as Error).message).toContain(
        "Synthetic ClickHouse read failed (46): fixture engine error"
      );
      expect(await readFile(join(cwd, "term"), "utf8")).toBe(String(pid));
      expect(() => process.kill(pid, 0)).toThrow(expect.objectContaining({ code: "ESRCH" }));
      expect(await Bun.file(join(cwd, "emergency-exit")).exists()).toBe(false);
    } finally {
      await stop();
    }
  },
  ({ stop }) => stop(),
  { useDefaultTimeout: true }
);
