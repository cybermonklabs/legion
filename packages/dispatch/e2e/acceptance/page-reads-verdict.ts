/**
 * Judges production's first-load records (`dispatch.first-load`, `web/src/lib/first-load.ts`),
 * which `page-reads-rum.sh` hands it as RUM's aggregates, one group per view and one per named
 * issue, on stdin. It prints one line per group and exits 1 when a group breaks a bound it holds,
 * 2 when no record matched. A group with fewer views than `--min-views` prints `UNKNOWN`, never a
 * pass. `total_bytes` alone decides each byte bound; `refetch_bytes`' share is printed beside it.
 */
import { FIRST_LOAD_BYTES_BOUND, FIRST_SCREEN_BOUND_MS } from "../../web/src/lib/timing-contract";

/** One group as RUM aggregates it: its records' count, `total_bytes` quantiles and maximum, the
 *  sums of `total_bytes` and `refetch_bytes`, how many passed the byte bound, how many drew no
 *  first screen within the cap (`first_screen_missing`, or over 15 s), and the first screen's
 *  quantiles over the records that drew one. */
export interface FirstLoadGroup {
  readonly group: string;
  readonly kind: "issue-tab" | "board" | "issue";
  readonly views: number;
  readonly total_p50: number;
  readonly total_p90: number;
  readonly total_p99: number;
  readonly total_max: number;
  readonly total_sum: number;
  readonly refetch_sum: number;
  readonly over: number;
  readonly not_drawn: number;
  readonly first_screen_p75: number | null;
  readonly first_screen_p90: number | null;
  readonly first_screen_p99: number | null;
}

export type GroupVerdict = "PASS" | "FAIL" | "UNKNOWN";

/** The bounds each kind of group holds (INFRA-5939's acceptance): a tab of the issue page its
 *  `total_bytes` p99, the Board its p90, and a named issue its maximum and its first screen's
 *  p90 and p99. */
function broken(group: FirstLoadGroup): string[] {
  const failures: string[] = [];
  if (group.kind === "issue-tab" && group.total_p99 > FIRST_LOAD_BYTES_BOUND)
    failures.push("total_p99");
  if (group.kind === "board" && group.total_p90 > FIRST_LOAD_BYTES_BOUND)
    failures.push("total_p90");
  if (group.kind === "issue") {
    if (group.total_max > FIRST_LOAD_BYTES_BOUND) failures.push("total_max");
    for (const [name, value] of [
      ["first_screen_p90", group.first_screen_p90],
      ["first_screen_p99", group.first_screen_p99],
    ] as const) {
      if (value !== null && value > FIRST_SCREEN_BOUND_MS) failures.push(name);
    }
  }
  return failures;
}

export function judgeGroup(
  group: FirstLoadGroup,
  minViews: number
): { verdict: GroupVerdict; line: string } {
  if (group.views < minViews) {
    return { line: `UNKNOWN ${group.group}: ${group.views} views`, verdict: "UNKNOWN" };
  }
  const share = (part: number, whole: number) => (whole === 0 ? "0" : (part / whole).toFixed(4));
  const failures = broken(group);
  const verdict: GroupVerdict = failures.length === 0 ? "PASS" : "FAIL";
  const line = [
    `page-reads-rum ${group.group}`,
    `views=${group.views}`,
    `total_p50=${Math.round(group.total_p50)}`,
    `total_p90=${Math.round(group.total_p90)}`,
    `total_p99=${Math.round(group.total_p99)}`,
    `total_max=${Math.round(group.total_max)}`,
    `over_share=${share(group.over, group.views)}`,
    `refetch_share=${share(group.refetch_sum, group.total_sum)}`,
    `first_screen_p75=${group.first_screen_p75 ?? "none"}`,
    `first_screen_p90=${group.first_screen_p90 ?? "none"}`,
    `first_screen_p99=${group.first_screen_p99 ?? "none"}`,
    `not_drawn_share=${share(group.not_drawn, group.views)}`,
    `verdict=${verdict}${failures.length === 0 ? "" : ` broken=${failures.join(",")}`}`,
  ].join(" ");
  return { line, verdict };
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  const at = args.indexOf("--min-views");
  const minViews = Number(at === -1 ? "20" : args[at + 1]);
  const input = (await Bun.stdin.text()).trim();
  const groups = (input === "" ? [] : JSON.parse(input)) as FirstLoadGroup[];
  if (groups.every((group) => group.views === 0)) {
    console.log("page-reads-rum UNKNOWN: no dispatch.first-load record matched");
    process.exit(2);
  }
  console.log(
    `first_screen_bound_ms=${FIRST_SCREEN_BOUND_MS} bytes_bound=${FIRST_LOAD_BYTES_BOUND}`
  );
  const verdicts = groups.map((group) => judgeGroup(group, minViews));
  for (const { line } of verdicts) console.log(line);
  process.exit(verdicts.some(({ verdict }) => verdict === "FAIL") ? 1 : 0);
}
