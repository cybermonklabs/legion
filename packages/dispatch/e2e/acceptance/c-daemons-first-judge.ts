/**
 * Judges the check c-daemons-first from the files `c-daemons-first-read.sh` kept: every look's lines
 * and daemon reads, and the reads of the hold's read route (`c-daemons-first-keep.ts` gives their
 * form). It prints one verdict:
 *
 * - `fail: <clause>: <the kept line>` as soon as a fail clause fires, whatever else is open;
 * - `unprovable: no kept look covers <from> to <to>`, a line for each span from `--since` to the
 *   last look that no look read, which leaves the check neither passed nor failed;
 * - `pending: <what it waits on>`, a line for each;
 * - `pass: ...` once nothing leaves it pending and every time is covered.
 *
 * Usage: `bun c-daemons-first-judge.ts --contract <N> --since <time> <kept file>...`, N the
 * contract number of gate-blocks-from-dispatch (creationhold.GateBlocksFromDispatch) and `--since`
 * the start of the first production process whose commit holds the creation hold's merge, from
 * which the kept looks must cover every time.
 *
 * Exit codes: 0 pass; 1 fail; 2 cannot judge (an argument or a kept line it cannot read); 3
 * pending; 4 unprovable.
 */

import { readFileSync } from "node:fs";
import {
  type AccessRecord,
  type Contract,
  type DeclarationRecord,
  type DeployRecord,
  daemonSessionPrefix,
  type ExchangeRecord,
  type KeptRecord,
  type LandingRecord,
  type LookRecord,
  type PodsRecord,
  type RouteRecord,
} from "./c-daemons-first-keep";

/** The daemons' declaration period (creationhold.DeclarationPeriod): a record no request renewed
 *  for two of them lapses. */
export const periodMs = 5 * 60_000;
/** The reads of the hold's read route the check takes, one each period. */
export const routeReads = 6;
/** How far back from its read a look still holds every line of the 30-day log. */
const lookBoundMs = 25 * 86_400_000;

export interface Judging {
  readonly contract: number;
  readonly since: string;
}

export type Verdict =
  | { readonly verdict: "pass"; readonly covered: string }
  | { readonly verdict: "fail"; readonly clause: string; readonly line: KeptRecord }
  | { readonly verdict: "unprovable"; readonly gaps: readonly { from: string; to: string }[] }
  | { readonly verdict: "pending"; readonly waits: readonly string[] };

/** A fired fail clause: its words and the kept line that fires it. */
interface Fired {
  readonly clause: string;
  readonly line: KeptRecord;
}

const ms = (time: string): number => Date.parse(time);

/** Each kept record by what the clauses ask of it. */
class Kept {
  readonly looks: LookRecord[];
  readonly declarations = new Map<string, DeclarationRecord[]>();
  readonly landings: LandingRecord[];
  readonly access = new Map<string, AccessRecord[]>();
  readonly routes: RouteRecord[];
  readonly deploys = new Map<string, DeployRecord[]>();
  readonly pods = new Map<string, PodsRecord[]>();
  readonly exchanges = new Map<string, ExchangeRecord[]>();
  /** The commit each Dispatch pod runs, from its opening receipt and from each line it wrote. */
  readonly podRevisions = new Map<string, string>();
  /** `<base> <commit>` to whether the commit carries that base's merge. */
  readonly carries = new Map<string, boolean>();

  constructor(
    records: readonly KeptRecord[],
    readonly contract: number
  ) {
    const sorted = [...records].sort((a, b) => ms(timeOf(a)) - ms(timeOf(b)));
    const push = <T>(map: Map<string, T[]>, key: string, value: T) =>
      map.set(key, [...(map.get(key) ?? []), value]);
    this.looks = sorted.filter((record) => record.kind === "look");
    this.landings = sorted.filter((record) => record.kind === "landing");
    this.routes = sorted.filter((record) => record.kind === "route");
    const attempts = new Set<string>();
    for (const record of sorted) {
      switch (record.kind) {
        case "declaration":
          push(this.declarations, record.project, record);
          break;
        case "access":
          push(this.access, record.daemon_session.slice(daemonSessionPrefix.length), record);
          break;
        case "deploy": {
          const attempt = `${record.project} ${record.run} ${record.attempt}`;
          if (attempts.has(attempt)) break;
          attempts.add(attempt);
          push(this.deploys, record.project, record);
          break;
        }
        case "pods":
          push(this.pods, record.project, record);
          break;
        case "exchange":
          push(this.exchanges, record.project, record);
          break;
        case "commit":
          this.carries.set(`${record.base} ${record.commit}`, record.carries);
          break;
      }
      if ("revision" in record && "pod" in record) {
        this.podRevisions.set(record.pod, record.revision);
      }
    }
    for (const deploys of this.deploys.values()) {
      deploys.sort((a, b) => ms(a.attempt_started_at) - ms(b.attempt_started_at));
    }
  }

