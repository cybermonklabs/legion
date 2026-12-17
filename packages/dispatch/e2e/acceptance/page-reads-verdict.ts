/**
 * Judges production's first-load records (`dispatch.first-load`, `web/src/lib/first-load.ts`) as
 * Datadog RUM aggregates them, for `page-reads-rum.sh`:
 *
 * - `queries --application <id> [--issues A,B]` prints each aggregate to ask for, one per line:
 *   its name, query, group-by field and compute, tab-separated.
 * - `judge --answers <dir> [--issues A,B] [--min-views N]` reads each answer from
 *   `<dir>/<name>.json` and prints one verdict line for each of R1's 13 views (each tab of today's
 *   issue page, and the Board with lanes off and on) and for each named issue.
 *
 * Datadog leaves out of an aggregate every record that lacks one of its group-by fields, and an
 * issue's record has no `lanes` and a Board's no `tab`: each aggregate here groups by one field
 * that every record it reads carries (`firstLoadQueries`). `total_bytes` alone decides each byte
 * bound; `refetch_bytes`' share is printed beside it. A view or issue with no record, or with fewer
 * than `--min-views`, prints `UNKNOWN` and never passes.
 *
 * Exit 0: every group held its bounds. 1: a group broke one. 2: no record matched. 3: a group is
 * `UNKNOWN`.
 */
import { ISSUE_TABS } from "../../web/src/features/refs/page-routes";
import { FIRST_LOAD_BYTES_BOUND, FIRST_SCREEN_BOUND_MS } from "../../web/src/lib/timing-contract";

/** One group: its records' count, `total_bytes` quantiles and maximum, the sums of `total_bytes`
 *  and `refetch_bytes`, how many passed the byte bound, how many drew no first screen within the
 *  cap (`first_screen_missing`, or over 15 s), how many could not be read
 *  (`first_screen_readable: false`), and the first screen's quantiles over the records that drew
 *  one. A quantile no record gave is null. */
export interface FirstLoadGroup {
  readonly group: string;
  readonly kind: "issue-tab" | "board" | "issue";
  readonly views: number;
  readonly total_p50: number | null;
  readonly total_p90: number | null;
  readonly total_p99: number | null;
  readonly total_max: number | null;
  readonly total_sum: number;
  readonly refetch_sum: number;
  readonly over: number;
  readonly not_drawn: number;
  readonly unreadable: number;
  readonly first_screen_p75: number | null;
  readonly first_screen_p90: number | null;
  readonly first_screen_p99: number | null;
}

export type GroupVerdict = "PASS" | "FAIL" | "UNKNOWN";

/** One aggregate `page-reads-rum.sh` asks Datadog for (`pup rum aggregate`). */
export interface RumQuery {
  readonly name: string;
  readonly query: string;
  readonly groupBy: string;
  readonly compute: string;
}

/** A Datadog aggregate's answer: one bucket per value of its group-by field, each compute named
 *  `c<n>` in the order the compute lists them. */
export interface RumAnswer {
  readonly data?: {
    readonly buckets?: readonly {
      readonly by: Readonly<Record<string, string | number | boolean | null>>;
      readonly computes: Readonly<Record<string, number | null>>;
    }[];
  };
}

// Datadog's percentiles are 75, 90, 95, 98 and 99; `median` is the 50th.
const STATS = [
  "count",
  "median(@context.total_bytes)",
  "percentile(@context.total_bytes,90)",
  "percentile(@context.total_bytes,99)",
  "max(@context.total_bytes)",
  "sum(@context.total_bytes)",
  "sum(@context.refetch_bytes)",
  "percentile(@context.first_screen_ms,75)",
  "percentile(@context.first_screen_ms,90)",
  "percentile(@context.first_screen_ms,99)",
].join(",");
const OVER = `@context.total_bytes:>${FIRST_LOAD_BYTES_BOUND}`;
const NOT_DRAWN = "(@context.first_screen_missing:true OR @context.first_screen_ms:>15000)";

/** Each kind of group, the records it reads, and the one field every one of them carries. */
function kinds(
  issues: readonly string[]
): { kind: FirstLoadGroup["kind"]; scope: string; groupBy: string }[] {
  return [
    { groupBy: "@context.tab", kind: "issue-tab", scope: "@context.view:issue" },
    { groupBy: "@context.lanes", kind: "board", scope: "@context.view:board" },
    ...(issues.length === 0
      ? []
      : [
          {
            groupBy: "@context.issue_key",
            kind: "issue" as const,
            scope: `@context.view:issue @context.issue_key:(${issues.join(" OR ")})`,
          },
        ]),
  ];
}

