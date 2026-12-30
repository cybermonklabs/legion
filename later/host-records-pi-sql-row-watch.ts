import assert from "node:assert/strict";
import { existsSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { watchForRow } from "./host-records-kill-at-the-row";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piEntryRecords, piRow } from "./host-records-pi-rows";
import { holdRecordBehindRow, type RecordHold } from "./host-records-pi-sql-row-freeze";
import { present, record, until } from "./host-records-runtime";

const ROW_MS = 150_000;
const STOP_MS = 10_000;

interface PiRowWatch {
  readonly host: PiHost;
  readonly words: string;
  readonly pid: number;
  readonly evidence: string;
}

/** The state letter of each live thread of the process: none once the process has ended. */
function threadStates(pid: number): string[] {
  const tasks = `/proc/${pid}/task`;
  if (!existsSync(tasks)) return [];
  return readdirSync(tasks)
    .map((task) => {
      const stat = present(join(tasks, task, "stat"));
      return stat.charAt(stat.lastIndexOf(")") + 2);
    })
    .filter((state) => !["", "X", "Z"].includes(state));
}

/** Stops the program once PostgreSQL holds the record, and takes the hold away also when the program ends before. */
async function stopBehindRow(hold: RecordHold, words: string, pid: number): Promise<void> {
  try {
    await until(
      `PostgreSQL to hold the record behind the saved row of ${words}`,
      async () => {
        assert(threadStates(pid).length > 0, `Process ${pid} ended before the record of ${words}`);
        return (await hold.isHeld()) || undefined;
      },
      ROW_MS
    );
    process.kill(pid, "SIGSTOP");
    await until(
      `process ${pid} to stand still`,
      () => {
        const states = threadStates(pid);
        return (states.length > 0 && states.every((state) => state === "T")) || undefined;
      },
      STOP_MS
    );
    await hold.endConnections();
  } finally {
    await hold.release();
  }
}

/**
 * Starts to watch for a message's row, and returns the wait until the program is stopped at it.
 * With the journal in PostgreSQL the row is committed then and its record is not, and the caller must kill the program.
 * The watch runs without that wait, so a schedule that fails before it leaves no trigger for the next one.
 */
export async function watchForPiRow({
  host,
  words,
  pid,
  evidence,
}: PiRowWatch): Promise<() => Promise<void>> {
  if (host.storage === "file") {
    const file = host.journalFile();
    assert(file !== undefined, "The session has no journal file to watch");
    return watchForRow({ file, words, pid, evidence });
  }
  const hold = await holdRecordBehindRow(host, words);
  const stopped = stopBehindRow(hold, words, pid);
  stopped.catch(() => undefined);
  return async () => {
    await stopped;
    const saved = piEntries(await host.journal());
    const at = saved.findIndex((entry) => piRow(entry, host.id)?.message.content.includes(words));
    const after = saved.slice(at + 1);
    record(`${evidence}.jsonl`, {
      at: Date.now(),
      words,
      pid,
      row: saved[at]?.id,
      savedAfterTheRow: after.map(({ type, customType }) => customType ?? type),
    });
    assert(at >= 0, "PostgreSQL held a record while the message had no saved row");
    assert(
      !after.flatMap(piEntryRecords).some(({ kind }) => kind === "completion"),
      "PostgreSQL saved a record behind the row before the program stood still"
    );
  };
}
