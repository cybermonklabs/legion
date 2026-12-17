/**
 * Judges production's first-load records (`dispatch.first-load`, `web/src/lib/first-load.ts`)
 * against the issue page's bounds, per view and per named issue. `page-reads-rum.sh` hands it the
 * records RUM holds as JSON on stdin, one object per record; it prints one line per group and
 * exits 1 when a group breaks a bound, 2 when it read no record. A group with fewer records than
 * `--min-views` prints `UNKNOWN`, never a pass.
 */
import {
  FIRST_LOAD_BYTES_BOUND,
  FIRST_LOAD_CAP_MS,
  FIRST_SCREEN_BOUND_MS,
} from "../../web/src/lib/first-load";
import type { FirstLoadRecord } from "../../web/src/lib/timing-contract";

export type RumFirstLoad = Pick<
  FirstLoadRecord,
  | "view"
  | "tab"
  | "lanes"
  | "issue_key"
  | "total_bytes"
  | "refetch_bytes"
  | "first_screen_ms"
  | "first_screen_missing"
>;

export interface GroupVerdict {
  readonly group: string;
  readonly views: number;
  readonly verdict: "PASS" | "FAIL" | "UNKNOWN";
  readonly line: string;
}

function percentile(sorted: readonly number[], share: number): number {
  if (sorted.length === 0) return Number.NaN;
  return sorted[Math.min(sorted.length - 1, Math.ceil(share * sorted.length) - 1)] ?? Number.NaN;
}

function groupOf(record: RumFirstLoad): string {
  if (record.view === "board") return `view=board lanes=${record.lanes === true ? "on" : "off"}`;
  return `view=issue tab=${record.tab ?? "unknown"}`;
}

/** The judgement of one group: `total_bytes` alone decides the byte bound (its p99 and its max at
 *  most `FIRST_LOAD_BYTES_BOUND`), `refetch_bytes`' share is printed beside it, and a record with
 *  `first_screen_missing` counts as not drawn within the cap. */
function judgeGroup(
  group: string,
  records: readonly RumFirstLoad[],
  minViews: number
): GroupVerdict {
  const bytes = records.map((record) => record.total_bytes).sort((a, b) => a - b);
  const drawn = records
    .filter((record) => !record.first_screen_missing && record.first_screen_ms !== null)
    .map((record) => record.first_screen_ms as number)
    .sort((a, b) => a - b);
  const notDrawn = records.filter(
    (record) =>
      record.first_screen_missing ||
      record.first_screen_ms === null ||
      record.first_screen_ms > FIRST_LOAD_CAP_MS
  ).length;
  const total = bytes.reduce((sum, value) => sum + value, 0);
  const refetch = records.reduce((sum, record) => sum + record.refetch_bytes, 0);
  const over = records.filter((record) => record.total_bytes > FIRST_LOAD_BYTES_BOUND).length;
  const p99 = percentile(bytes, 0.99);
  const max = bytes.at(-1) ?? Number.NaN;
  const screenP90 = percentile(drawn, 0.9);
  const line = [
    `page-reads-rum ${group}`,
    `views=${records.length}`,
    `total_p50=${percentile(bytes, 0.5)}`,
    `total_p90=${percentile(bytes, 0.9)}`,
    `total_p99=${p99}`,
    `total_max=${max}`,
    `over_share=${records.length === 0 ? 0 : (over / records.length).toFixed(4)}`,
    `refetch_share=${total === 0 ? 0 : (refetch / total).toFixed(4)}`,
    `first_screen_p75=${percentile(drawn, 0.75)}`,
    `first_screen_p90=${screenP90}`,
    `first_screen_p99=${percentile(drawn, 0.99)}`,
    `not_drawn_share=${records.length === 0 ? 0 : (notDrawn / records.length).toFixed(4)}`,
  ].join(" ");
  if (records.length < minViews) {
    return {
      group,
      line: `UNKNOWN ${group}: ${records.length} views`,
      verdict: "UNKNOWN",
      views: records.length,
    };
  }
  const broken = max > FIRST_LOAD_BYTES_BOUND || p99 > FIRST_LOAD_BYTES_BOUND;
  return {
    group,
    line: `${line} verdict=${broken ? "FAIL" : "PASS"}`,
    verdict: broken ? "FAIL" : "PASS",
    views: records.length,
  };
}

/** One verdict per view group, and one per issue `issues` names. */
export function judgeFirstLoads(
  records: readonly RumFirstLoad[],
  options: { minViews: number; issues?: readonly string[] }
): GroupVerdict[] {
  const groups = new Map<string, RumFirstLoad[]>();
  for (const record of records) {
    const group = groupOf(record);
    groups.set(group, [...(groups.get(group) ?? []), record]);
  }
  for (const issue of options.issues ?? []) {
    groups.set(
      `issue=${issue}`,
      records.filter((record) => record.view === "issue" && record.issue_key === issue)
    );
  }
  return [...groups].map(([group, of]) => judgeGroup(group, of, options.minViews));
}

/** The first screen's bound, printed with the verdicts so a reader compares the quantiles. */
export const FIRST_SCREEN_LINE = `first_screen_bound_ms=${FIRST_SCREEN_BOUND_MS}`;

if (import.meta.main) {
  const args = process.argv.slice(2);
  const value = (name: string) => {
    const at = args.indexOf(name);
    return at === -1 ? undefined : args[at + 1];
  };
  const minViews = Number(value("--min-views") ?? "20");
  const issues = (value("--issues") ?? "").split(",").filter((issue) => issue !== "");
  const input = (await Bun.stdin.text()).trim();
  const records = (input === "" ? [] : JSON.parse(input)) as RumFirstLoad[];
  if (records.length === 0) {
    console.log("page-reads-rum UNKNOWN: no dispatch.first-load record matched");
    process.exit(2);
  }
  console.log(FIRST_SCREEN_LINE);
  const verdicts = judgeFirstLoads(records, { issues, minViews });
  for (const verdict of verdicts) console.log(verdict.line);
  process.exit(verdicts.some((verdict) => verdict.verdict === "FAIL") ? 1 : 0);
}