  /** Whether `contract` is N or higher. */
  reads(contract: Contract): boolean {
    return contract !== "none" && contract >= this.contract;
  }

  /** The daemon's latest logged declaration at `at`, if it logged one. */
  declaredAt(project: string, at: number): Contract | undefined {
    return (this.declarations.get(project) ?? []).filter((line) => ms(line.at) <= at).at(-1)?.new;
  }

  /** The daemon's first logged declaration of N or higher. */
  firstReading(project: string): DeclarationRecord | undefined {
    return (this.declarations.get(project) ?? []).find((line) => this.reads(line.new));
  }

  /**
   * The commit the daemon ran at `at` by its deploy records: an attempt that updated it counts from
   * its start until the program's next recorded deploy, except that an attempt that moves it to a
   * commit without the contract's merge counts only from the daemon's first declaration below N, or
   * of none, after the attempt began, or from the end of its lease, two periods after its last
   * access line that carries the daemon note, whichever comes first; before that the attempt
   * before it counts. A string names why it is unknown.
   */
  commitAt(project: string, at: number): { commit: string; carries: boolean } | string {
    const started = (this.deploys.get(project) ?? []).filter(
      (deploy) => ms(deploy.attempt_started_at) <= at
    );
    for (const deploy of [...started].reverse()) {
      const carries = this.carries.get(`contract ${deploy.commit}`);
      if (carries === undefined) {
        return `no compare says whether ${deploy.commit}, which ${project}'s daemon ran at ${iso(at)}, carries the contract's merge`;
      }
      if (carries) return { commit: deploy.commit, carries };
      const start = ms(deploy.attempt_started_at);
      const below = (this.declarations.get(project) ?? []).find(
        (line) => ms(line.at) >= start && !this.reads(line.new)
      );
      const note = (this.access.get(project) ?? []).filter((line) => ms(line.at) <= at).at(-1);
      const counts = Math.min(
        below === undefined ? Number.POSITIVE_INFINITY : ms(below.at),
        note === undefined ? Number.NEGATIVE_INFINITY : ms(note.at) + 2 * periodMs
      );
      if (at >= counts) return { commit: deploy.commit, carries };
    }
    return `no deploy record says which commit ${project}'s daemon ran at ${iso(at)}`;
  }

  /** Whether a process whose commit holds the creation hold's merge answered a request of the
   *  daemon that Dispatch accepted as its own with success within [from, to). */
  answered(project: string, from: number, to: number): boolean {
    return (this.access.get(project) ?? []).some((line) => {
      const at = ms(line.at);
      const revision = this.podRevisions.get(line.pod);
      return (
        at >= from &&
        at < to &&
        line.status >= 200 &&
        line.status < 300 &&
        revision !== undefined &&
        this.carries.get(`merge ${revision}`) === true
      );
    });
  }

  /** Whether the daemon's pods did not run throughout the two periods before `at`, or its
   *  exchange entry kept Dispatch from accepting its requests, by the reads within a period
   *  before `at`. */
  stopped(project: string, at: number): boolean {
    const near = <T extends { at: string }>(records: readonly T[] | undefined) =>
      (records ?? [])
        .filter((record) => ms(record.at) <= at && ms(record.at) > at - periodMs)
        .at(-1);
    const pods = near(this.pods.get(project));
    const exchange = near(this.exchanges.get(project));
    const notThroughout =
      pods !== undefined &&
      (!pods.running ||
        pods.pods.every(
          (pod) => pod.running_since === null || ms(pod.running_since) > at - 2 * periodMs
        ));
    return notThroughout || exchange?.legion_status === false;
  }
}

function timeOf(record: KeptRecord): string {
  switch (record.kind) {
    case "look":
      return record.read_at;
    case "commit":
      return "1970-01-01T00:00:00Z";
    default:
      return record.at;
  }
}

function iso(at: number): string {
  return new Date(at).toISOString().replace(".000Z", "Z");
}

/** A landing whose own rows show, for a daemon they name, a number below N or no declaration. */
function landingRows(kept: Kept): Fired[] {
  return kept.landings
    .filter((landing) => landing.rows.some((row) => !kept.reads(row.contract)))
    .map((line) => ({
      clause: "a landing's own rows name a daemon below N or with no declaration",
      line,
    }));
}

