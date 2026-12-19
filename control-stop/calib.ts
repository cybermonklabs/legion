/** calib.ts: what one stop's reads of /proc cost at this machine's table, run with bun from
 *  packages/dispatch of the tree under test. Prints one CALIB line:
 *
 *    entries     the deduplicated numeric names of one readdir("/proc"), and the raw count
 *    readdir     one readdir("/proc") and its deduplication, CALIB_REPS times
 *    full        one full read as processTableYielding makes it, CALIB_REPS times: per entry its
 *                stat, its environ, its stat again after an empty environ, and its cgroup after an
 *                empty environ, 16 entries at once
 *    fullall     the same, with the cgroup read for every entry
 *    stop        stop=<now - endedAt> of runBounded(["true"]): the module's own kill of a child
 *                that ended, which reads the table once where no young process reads empty
 */
import { readdir } from "node:fs/promises";
import { runBounded } from "../packages/dispatch/e2e/__tests__/bounded-subprocess";

const reps = Number(process.env.CALIB_REPS ?? "5");
const label = process.env.CALIB_LABEL ?? "";

async function text(path: string): Promise<string | undefined> {
  try {
    return await Bun.file(path).text();
  } catch {
    return undefined;
  }
}

async function names(): Promise<{ raw: number; entries: string[] }> {
  const raw = await readdir("/proc");
  return { raw: raw.length, entries: [...new Set(raw)].filter((name) => /^\d+$/.test(name)) };
}

async function fullRead(cgroupForAll: boolean): Promise<number> {
  const { entries } = await names();
  let next = 0;
  await Promise.all(
    Array.from({ length: 16 }, async () => {
      for (let at = next++; at < entries.length; at = next++) {
        const entry = entries[at] as string;
        const stat = await text(`/proc/${entry}/stat`);
        if (stat === undefined) continue;
        const environ = await text(`/proc/${entry}/environ`);
        if (environ === "") await text(`/proc/${entry}/stat`);
        if (cgroupForAll || environ === "") await text(`/proc/${entry}/cgroup`);
      }
    })
  );
  return entries.length;
}

async function timed(what: () => Promise<unknown>): Promise<number> {
  const since = performance.now();
  await what();
  return Math.round(performance.now() - since);
}

const median = (values: number[]) => [...values].sort((a, b) => a - b)[values.length >> 1] ?? NaN;
const { raw, entries } = await names();
const readdirMs: number[] = [];
const fullMs: number[] = [];
const fullAllMs: number[] = [];
const stopMs: number[] = [];
for (let rep = 0; rep < reps; rep++) {
  readdirMs.push(await timed(names));
  fullMs.push(await timed(() => fullRead(false)));
  fullAllMs.push(await timed(() => fullRead(true)));
  const run = await runBounded({
    argv: ["true"],
    bound: "short",
    env: { PATH: process.env.PATH ?? "" },
    from: import.meta.url,
  });
  stopMs.push(Date.now() - run.endedAt);
}
console.log(
  `CALIB ${label} entries=${entries.length} raw=${raw} readdir_ms=${readdirMs.join(",")} ` +
    `full_ms=${fullMs.join(",")} fullall_ms=${fullAllMs.join(",")} stop_ms=${stopMs.join(",")} ` +
    `ratio_readdir_full=${(median(readdirMs) / median(fullMs)).toFixed(3)} ` +
    `ratio_readdir_stop=${(median(readdirMs) / median(stopMs)).toFixed(3)}`
);