/** The aggregates the verdict reads: for each kind of group, its stats, its records over the byte
 *  bound, its records not drawn and its records whose first screen could not be read, each
 *  grouped by one field every record it reads carries. */
export function firstLoadQueries(application: string, issues: readonly string[]): RumQuery[] {
  const records = `@type:action @action.target.name:dispatch.first-load @application.id:${application}`;
  return kinds(issues).flatMap(({ groupBy, kind, scope }) => [
    { compute: STATS, groupBy, name: kind, query: `${records} ${scope}` },
    { compute: "count", groupBy, name: `${kind}-over`, query: `${records} ${scope} ${OVER}` },
    {
      compute: "count",
      groupBy,
      name: `${kind}-not-drawn`,
      query: `${records} ${scope} ${NOT_DRAWN}`,
    },
    {
      compute: "count",
      groupBy,
      name: `${kind}-unreadable`,
      query: `${records} ${scope} @context.first_screen_readable:false`,
    },
  ]);
}

function emptyGroup(group: string, kind: FirstLoadGroup["kind"]): FirstLoadGroup {
  return {
    first_screen_p75: null,
    first_screen_p90: null,
    first_screen_p99: null,
    group,
    kind,
    not_drawn: 0,
    over: 0,
    refetch_sum: 0,
    total_max: null,
    total_p50: null,
    total_p90: null,
    total_p99: null,
    total_sum: 0,
    unreadable: 0,
    views: 0,
  };
}

/** The groups of R1's 13 views and of each named issue, from the answers `firstLoadQueries` asked
 *  for, keyed by name. A view or issue no bucket names is a group of no views. */
export function groupsFromAnswers(
  answers: Readonly<Record<string, RumAnswer | undefined>>,
  issues: readonly string[]
): FirstLoadGroup[] {
  const groups: FirstLoadGroup[] = [];
  for (const { groupBy, kind } of kinds(issues)) {
    const bucketOf = (name: string, value: string) =>
      answers[name]?.data?.buckets?.find((bucket) => String(bucket.by[groupBy]) === value);
    const wanted: [value: string, label: string][] =
      kind === "issue-tab"
        ? ISSUE_TABS.map((tab) => [tab, `view=issue tab=${tab}`])
        : kind === "board"
          ? [
              ["false", "view=board lanes=false"],
              ["true", "view=board lanes=true"],
            ]
          : issues.map((issue) => [issue, `issue=${issue}`]);
    for (const [value, label] of wanted) {
      const stats = bucketOf(kind, value)?.computes;
      if (stats === undefined) {
        groups.push(emptyGroup(label, kind));
        continue;
      }
      const at = (index: number) => stats[`c${index}`] ?? null;
      groups.push({
        first_screen_p75: at(7),
        first_screen_p90: at(8),
        first_screen_p99: at(9),
        group: label,
        kind,
        not_drawn: bucketOf(`${kind}-not-drawn`, value)?.computes.c0 ?? 0,
        over: bucketOf(`${kind}-over`, value)?.computes.c0 ?? 0,
        refetch_sum: at(6) ?? 0,
        total_max: at(4),
        total_p50: at(1),
        total_p90: at(2),
        total_p99: at(3),
        total_sum: at(5) ?? 0,
        unreadable: bucketOf(`${kind}-unreadable`, value)?.computes.c0 ?? 0,
        views: at(0) ?? 0,
      });
    }
  }
  return groups;
}

/** What each kind of group is held to: a tab of the issue page its `total_bytes` p99, the Board
 *  its p90, and a named issue its maximum and its first screen's p90 and p99. A load that drew no
 *  first screen missed the 2.5 s bound, so it counts as slower than every drawn one: more than
 *  10% of a named issue's readable loads not drawn breaks its p90, more than 1% its p99. A load
 *  whose first screen could not be read counts in neither. Answers the bounds broken, and the
 *  quantiles the group needs that no record gave. */
function judged(group: FirstLoadGroup): { broken: string[]; unread: string[] } {
  const broken: string[] = [];
  const unread: string[] = [];
  const over = (name: string, value: number | null, bound: number) => {
    if (value === null) unread.push(name);
    else if (value > bound) broken.push(name);
  };
  if (group.kind === "issue-tab") over("total_p99", group.total_p99, FIRST_LOAD_BYTES_BOUND);
  if (group.kind === "board") over("total_p90", group.total_p90, FIRST_LOAD_BYTES_BOUND);
  if (group.kind === "issue") {
    if (group.over > 0) broken.push("total_max");
    else over("total_max", group.total_max, FIRST_LOAD_BYTES_BOUND);
    const readable = group.views - group.unreadable;
    const notDrawn = readable <= 0 ? 0 : group.not_drawn / readable;
    for (const [name, value, share] of [
      ["first_screen_p90", group.first_screen_p90, 0.1],
      ["first_screen_p99", group.first_screen_p99, 0.01],
    ] as const) {
      if (notDrawn > share) broken.push(name);
      else if (readable > 0) over(name, value, FIRST_SCREEN_BOUND_MS);
    }
  }
  return { broken, unread };
}