/** A daemon's first declaration of N or higher at a time its own deployed commit lacked the
 *  contract's merge. */
function declaredWithoutContract(kept: Kept): Fired[] {
  return [...kept.declarations.keys()].flatMap((project) => {
    const line = kept.firstReading(project);
    if (line === undefined) return [];
    const ran = kept.commitAt(project, ms(line.at));
    return typeof ran === "string" || ran.carries
      ? []
      : [
          {
            clause: `Dispatch recorded a declaration of N or higher for ${project}'s daemon while its deployed commit ${ran.commit} lacked the contract's merge`,
            line,
          },
        ];
  });
}

/** A landing at a time a daemon its rows name ran a commit without the contract's merge. */
function landingWithoutContract(kept: Kept): Fired[] {
  return kept.landings.flatMap((line) =>
    line.rows.flatMap((row) => {
      const ran = kept.commitAt(row.project, ms(line.at));
      return typeof ran === "string" || ran.carries
        ? []
        : [
            {
              clause: `a landing came while ${row.project}'s daemon, which its rows name, ran ${ran.commit}, which lacks the contract's merge`,
              line,
            },
          ];
    })
  );
}

/** A held answer that names as lapsed a daemon that a process holding the merge answered with
 *  success in each of the two periods before it. */
function lapsedWhileAnswered(kept: Kept): Fired[] {
  return kept.routes.flatMap((line) => {
    if (line.answer.state !== "held") return [];
    const at = ms(line.at);
    return line.answer.daemons
      .filter(
        (daemon) =>
          daemon.cause === "lapsed" &&
          kept.answered(daemon.project, at - 2 * periodMs, at - periodMs) &&
          kept.answered(daemon.project, at - periodMs, at)
      )
      .map((daemon) => ({
        clause: `the hold names ${daemon.project}'s daemon as having made no request for more than two periods while a process holding the merge answered one of its requests in each period`,
        line,
      }));
  });
}

/** A held answer that names by a number, or as not having told Dispatch it reads lists, a daemon
 *  whose latest logged declaration then is N or higher. */
function namedWhileDeclared(kept: Kept): Fired[] {
  return kept.routes.flatMap((line) => {
    if (line.answer.state !== "held") return [];
    const at = ms(line.at);
    return line.answer.daemons
      .filter((daemon) => daemon.cause !== "lapsed")
      .filter((daemon) => {
        const declared = kept.declaredAt(daemon.project, at);
        return declared !== undefined && kept.reads(declared);
      })
      .map((daemon) => ({
        clause: `the hold names ${daemon.project}'s daemon by its cause ${daemon.cause} while its latest declaration is N or higher`,
        line,
      }));
  });
}

/** The check's fail clauses, each of which fails it on its own. */
const failClauses: readonly ((kept: Kept) => Fired[])[] = [
  landingRows,
  declaredWithoutContract,
  landingWithoutContract,
  lapsedWhileAnswered,
  namedWhileDeclared,
];

/** The spans from `since` to the last look's end that no look read: each look reads from its
 *  `from`, or from 25 days before its read where its `from` is earlier, to its `to`. */
function gaps(kept: Kept, since: string): { from: string; to: string }[] {
  const spans = kept.looks
    .map((look) => ({
      from: Math.max(ms(look.from), ms(look.read_at) - lookBoundMs),
      to: ms(look.to),
    }))
    .sort((a, b) => a.from - b.from);
  const open: { from: string; to: string }[] = [];
  let covered = ms(since);
  for (const span of spans) {
    if (span.from > covered) open.push({ from: iso(covered), to: iso(span.from) });
    covered = Math.max(covered, span.to);
  }
  return open;
}

/** What the reads of the hold's read route still wait on, once every named daemon has declared N
 *  or higher at `declared`: six allowed answers in a row after the last other one. */