/** One group's verdict and line, with the bounds it broke. A named issue's maximum is broken by
 *  one record at any count of views, so it fails before the count is read; any other group with
 *  fewer views than `minViews`, or with a quantile it is held to that no record gave, is
 *  `UNKNOWN`. */
export function judgeGroup(
  group: FirstLoadGroup,
  minViews: number
): { verdict: GroupVerdict; line: string; broken: string[] } {
  const share = (part: number, whole: number) => (whole <= 0 ? "0" : (part / whole).toFixed(4));
  const shown = (value: number | null) => (value === null ? "none" : String(Math.round(value)));
  const { broken, unread } = judged(group);
  const counted = group.views >= minViews;
  const failures = counted ? broken : broken.filter((failure) => failure === "total_max");
  if (failures.length === 0 && (!counted || unread.length > 0)) {
    const why = counted ? `no record gave ${unread.join(", ")}` : `${group.views} views`;
    return { broken: [], line: `UNKNOWN ${group.group}: ${why}`, verdict: "UNKNOWN" };
  }
  const verdict: GroupVerdict = failures.length === 0 ? "PASS" : "FAIL";
  const line = [
    `page-reads-rum ${group.group}`,
    `views=${group.views}`,
    `total_p50=${shown(group.total_p50)}`,
    `total_p90=${shown(group.total_p90)}`,
    `total_p99=${shown(group.total_p99)}`,
    `total_max=${shown(group.total_max)}`,
    `over_share=${share(group.over, group.views)}`,
    `refetch_share=${share(group.refetch_sum, group.total_sum)}`,
    `first_screen_p75=${shown(group.first_screen_p75)}`,
    `first_screen_p90=${shown(group.first_screen_p90)}`,
    `first_screen_p99=${shown(group.first_screen_p99)}`,
    `not_drawn_share=${share(group.not_drawn, group.views - group.unreadable)}`,
    `unreadable_share=${share(group.unreadable, group.views)}`,
    `verdict=${verdict}${failures.length === 0 ? "" : ` broken=${failures.join(",")}`}`,
  ].join(" ");
  return { broken: failures, line, verdict };
}

/** The command's exit: 1 when a group failed, else 2 when no group read a record, else 3 when a
 *  group is `UNKNOWN`, else 0. */
export function exitCodeOf(
  groups: readonly FirstLoadGroup[],
  verdicts: readonly GroupVerdict[]
): number {
  if (verdicts.includes("FAIL")) return 1;
  if (groups.every((group) => group.views === 0)) return 2;
  if (verdicts.includes("UNKNOWN")) return 3;
  return 0;
}

if (import.meta.main) {
  const [command, ...args] = process.argv.slice(2);
  const value = (name: string) => {
    const at = args.indexOf(name);
    return at === -1 ? undefined : args[at + 1];
  };
  const issues = (value("--issues") ?? "").split(",").filter((issue) => issue !== "");
  if (command === "queries") {
    const application = value("--application");
    if (application === undefined || application === "") {
      console.error("page-reads-verdict: queries needs --application <RUM application id>");
      process.exit(64);
    }
    for (const { compute, groupBy, name, query } of firstLoadQueries(application, issues)) {
      console.log([name, query, groupBy, compute].join("\t"));
    }
    process.exit(0);
  }
  if (command !== "judge") {
    console.error("page-reads-verdict: the command is `queries` or `judge`");
    process.exit(64);
  }
  const directory = value("--answers");
  if (directory === undefined) {
    console.error("page-reads-verdict: judge needs --answers <directory>");
    process.exit(64);
  }
  const minViews = Number(value("--min-views") ?? "20");
  const answers: Record<string, RumAnswer> = {};
  for (const { name } of firstLoadQueries("-", issues)) {
    answers[name] = (await Bun.file(`${directory}/${name}.json`).json()) as RumAnswer;
  }
  const groups = groupsFromAnswers(answers, issues);
  console.log(
    `first_screen_bound_ms=${FIRST_SCREEN_BOUND_MS} bytes_bound=${FIRST_LOAD_BYTES_BOUND}`
  );
  const judged = groups.map((group) => judgeGroup(group, minViews));
  for (const { line } of judged) console.log(line);
  const code = exitCodeOf(
    groups,
    judged.map(({ verdict }) => verdict)
  );
  if (code === 2) console.log("page-reads-rum UNKNOWN: no dispatch.first-load record matched");
  process.exit(code);
}