function routeWaits(kept: Kept, declared: number): string[] {
  const reads = kept.routes.filter((line) => ms(line.at) >= declared);
  const last = reads.map((line) => line.answer.state === "allowed").lastIndexOf(false);
  const allowed = reads.length - last - 1;
  const other = reads[last];
  if (other !== undefined && allowed < routeReads) {
    const answer = other.answer;
    if (answer.state !== "held") {
      return [
        `the hold's read route answered ${answer.state} at ${other.at}: read it six times again`,
      ];
    }
    const named = answer.daemons.map((daemon) => `${daemon.project} (${daemon.cause})`).join(", ");
    const stopped =
      !answer.roll &&
      !answer.hidden &&
      answer.daemons.length > 0 &&
      answer.daemons.every(
        (daemon) => daemon.cause === "lapsed" && kept.stopped(daemon.project, ms(other.at))
      );
    return [
      stopped
        ? `the hold's read route at ${other.at} names only ${named}, whose pods did not run or whose requests Dispatch could not accept then: read it six times again once each runs and reaches Dispatch`
        : `the hold's read route at ${other.at} holds creation${answer.roll ? " by the roll" : ""}${named === "" ? "" : ` naming ${named}`}${answer.hidden ? " and a daemon this credential does not see" : ""}: read it six times again once every daemon it names has declared N or higher and runs`,
    ];
  }
  return allowed < routeReads
    ? [
        `${allowed} of the six reads of the hold's read route after every named daemon declared N or higher`,
      ]
    : [];
}

/** The check's one verdict over every kept record. */
export function judge(records: readonly KeptRecord[], judging: Judging): Verdict {
  const kept = new Kept(records, judging.contract);
  const fired = failClauses
    .flatMap((clause) => clause(kept))
    .sort((a, b) => ms(timeOf(a.line)) - ms(timeOf(b.line)));
  const first = fired[0];
  if (first !== undefined) return { verdict: "fail", ...first };
  const open = gaps(kept, judging.since);
  if (open.length > 0) return { verdict: "unprovable", gaps: open };
  const look = kept.looks.at(-1);
  if (look === undefined) return { verdict: "pending", waits: ["no look kept"] };
  const waits: string[] = [];
  let declared = ms(judging.since);
  for (const project of look.named) {
    const reading = kept.firstReading(project);
    if (reading === undefined) {
      waits.push(`${project}'s daemon has not declared N or higher`);
      continue;
    }
    declared = Math.max(declared, ms(reading.at));
    const ran = kept.commitAt(project, ms(reading.at));
    if (typeof ran === "string") waits.push(ran);
  }
  for (const landing of kept.landings) {
    for (const row of landing.rows) {
      const ran = kept.commitAt(row.project, ms(landing.at));
      if (typeof ran === "string") waits.push(ran);
    }
  }
  if (waits.length === 0) waits.push(...routeWaits(kept, declared));
  if (waits.length > 0) return { verdict: "pending", waits };
  return { verdict: "pass", covered: `${judging.since} to ${look.to}` };
}

/** The lines a verdict prints, and its exit code. */
export function printedVerdict(verdict: Verdict): { lines: string[]; code: number } {
  switch (verdict.verdict) {
    case "fail":
      return { lines: [`fail: ${verdict.clause}: ${JSON.stringify(verdict.line)}`], code: 1 };
    case "unprovable":
      return {
        lines: verdict.gaps.map(
          (gap) => `unprovable: no kept look covers ${gap.from} to ${gap.to}`
        ),
        code: 4,
      };
    case "pending":
      return { lines: verdict.waits.map((wait) => `pending: ${wait}`), code: 3 };
    case "pass":
      return {
        lines: [
          `pass: every named daemon declared N or higher, no fail clause fired, the kept looks cover ${verdict.covered}, and the hold's read route answered allowed six times in a row`,
        ],
        code: 0,
      };
  }
}

/** The kept records of each file, one JSON object a line. */
export function keptRecords(paths: readonly string[]): KeptRecord[] {
  return paths.flatMap((path) =>
    readFileSync(path, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line, index) => {
        const record = JSON.parse(line) as KeptRecord;
        if (typeof record?.kind !== "string") {
          throw new Error(`${path}:${index + 1} is no kept record`);
        }
        return record;
      })
  );
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  const flagged = (flag: string): string | undefined => args[args.indexOf(flag) + 1];
  const contract = Number(flagged("--contract"));
  const since = flagged("--since") ?? "";
  const files = args.filter(
    (arg, index) => !arg.startsWith("--") && !args[index - 1]?.startsWith("--")
  );
  if (
    !Number.isInteger(contract) ||
    contract < 0 ||
    Number.isNaN(Date.parse(since)) ||
    files.length === 0
  ) {
    process.stderr.write(
      "usage: bun c-daemons-first-judge.ts --contract <N> --since <time> <kept file>...\n"
    );
    process.exit(2);
  }
  let records: KeptRecord[];
  try {
    records = keptRecords(files);
  } catch (error) {
    process.stderr.write(`${(error as Error).message}\n`);
    process.exit(2);
  }
  const { lines, code } = printedVerdict(judge(records, { contract, since }));
  process.stdout.write(`${lines.join("\n")}\n`);
  process.exit(code);
}
