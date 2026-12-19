/** `bun packages/dispatch/e2e/preview-links-seed.ts`: fill a seeded preview with stand-ins of
 * production's issues, each holding as many links, of each source kind and from each source
 * project, as production's issue holds, and as many tuples of block links as production's, so a
 * reading of a stand-in's Referenced by list on the preview reads what production's would.
 *
 *    DISPATCH_URL=... \
 *      bun packages/dispatch/e2e/preview-links-seed.ts <preview address> <KEY>[=<tuples>]... \
 *      [--login <login>] [--reader <login>] [--seeded <file>] [--settle <seconds>] \
 *      [--churn <paragraphs>] [-- <preview log command>...]
 *
 * For each production key it reads `GET /api/v1/references?to=dispatch://<KEY>` on production
 * with this pod's own credential, through `dispatch api` (the `dispatch` command, which reads
 * `DISPATCH_URL`), groups the links by source kind (a document's block, a comment's,
 * a message's or an ask's block, an attached document, a child issue, a blocker, and any other kind
 * as `<edge kind> from <node kind>`) and by the source's project, and reads, for each source
 * document, how many blocks it holds (`GET /api/v1/artifacts/{id}/blocks`). Production is only
 * read, and none of its text is copied: every title and paragraph the seeder writes is made words.
 *
 * On the preview, as the person `--login` names (`seeder`), signed in by the preview's development
 * sign-in, it makes the stand-in projects of one fixed map: the project of the first key is `ACME`,
 * the project with the most links after it `ACMEPRIV`, and each other project, by its count of
 * links, `BETA`, `GAMMA` and on. `ACMEPRIV` is the private stand-in: the preview's Job makes it
 * private, owned by the seeder's person and listing it alone, and the seeder waits, before it
 * writes any link, until the person `--reader` names (`reader`) is refused the spec of its first
 * issue: the server holds a document to the projects its reader reads, and an issue read by its
 * key alike for every person. Where
 * production's links come from one project, `ACMEPRIV` holds one blocker of each stand-in, so the
 * reader's list still withholds a row. It makes one stand-in issue in `ACME` for each production
 * key, whose spec holds as many blocks as the spec of production's issue, or, with `--seeded`,
 * reuses those a previous run's `PREVIEW-LINKS-SEEDED` line names, by position, each spec as it
 * is.
 *
 * Then, for each stand-in, it writes through the preview's API the sources the stand-in lacks,
 * oldest first in production's order of `created_at`, each with production's number of links of
 * each kind and, for a document, at least production's number of blocks: a source of the issue's
 * own is written on the stand-in, a lens as a lens on the stand-in, and any other source on an
 * issue of its stand-in project the seeder makes for the purpose. Where a key carries `=<tuples>`,
 * it then writes documents that link the stand-in, `--churn` (200) paragraphs a round, and
 * retargets a quarter of the last round's links to a decoy issue, until the preview Job's
 * `PREVIEW-TUPLES <stand-in> <n>` line reads at least that many tuples and, for a stand-in this
 * run made, a round has retargeted links, even where its other links already pass that count. The
 * command after `--` prints the pod's log with kubectl's time before each line (`kubectl -n
 * <namespace> logs --timestamps pod/<the preview's pod>`), and the seeder runs it again a second
 * after it ends: a line counts as new when its time is later than that of the stand-in's newest
 * line read, so a log the kubelet rotated, a `--since` window or a follow read alike. A
 * `PREVIEW-TUPLES` line with no time is a usage error.
 *
 * Last, it reads each stand-in's links again, every 10 s until each source kind and stand-in
 * project holds at least production's count or `--settle` seconds (600) have passed, and reads the
 * blocks of each stand-in document that holds a production source document's blocks (`GET
 * /api/v1/artifacts/{id}/blocks` on the preview) and of the stand-in's own spec (`GET
 * /api/v1/issues/<stand-in>`). Since production moves after a run writes, it brings each that
 * holds fewer blocks than production's up to them, appending the blocks it lacks (`POST
 * /api/v1/artifacts/{id}/edits`), and writes a stand-in document, with its links and blocks, for a
 * production document that has none, and then reads them again. It prints one line a person reads
 * for each stand-in, and then one line `PREVIEW-LINKS-SEEDED <json>`: for each stand-in, by the
 * position of its production key, its key; for each source kind and stand-in project production's
 * count, the preview's before and after, what the seeder added, and `met` or `short`; for each
 * production source document, in the order a first run writes them, its stand-in project,
 * production's blocks and the preview's of its stand-in document, and `met` or `short`; the same of
 * production's issue's own spec against the stand-in's own spec; what this run topped up; and its
 * tuples: the target, the count before this run's first round and the last, and what each round
 * wrote, removed and retargeted. Every key in it is a stand-in's: the map of projects stays in
 * this process, so no production project's key is printed. A rerun against a preview that holds
 * everything writes nothing and still reads production and the preview and prints the whole
 * record. It exits 0 when every count, document and spec is met and every tuple target reached, 1
 * otherwise, and 2 on a usage error. */
import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";

import type { GraphEdge } from "../web/src/api/types";
import { type BlockItemKind, isBlockItemKind } from "../web/src/features/refs/block-reference";
import { edgesBySource } from "../web/src/features/refs/referenced-by-sources";
import { issueProject } from "../web/src/lib/issue-key";
import { compareTimestamps, isTimestamp } from "../web/src/lib/timestamps";
import {
  DEFAULT_READER,
  devSignInCookie,
  isIssueKey,
  parseReferencesAnswer,
  refusalCode,
  runStamp,
  sourceProject,
} from "./referenced-by-reading";

/** The person of the preview the seeder writes as, and owns the private stand-in project as. */
export const DEFAULT_WRITER = "seeder";

/** The stand-in of the first key's project. */
export const FIRST_STAND_IN = "ACME";

/** The private stand-in project, whose key the preview's Job names. */
export const PRIVATE_STAND_IN = "ACMEPRIV";

/** The stand-ins of the other projects, in order of their counts of links. */
const OTHER_STAND_INS: readonly string[] = [
  "BETA",
  "GAMMA",
  "DELTA",
  "EPSILON",
  "ZETA",
  "ETA",
  "THETA",
  "IOTA",
  "KAPPA",
  "LAMBDA",
];

/** The line the preview Job prints for each issue of the stand-ins' project every 30 s. */
const TUPLES_LINE = /^PREVIEW-TUPLES ([A-Z][A-Z0-9]*-[1-9][0-9]*) ([0-9]+)$/;

/** Links by source kind, then by source project. */
export type LinkCounts = Record<string, Record<string, number>>;

/** The kind of the block a link from a block of an ask, a comment or a message is. */
const ITEM_BLOCK_KINDS: Record<BlockItemKind, string> = {
  ask: "ask part",
  comment: "comment block",
  message: "message block",
};

/** The kind of source `edge` is a link from, as the seeder counts and writes it. */
export function linkSourceKind(edge: GraphEdge): string {
  const { kind, node } = edge;
  if (kind === "attached_to" && node.kind === "artifact") return "attached document";
  if (kind === "child_of" && node.kind === "issue") return "child issue";
  if (kind === "blocked_by" && node.kind === "issue") return "blocker";
  if (kind === "mentions" && node.kind === "block") {
    if (node.document !== undefined) return "document block";
    if (isBlockItemKind(node.parent?.kind)) return ITEM_BLOCK_KINDS[node.parent.kind];
  }
  return `${kind} from ${node.kind}`;
}

/** How many of `edges` are of each source kind and project. */
export function linkCounts(edges: readonly GraphEdge[]): LinkCounts {
  const counts: LinkCounts = {};
  for (const edge of edges) {
    const kind = linkSourceKind(edge);
    const projects = counts[kind] ?? {};
    const project = sourceProject(edge);
    projects[project] = (projects[project] ?? 0) + 1;
    counts[kind] = projects;
  }
  return counts;
}

/** One source of an issue's links, as the list draws it (`sourceKey`): its project, whether it is
 *  the issue's own (a comment, an ask, a message or a document of the issue), the time of its
 *  newest link, its links of each source kind, and the document it is, where it is one. */
export interface LinkSource {
  readonly key: string;
  readonly project: string;
  readonly own: boolean;
  readonly newest: string;
  readonly links: Record<string, number>;
  readonly document: string | undefined;
}

/** The sources of `edges`, the links into the issue `issueKey`, in the order of their first
 *  link. */
export function linkSources(edges: readonly GraphEdge[], issueKey: string): LinkSource[] {
  return [...edgesBySource(edges)].map(([key, group]) => {
    const links: Record<string, number> = {};
    for (const edge of group.edges) {
      const kind = linkSourceKind(edge);
      links[kind] = (links[kind] ?? 0) + 1;
    }
    const [first, ...rest] = group.edges as [GraphEdge, ...GraphEdge[]];
    const document = group.edges
      .map((edge) =>
        edge.node.kind === "artifact"
          ? edge.node.id
          : edge.node.parent?.kind === "artifact"
            ? edge.node.parent.id
            : undefined
      )
      .find((id) => id !== undefined);
    return {
      document,
      key,
      links,
      newest: rest.reduce(
        (newest, edge) =>
          compareTimestamps(edge.created_at, newest) > 0 ? edge.created_at : newest,
        first.created_at
      ),
      own: key.startsWith(`dispatch://${issueKey}/`),
      project: sourceProject(first),
    };
  });
}

/** The fixed map of production's projects to their stand-ins: `first` to `ACME`, the project with
 *  the most links after it to the private `ACMEPRIV`, and each other, by its count of links and
 *  then its key, to the next name. A source of no project stays of none. */
export function standInProjects(
  first: string,
  counts: Readonly<Record<string, number>>
): Record<string, string> {
  const others = Object.keys(counts)
    .filter((project) => project !== first && project !== "-")
    .sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0) || (a < b ? -1 : a > b ? 1 : 0));
  const map: Record<string, string> = { "-": "-", [first]: FIRST_STAND_IN };
  others.forEach((project, index) => {
    map[project] =
      index === 0
        ? PRIVATE_STAND_IN
        : (OTHER_STAND_INS[index - 1] ?? `STANDIN${index - OTHER_STAND_INS.length}`);
  });
  return map;
}

/** `counts` with each project named by its stand-in. */
export function countsUnder(counts: LinkCounts, map: Readonly<Record<string, string>>): LinkCounts {
  const named: LinkCounts = {};
  for (const [kind, projects] of Object.entries(counts)) {
    const row: Record<string, number> = {};
    for (const [project, count] of Object.entries(projects)) {
      const standIn = map[project] ?? project;
      row[standIn] = (row[standIn] ?? 0) + count;
    }
    named[kind] = row;
  }
  return named;
}

/** A source the seeder writes: production's source under its stand-in project, the links of each
 *  kind it writes of it, and how many blocks a document it writes holds. */
export interface SeedEntry extends LinkSource {
  readonly production: Record<string, number>;
  readonly blocks: number;
}

/** The sources to write so the preview's counts (`preview`) reach production's (`production`),
 *  both by stand-in project, oldest first: each of `sources` written with as many of its links of
 *  each kind as the preview still lacks of that kind and project, newest sources taken first, so
 *  the newest stand in where production's do. `blocks` answers a source document's count of
 *  blocks on production. */
export function seedPlan(
  sources: readonly LinkSource[],
  production: LinkCounts,
  preview: LinkCounts,
  blocks: (source: LinkSource) => number = () => 0
): SeedEntry[] {
  const short = new Map<string, number>();
  for (const [kind, projects] of Object.entries(production)) {
    for (const [project, count] of Object.entries(projects)) {
      const lacking = count - (preview[kind]?.[project] ?? 0);
      if (lacking > 0) short.set(`${kind}\n${project}`, lacking);
    }
  }
  const plan: SeedEntry[] = [];
  for (const source of [...sources].sort((a, b) => compareTimestamps(b.newest, a.newest))) {
    const links: Record<string, number> = {};
    for (const [kind, count] of Object.entries(source.links)) {
      const slot = `${kind}\n${source.project}`;
      const taken = Math.min(count, short.get(slot) ?? 0);
      if (taken === 0) continue;
      links[kind] = taken;
      short.set(slot, (short.get(slot) ?? 0) - taken);
    }
    if (Object.keys(links).length === 0) continue;
    plan.push({ ...source, blocks: blocks(source), links, production: source.links });
  }
  return plan.sort((a, b) => compareTimestamps(a.newest, b.newest));
}

/** One source kind's counts in one stand-in project, and whether the preview holds production's. */
export interface KindCount {
  readonly production: number;
  readonly before: number;
  readonly after: number;
  readonly added: number;
  readonly verdict: "met" | "short";
}

/** Each source kind's counts in each stand-in project that production or the preview holds:
 *  production's, the preview's before and after, what the seeder added, and `met` where the
 *  preview holds at least production's. */
export function compareCounts(
  production: LinkCounts,
  before: LinkCounts,
  after: LinkCounts
): Record<string, Record<string, KindCount>> {
  const rows: Record<string, Record<string, KindCount>> = {};
  const kinds = new Set([...Object.keys(production), ...Object.keys(after)]);
  for (const kind of [...kinds].sort()) {
    const projects = new Set([
      ...Object.keys(production[kind] ?? {}),
      ...Object.keys(after[kind] ?? {}),
    ]);
    const row: Record<string, KindCount> = {};
    for (const project of [...projects].sort()) {
      const wanted = production[kind]?.[project] ?? 0;
      const held = before[kind]?.[project] ?? 0;
      const now = after[kind]?.[project] ?? 0;
      row[project] = {
        added: now - held,
        after: now,
        before: held,
        production: wanted,
        verdict: now >= wanted ? "met" : "short",
      };
    }
    rows[kind] = row;
  }
  return rows;
}

/** The `PREVIEW-TUPLES <key> <n>` line `line` holds, or undefined for any other line. */
export function parseTuplesLine(line: string): { key: string; tuples: number } | undefined {
  const read = TUPLES_LINE.exec(line.trim());
  return read === null ? undefined : { key: read[1] as string, tuples: Number(read[2]) };
}

/** What one round of tuple writes did to the stand-in's block links: the links its new document
 *  holds, the links the new version of the round before's document no longer holds, and how many
 *  of those that version points at the decoy issue instead. */
export interface RoundWrites {
  readonly written: number;
  readonly removed: number;
  readonly retargeted: number;
}

/** A round of tuple writes, with the stand-in's count of tuples read after it. */
export interface TuplesRound extends RoundWrites {
  readonly tuples: number;
}

/** A stand-in's tuples: the target, the count read before this run's first round and the last one
 *  read (null where no target asked for a read), and each round this run wrote. */
export interface TuplesReport {
  readonly target: number;
  readonly before: number | null;
  readonly last: number | null;
  readonly rounds: readonly TuplesRound[];
}

/** Writes rounds with `write` until `nextTuples`, which answers the stand-in's tuples once a new
 *  count of them stands in the preview's log, reaches `target`, or `rounds` rounds are written.
 *  With `changeOnce`, it also goes on past the target until a round removes and retargets links,
 *  since a count reached by writes alone lacks the history of production's links, which were
 *  written and then removed or changed. Answers the count read before the first round, the last
 *  count read, and each round written. */
export async function churnUntil(options: {
  readonly target: number;
  readonly rounds: number;
  readonly changeOnce: boolean;
  readonly nextTuples: () => Promise<number>;
  readonly write: (round: number) => Promise<RoundWrites>;
}): Promise<{ before: number; last: number; rounds: TuplesRound[] }> {
  const before = await options.nextTuples();
  let last = before;
  const rounds: TuplesRound[] = [];
  let changed = !options.changeOnce;
  while ((last < options.target || !changed) && rounds.length < options.rounds) {
    const wrote = await options.write(rounds.length);
    last = await options.nextTuples();
    rounds.push({ ...wrote, tuples: last });
    changed ||= wrote.removed > 0 && wrote.retargeted > 0;
  }
  return { before, last, rounds };
}

/** Waits until `status`, the reader's status on an issue of the private stand-in project, is 404,
 *  asking every `intervalMs` until `timeoutMs` has passed; then throws. */
export async function waitUntilPrivate(options: {
  readonly status: () => Promise<number>;
  readonly intervalMs: number;
  readonly timeoutMs: number;
  readonly what: string;
  readonly sleep?: (ms: number) => Promise<void>;
  readonly now?: () => number;
}): Promise<void> {
  const sleep = options.sleep ?? Bun.sleep;
  const now = options.now ?? Date.now;
  const until = now() + options.timeoutMs;
  for (;;) {
    const status = await options.status();
    if (status === 404) return;
    if (now() >= until) {
      throw new Error(
        `${options.what} answered ${status}, not 404, for ${options.timeoutMs / 1000} s: the preview Job makes ${PRIVATE_STAND_IN} private`
      );
    }
    await sleep(options.intervalMs);
  }
}

/** One production source document the seeder mirrors: its stand-in project, whether it is the
 *  issue's own, its block links into the issue, and its blocks on production, null where
 *  production refused this pod the document. */
export interface SourceDocument {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly blocks: number | null;
}

/** A production source document's blocks against those of the stand-in document that holds them
 *  on the preview (`document`, its ref, null where the preview holds none), and `met` where the
 *  preview holds at least production's, or, where production refused the read, the linking
 *  blocks. */
export interface DocumentCount {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly production: number | null;
  readonly document: string | null;
  readonly preview: number | null;
  readonly verdict: "met" | "short";
}

/** The issue's own spec: production's blocks, null where production refused this pod the read,
 *  against those of the stand-in's own spec on the preview, and `met` where the preview holds at
 *  least production's. */
export interface SpecCount {
  readonly production: number | null;
  readonly preview: number;
  readonly verdict: "met" | "short";
}

/** What this run did to bring a stand-in document up to its production document's blocks: `added`
 *  blocks appended to the stand-in document `document`, or, where `written`, the stand-in document
 *  it wrote, holding `added` blocks. */
export interface TopUp {
  readonly document: string;
  readonly added: number;
  readonly written: boolean;
}

/** One stand-in's report on the `PREVIEW-LINKS-SEEDED` line; its `spec` is null where production's
 *  links into the issue hold no spec of the issue's own. */
export interface StandInReport {
  readonly stand_in: string;
  readonly tuples: TuplesReport;
  readonly kinds: Record<string, Record<string, KindCount>>;
  readonly documents: readonly DocumentCount[];
  readonly spec: SpecCount | null;
  readonly topped_up: readonly TopUp[];
}

/** Whether every source kind of every stand-in project holds production's count. */
export function countsMet(issues: readonly Pick<StandInReport, "kinds">[]): boolean {
  return issues.every((issue) =>
    Object.values(issue.kinds).every((projects) =>
      Object.values(projects).every((row) => row.verdict === "met")
    )
  );
}

/** Whether every count is met, every source document and spec holds production's blocks, and
 *  every stand-in that names a tuple target reached it. */
export function allMet(issues: readonly StandInReport[]): boolean {
  return (
    countsMet(issues) &&
    issues.every(
      ({ documents, spec, tuples }) =>
        documents.every((document) => document.verdict === "met") &&
        spec?.verdict !== "short" &&
        (tuples.target === 0 || (tuples.last ?? 0) >= tuples.target)
    )
  );
}

/** The line the seeder ends with: every stand-in's report, by the position of its production key,
 *  and the private stand-in project. */
export function seededLine(report: {
  readonly issues: readonly StandInReport[];
  readonly writer: string;
  readonly reader: string;
  readonly seconds: number;
}): string {
  return `PREVIEW-LINKS-SEEDED ${JSON.stringify({
    issues: report.issues,
    met: allMet(report.issues),
    private_project: PRIVATE_STAND_IN,
    reader: report.reader,
    seconds: report.seconds,
    writer: report.writer,
  })}`;
}

/** The line a person reads of one stand-in's report: its links by source kind and project, its
 *  source documents' and its spec's blocks, what this run topped up, and its tuples, each against
 *  production's, naming what is short. */
export function standInSummary(issue: StandInReport): string {
  const rows = Object.entries(issue.kinds).flatMap(([kind, projects]) =>
    Object.entries(projects).map(([project, row]) => ({ kind, project, row }))
  );
  const shortRows = rows.filter(({ row }) => row.verdict === "short");
  const shortDocuments = issue.documents.filter((document) => document.verdict === "short");
  const { last, rounds, target } = issue.tuples;
  const total = (field: keyof RoundWrites) => rounds.reduce((sum, round) => sum + round[field], 0);
  const links = `links ${rows.length - shortRows.length} of ${rows.length} met${
    shortRows.length === 0
      ? ""
      : ` (short: ${shortRows
          .map(
            ({ kind, project, row }) => `${kind} in ${project} ${row.after} of ${row.production}`
          )
          .join(", ")})`
  }`;
  const documents = `documents ${issue.documents.length - shortDocuments.length} of ${issue.documents.length} met${
    shortDocuments.length === 0
      ? ""
      : ` (short: ${shortDocuments
          .map(
            (document) =>
              `${document.document ?? `no stand-in document in ${document.project}`} with ${document.preview ?? 0} of ${document.production ?? document.links} blocks`
          )
          .join(", ")})`
  }`;
  const appended = issue.topped_up.filter(({ written }) => !written);
  const toppedUp =
    issue.topped_up.length === 0
      ? ""
      : `topped up ${appended.length} documents with ${appended.reduce((sum, { added }) => sum + added, 0)} blocks, wrote ${issue.topped_up.length - appended.length}; `;
  const spec =
    issue.spec === null
      ? ""
      : `spec ${issue.spec.preview} of ${issue.spec.production ?? "unread"} blocks ${issue.spec.verdict}; `;
  const tuples =
    target === 0
      ? "no tuple target"
      : `tuples ${last ?? "unread"} of target ${target} ${(last ?? 0) >= target ? "met" : "short"}, ${rounds.length} rounds this run (${total("written")} block links written, ${total("removed")} removed, ${total("retargeted")} retargeted)`;
  return `stand-in ${issue.stand_in}: ${links}; ${documents}; ${toppedUp}${spec}${tuples}`;
}

/** The stand-in keys a previous run's `PREVIEW-LINKS-SEEDED` line in `text` names, in order. */
export function seededStandIns(text: string): string[] {
  const line = text
    .split("\n")
    .reverse()
    .find((held) => held.startsWith("PREVIEW-LINKS-SEEDED "));
  if (line === undefined) throw new Error("the file holds no PREVIEW-LINKS-SEEDED line");
  const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length)) as {
    issues?: { stand_in?: unknown }[];
  };
  return (report.issues ?? []).map((issue) => {
    if (typeof issue.stand_in !== "string" || !isIssueKey(issue.stand_in)) {
      throw new Error("the PREVIEW-LINKS-SEEDED line names a stand-in that is no issue key");
    }
    return issue.stand_in;
  });
}

class UsageError extends Error {}

/** A write or read the preview refused: its status and its error's code, never the rest of its
 *  answer, which can quote what was written. */
export class Refused extends Error {}

/** The preview, read and written as one person. */
export class Preview {
  constructor(
    readonly base: URL,
    private readonly cookie: string
  ) {}

  static async signIn(base: URL, login: string): Promise<Preview> {
    return new Preview(base, await devSignInCookie(base, login));
  }

  /** The status the preview answers `path` with, its answer left unread. */
  async status(path: string): Promise<number> {
    const response = await fetch(new URL(`/api/v1/${path}`, this.base), {
      headers: { Cookie: this.cookie },
    });
    await response.body?.cancel();
    return response.status;
  }

  send(method: string, path: string, body?: object): Promise<unknown> {
    return this.request(method, `/api/v1/${path}`, body);
  }

  private async request(method: string, route: string, body?: object): Promise<unknown> {
    const response = await fetch(new URL(route, this.base), {
      body: body === undefined ? undefined : JSON.stringify(body),
      headers: {
        Cookie: this.cookie,
        ...(body === undefined
          ? {}
          : { "Content-Type": "application/json", Origin: this.base.origin }),
      },
      method,
    });
    const text = await response.text();
    if (!response.ok) {
      const code = refusalCode(text) ?? "";
      throw new Refused(`${method} ${route.split("?")[0]}: ${response.status} ${code}`.trimEnd());
    }
    return text === "" ? undefined : JSON.parse(text);
  }

  async references(key: string): Promise<GraphEdge[]> {
    return parseReferencesAnswer(
      await this.send("GET", `references?${new URLSearchParams({ to: `dispatch://${key}` })}`)
    );
  }

  /** How many blocks the document `id` holds. */
  async blocks(id: string): Promise<number> {
    const answer = await this.send("GET", `artifacts/${id}/blocks`);
    if (!Array.isArray(answer)) throw new Error("the preview's blocks of a document are no list");
    return answer.length;
  }

  /** The id of the first kind of the preview's lens catalogue, which only v2 reads. */
  async lensKind(): Promise<string> {
    const answer = await this.request("GET", "/api/v2/lens-kinds");
    const first =
      typeof answer === "object" &&
      answer !== null &&
      "items" in answer &&
      Array.isArray(answer.items)
        ? (answer.items[0] as unknown)
        : undefined;
    if (
      typeof first === "object" &&
      first !== null &&
      "id" in first &&
      typeof first.id === "string"
    ) {
      return first.id;
    }
    throw new Error("the preview's lens catalogue holds no kind");
  }
}

/** The `key` a create of an issue answered with. */
function createdKey(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "key" in answer) {
    const { key } = answer;
    if (typeof key === "string") return key;
  }
  throw new Error("the create's answer names no key");
}

/** The id of the spec a create or a read of an issue answered with. */
export function createdSpec(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "primary_artifact_id" in answer) {
    const { primary_artifact_id: id } = answer;
    if (typeof id === "string" && id !== "") return id;
  }
  throw new Error("the issue's answer names no spec");
}

/** The id and the slug of the document an upload answered with (`{artifact, version}`). */
function createdDocument(answer: unknown): { id: string; slug: string } {
  const artifact =
    typeof answer === "object" && answer !== null && "artifact" in answer
      ? answer.artifact
      : undefined;
  if (typeof artifact === "object" && artifact !== null && "id" in artifact && "slug" in artifact) {
    const { id, slug } = artifact;
    if (typeof id === "string" && typeof slug === "string") return { id, slug };
  }
  throw new Error("the upload's answer names no document");
}

/** `count` paragraphs, each naming the issue `key`. */
function linkParagraphs(key: string, count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => `Link ${from + index + 1}: dispatch://${key}`);
}

/** The paragraphs of a document that holds `blocks` blocks, `links` first and every other one made
 *  words. */
function documentText(links: readonly string[], blocks: number): string {
  const plain = Array.from(
    { length: Math.max(0, blocks - links.length) },
    (_, index) => `Seeded paragraph ${index + 1}, which names no issue.`
  );
  const text = [...links, ...plain].join("\n\n");
  return text === "" ? "A document the seeder wrote." : text;
}

/** Makes the stand-in of production's key at `position`, an issue of `ACME` whose spec holds
 *  `specBlocks` blocks, those of production's issue's spec, none of them a link: a first run
 *  writes the links of production's spec into the stand-in as a document of their own, as
 *  `seedStandIn`'s plan for a new stand-in has them. */
export async function createStandIn(
  preview: Preview,
  position: number,
  specBlocks: number
): Promise<string> {
  return createdKey(
    await preview.send("POST", "issues", {
      force: true,
      project: FIRST_STAND_IN,
      spec: documentText([], specBlocks),
      title: `Stand-in issue ${position + 1} of the seeded preview`,
    })
  );
}

/** The stand-in `standIn`'s own spec, its issue's primary document, read on the preview against
 *  `production`, the blocks of production's issue's spec. */
export async function specCount(
  preview: Preview,
  standIn: string,
  production: number | null
): Promise<SpecCount> {
  const held = await preview.blocks(createdSpec(await preview.send("GET", `issues/${standIn}`)));
  return { preview: held, production, verdict: held >= (production ?? 0) ? "met" : "short" };
}

/** An ask's options at most, so an ask holds its question and as many parts. */
const ASK_OPTIONS = 8;

/** The paragraphs of one comment or message at most. */
const BODY_PARAGRAPHS = 400;

/** The kinds the seeder writes; a link of any other kind is counted and not written. */
const WRITTEN_KINDS = new Set([
  "document block",
  "comment block",
  "message block",
  "ask part",
  "attached document",
  "child issue",
  "blocker",
  "part_of from lens",
]);

/** What the seeder wrote into one stand-in, or could not: each by its stand-in project and kind,
 *  never by production's source. */
export interface Seeding {
  readonly written: { on: string; links: Record<string, number> }[];
  readonly unwritten: { project: string; kind: string; links: number }[];
  readonly refusals: string[];
}

/** Writes each source of `plan` into the preview, as links into the stand-in issue `standIn`: a
 *  source of the issue's own on the stand-in, any other on `sourceIssue(project)`, an issue of its
 *  stand-in project, and a lens as a lens on the stand-in, of the first kind the preview's lens
 *  catalogue holds. */
export async function writePlan(
  preview: Preview,
  standIn: string,
  plan: readonly SeedEntry[],
  sourceIssue: (project: string) => Promise<string>,
  run: string
): Promise<Seeding> {
  const seeding: Seeding = { refusals: [], unwritten: [], written: [] };
  let documents = 0;
  let lensKind: string | undefined;
  const document = async (on: string, links: number, blocks: number) => {
    documents += 1;
    return createdDocument(
      await preview.send("POST", `issues/${on}/artifacts`, {
        content: documentText(linkParagraphs(standIn, links), blocks),
        name: `seeded-${standIn.toLowerCase()}-${run.toLowerCase()}-${documents}.md`,
      })
    );
  };
  for (const entry of plan) {
    try {
      const { links } = entry;
      const on = async () => (entry.own ? standIn : await sourceIssue(entry.project));
      for (const [kind, count] of Object.entries(links)) {
        if (!WRITTEN_KINDS.has(kind)) {
          seeding.unwritten.push({ kind, links: count, project: entry.project });
        }
      }
      const attached = links["attached document"] ?? 0;
      const blocks = links["document block"] ?? 0;
      if (attached > 0) {
        for (let index = 0; index < attached; index++) {
          const held = index === 0 ? blocks : 0;
          await document(standIn, held, index === 0 ? Math.max(entry.blocks, held) : 0);
          seeding.written.push({
            links: { "attached document": 1, ...(held > 0 ? { "document block": held } : {}) },
            on: standIn,
          });
        }
      } else if (blocks > 0) {
        const where = await on();
        await document(where, blocks, Math.max(entry.blocks, blocks));
        seeding.written.push({
          links: {
            ...(where === standIn ? { "attached document": 1 } : {}),
            "document block": blocks,
          },
          on: where,
        });
      }
      for (const [kind, path] of [
        ["comment block", "comments"],
        ["message block", "messages"],
      ] as const) {
        const count = links[kind] ?? 0;
        for (let from = 0; from < count; from += BODY_PARAGRAPHS) {
          const paragraphs = linkParagraphs(standIn, Math.min(BODY_PARAGRAPHS, count - from), from);
          const where = await on();
          await preview.send("POST", `issues/${where}/${path}`, { body: paragraphs.join("\n\n") });
          seeding.written.push({ links: { [kind]: paragraphs.length }, on: where });
        }
      }
      const parts = links["ask part"] ?? 0;
      for (let from = 0; from < parts; from += ASK_OPTIONS + 1) {
        const [question, ...options] = linkParagraphs(
          standIn,
          Math.min(ASK_OPTIONS + 1, parts - from),
          from
        ) as [string, ...string[]];
        const where = await on();
        await preview.send("POST", `issues/${where}/asks`, {
          options: options.map((label) => ({ label })),
          question: `A seeded question. ${question}`,
        });
        seeding.written.push({ links: { "ask part": options.length + 1 }, on: where });
      }
      for (let index = 0; index < (links["child issue"] ?? 0); index++) {
        const made = createdKey(
          await preview.send("POST", "issues", {
            force: true,
            parent: standIn,
            project: entry.project,
            title: `A child of ${standIn} the seeder wrote`,
          })
        );
        seeding.written.push({ links: { "child issue": 1 }, on: made });
      }
      for (let index = 0; index < (links.blocker ?? 0); index++) {
        const made = createdKey(
          await preview.send("POST", "issues", {
            blocked_by: [standIn],
            force: true,
            project: entry.project,
            title: `An issue blocked by ${standIn} the seeder wrote`,
          })
        );
        seeding.written.push({ links: { blocker: 1 }, on: made });
      }
      for (let index = 0; index < (links["part_of from lens"] ?? 0); index++) {
        lensKind ??= await preview.lensKind();
        await preview.send("POST", `issues/${standIn}/lenses`, {
          kind: lensKind,
          on: `dispatch://${standIn}`,
          verdict: "A seeded lens on the stand-in.",
        });
        seeding.written.push({ links: { "part_of from lens": 1 }, on: standIn });
      }
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      seeding.refusals.push(error.message);
    }
  }
  return seeding;
}

/** The stand-in document among the sources of `edges`, the links into the stand-in `standIn`, that
 *  holds the blocks of each of `documents`, production's source documents in the order a first run
 *  writes them; undefined where none does. Within each stand-in project, the issue's own documents
 *  apart from the others, the `n`th of `documents` is the `n`th document the seeder wrote, in the
 *  order it wrote them: a rerun writes none of them, so it finds them by their names. */
function pairDocuments(
  standIn: string,
  documents: readonly SourceDocument[],
  edges: readonly GraphEdge[]
): (LinkSource | undefined)[] {
  // The preview names a document by its name's slug, so `writePlan`'s
  // `seeded-<stand-in>-<run>-<n>.md` reads back as `…/artifact/seeded-<stand-in>-<run>-<n>-md`,
  // with `-<k>` after it where that slug was taken.
  const name = new RegExp(
    `/artifact/seeded-${standIn.toLowerCase()}-([0-9]{8}t[0-9]{6}z)-([0-9]+)-md(?:-[0-9]+)?$`
  );
  const written = linkSources(edges, standIn)
    .flatMap((source) => {
      const read = name.exec(source.key);
      return read === null ? [] : [{ n: Number(read[2]), run: read[1] as string, source }];
    })
    .sort((a, b) => (a.run < b.run ? -1 : a.run > b.run ? 1 : a.n - b.n));
  const mirrors = new Map<string, LinkSource[]>();
  for (const { source } of written) {
    const group = `${source.project}\n${source.own}`;
    const queue = mirrors.get(group) ?? [];
    queue.push(source);
    mirrors.set(group, queue);
  }
  return documents.map((document) => mirrors.get(`${document.project}\n${document.own}`)?.shift());
}

/** Each of `documents`, production's source documents of the stand-in `standIn` in the order a
 *  first run writes them, against the stand-in document that holds its blocks on the preview
 *  (`pairDocuments`), whose blocks it reads. */
export async function documentCounts(
  preview: Preview,
  standIn: string,
  documents: readonly SourceDocument[],
  edges: readonly GraphEdge[]
): Promise<DocumentCount[]> {
  const mirrors = pairDocuments(standIn, documents, edges);
  const counts: DocumentCount[] = [];
  for (const [index, document] of documents.entries()) {
    const mirror = mirrors[index];
    const held = mirror?.document === undefined ? null : await preview.blocks(mirror.document);
    counts.push({
      document: mirror?.key ?? null,
      links: document.links,
      own: document.own,
      preview: held,
      production: document.blocks,
      project: document.project,
      verdict: held !== null && held >= (document.blocks ?? document.links) ? "met" : "short",
    });
  }
  return counts;
}

/** Appends `count` paragraphs that name no issue to the end of the preview's document `id`. */
async function appendBlocks(preview: Preview, id: string, count: number): Promise<void> {
  await preview.send("POST", `artifacts/${id}/edits`, {
    ops: [
      {
        after: "end",
        markdown: Array.from(
          { length: count },
          (_, index) => `Added paragraph ${index + 1}, which names no issue.`
        ).join("\n\n"),
        op: "insert",
      },
    ],
    summary: "Blocks the production document this one stands in for gained since it was written.",
  });
}

/** Brings each of `documents` that `counts`, read from `edges`, finds short of production's blocks
 *  up to them, since production moves after a run writes: a stand-in document that holds too few
 *  gets the blocks it lacks at its end, and a production document with none gets one, with its
 *  links and blocks, where a first run writes it, named after the `from` documents this run wrote
 *  so it sorts after every earlier one and the record pairs it. A refusal is said and passed over,
 *  and the record shows that document short. */
export async function topUpDocuments(options: {
  readonly preview: Preview;
  readonly standIn: string;
  readonly documents: readonly SourceDocument[];
  readonly counts: readonly DocumentCount[];
  readonly edges: readonly GraphEdge[];
  readonly sourceIssue: (project: string) => Promise<string>;
  readonly run: string;
  readonly from: number;
  readonly say: (line: string) => void;
}): Promise<TopUp[]> {
  const { preview, standIn } = options;
  const mirrors = pairDocuments(standIn, options.documents, options.edges);
  const toppedUp: TopUp[] = [];
  let n = options.from;
  for (const [index, count] of options.counts.entries()) {
    if (count.verdict === "met") continue;
    const wanted = Math.max(count.production ?? count.links, count.links);
    const mirror = mirrors[index];
    try {
      if (mirror?.document !== undefined) {
        const added = wanted - (count.preview ?? 0);
        await appendBlocks(preview, mirror.document, added);
        toppedUp.push({ added, document: mirror.key, written: false });
        continue;
      }
      n += 1;
      const on = count.own ? standIn : await options.sourceIssue(count.project);
      const { slug } = createdDocument(
        await preview.send("POST", `issues/${on}/artifacts`, {
          content: documentText(linkParagraphs(standIn, count.links), wanted),
          name: `seeded-${standIn.toLowerCase()}-${options.run.toLowerCase()}-${n}.md`,
        })
      );
      toppedUp.push({
        added: wanted,
        document: `dispatch://${on}/artifact/${slug}`,
        written: true,
      });
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      options.say(`refused ${error.message}`);
    }
  }
  return toppedUp;
}

/** Brings the stand-in `standIn`'s own spec up to production's spec blocks where `spec`, read
 *  before, finds it short; undefined where it is met. */
export async function topUpSpec(
  preview: Preview,
  standIn: string,
  spec: SpecCount
): Promise<TopUp | undefined> {
  if (spec.verdict === "met") return undefined;
  const added = (spec.production ?? 0) - spec.preview;
  const id = createdSpec(await preview.send("GET", `issues/${standIn}`));
  await appendBlocks(preview, id, added);
  return { added, document: `dispatch://${standIn}/spec`, written: false };
}

/** Makes each of `projects` the preview lacks. */
export async function ensureProjects(preview: Preview, projects: readonly string[]): Promise<void> {
  const answer = await preview.send("GET", "projects");
  if (!Array.isArray(answer)) throw new Error("the preview's project list holds no projects");
  const held = new Set(
    answer.flatMap((row: unknown) =>
      typeof row === "object" && row !== null && "key" in row && typeof row.key === "string"
        ? [row.key]
        : []
    )
  );
  for (const project of projects) {
    if (project === "-" || held.has(project)) continue;
    await preview.send("POST", "projects", { key: project, name: `Stand-in ${project}` });
  }
}

/** How long the seeder waits out the secrets broker, at most, across one read of production. */
const RATE_LIMIT_WAIT_MS = 300_000;

/** The answer of `send`, sent again while the secrets broker refuses this pod's token trade for
 *  its rate (`RATE_LIMITED`) or cannot be reached (`BROKER_UNAVAILABLE`), after the wait the
 *  refusal names (`trading again in <n> s`, or `try again in a minute`, else 10 s), until
 *  `RATE_LIMIT_WAIT_MS` have been waited: each `dispatch api` trades a token, every role of the
 *  pod trades with the same machine token, and the seeder reads production once for each source
 *  document. Any other refusal is answered at once. */
export async function throughRateLimit(
  send: () => Promise<{ body: unknown } | { refusal: string }>,
  sleep: (ms: number) => Promise<void> = Bun.sleep
): Promise<{ body: unknown } | { refusal: string }> {
  let waited = 0;
  for (;;) {
    const answer = await send();
    if (!("refusal" in answer)) return answer;
    const { refusal } = answer;
    if (!refusal.includes("RATE_LIMITED") && !refusal.includes("BROKER_UNAVAILABLE")) return answer;
    if (waited >= RATE_LIMIT_WAIT_MS) return answer;
    const seconds = /trading again in (\d+) s/.exec(refusal)?.[1];
    const wait =
      seconds !== undefined
        ? Number(seconds) * 1000
        : refusal.includes("try again in a minute")
          ? 60_000
          : 10_000;
    await sleep(wait);
    waited += wait;
  }
}

/** Production, read with this pod's own credential through the `dispatch` command (`dispatch api`),
 *  which signs each request as the session the pod runs: a bare bearer token of that credential
 *  answers nothing, since the broker binds it to a key that signs each request. */
class Production {
  private constructor() {}

  static async open(preview: URL): Promise<Production> {
    const address = process.env.DISPATCH_URL ?? "";
    if (address === "") throw new UsageError("set DISPATCH_URL, as the dispatch command reads it");
    if (new URL(address).origin === preview.origin)
      throw new UsageError(
        "the preview address is production's: the seeder writes to a preview only"
      );
    return new Production();
  }

  /** The answer of `path`, or the refusal's code and words where `dispatch api` refused it. */
  private send(path: string): Promise<{ body: unknown } | { refusal: string }> {
    return throughRateLimit(async () => {
      const run = Bun.spawn(["dispatch", "api", "--path", path], {
        stderr: "pipe",
        stdout: "pipe",
      });
      const [body, errors, exit] = await Promise.all([
        new Response(run.stdout).text(),
        new Response(run.stderr).text(),
        run.exited,
      ]);
      if (exit !== 0) return { refusal: (errors.trim() || body.trim()).split("\n")[0] ?? "" };
      return { body: JSON.parse(body) };
    });
  }

  private async read(path: string, what: string): Promise<unknown> {
    const answer = await this.send(path);
    if ("refusal" in answer)
      throw new Error(`production's read of ${what} failed: ${answer.refusal}`);
    return answer.body;
  }

  async references(key: string, position: number): Promise<GraphEdge[]> {
    return parseReferencesAnswer(
      await this.read(
        `/api/v1/references?${new URLSearchParams({ to: `dispatch://${key}` })}`,
        `the links into key ${position + 1}`
      )
    );
  }

  /** Each document's count of blocks, read once: the spec of an issue is asked for before its
   *  stand-in is made and again with the issue's other source documents. */
  private readonly blockCounts = new Map<string, number | null>();

  /** How many blocks the document `id` holds: 0 for a file or a picture (`NOT_DOCUMENT`), which
   *  holds none, and null where production refuses this pod the document (`ARTIFACT_NOT_FOUND`: a
   *  document of a project its credential does not read, whose blocks still link the issue in the
   *  whole read), whose stand-in then holds its linking blocks alone. */
  async blocks(id: string): Promise<number | null> {
    const held = this.blockCounts.get(id);
    if (held !== undefined) return held;
    const answer = await this.send(`/api/v1/artifacts/${id}/blocks`);
    let count: number | null;
    if (!("refusal" in answer)) {
      count = Array.isArray(answer.body) ? answer.body.length : 0;
    } else if (answer.refusal.startsWith("NOT_DOCUMENT")) {
      count = 0;
    } else if (answer.refusal.startsWith("ARTIFACT_NOT_FOUND")) {
      this.unreadDocuments += 1;
      count = null;
    } else {
      throw new Error(`production's read of a source document's blocks failed: ${answer.refusal}`);
    }
    this.blockCounts.set(id, count);
    return count;
  }

  /** How many source documents production refused this pod (`blocks`). */
  unreadDocuments = 0;
}

/** How long after the log command ended it is run again. */
const LOG_AGAIN_MS = 1000;

/** The time and the `PREVIEW-TUPLES <key> <n>` line that `line` holds, a line of the log command
 *  run with `--timestamps`, which writes each line's RFC 3339 time and a space before it; undefined
 *  for any other line. A `PREVIEW-TUPLES` line with no time is a usage error: its copies cannot be
 *  told from each other, so a count that did not move would read as no new line. */
export function parseTimedTuplesLine(
  line: string
): { at: string; key: string; tuples: number } | undefined {
  const space = line.indexOf(" ");
  const at = line.slice(0, Math.max(0, space));
  if (isTimestamp(at)) {
    const read = parseTuplesLine(line.slice(space + 1));
    return read === undefined ? undefined : { at, ...read };
  }
  if (parseTuplesLine(line) !== undefined) {
    throw new UsageError(
      "the log command printed a PREVIEW-TUPLES line with no time: run it with --timestamps (kubectl logs --timestamps ...)"
    );
  }
  return undefined;
}

/** The preview Job's `PREVIEW-TUPLES` lines, as the log command prints them with kubectl's times,
 *  the command run again a second after it ends. A line of a key is new where its time is later
 *  than that of the key's newest line read, so a run that prints the whole log again, a log the
 *  kubelet rotated, a `--since` window and a follow each read every line once. */
export class TuplesLog {
  /** Each key's newest line read: its time, its count, and how many new lines of the key came. */
  private readonly newest = new Map<string, { at: string; tuples: number; lines: number }>();
  private failure: Error | undefined;
  private process: Bun.Subprocess<"ignore", "pipe", "inherit"> | undefined;
  private stopped = false;
  private wake: (() => void) | undefined;

  constructor(private readonly command: readonly string[]) {
    void this.follow();
  }

  private async follow(): Promise<void> {
    try {
      while (!this.stopped) {
        const process = Bun.spawn([...this.command], {
          stderr: "inherit",
          stdin: "ignore",
          stdout: "pipe",
        });
        this.process = process;
        const decoder = new TextDecoder();
        const reader = process.stdout.getReader();
        let partial = "";
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          const lines = (partial + decoder.decode(value, { stream: true })).split("\n");
          partial = lines.pop() ?? "";
          for (const line of lines) this.see(line);
        }
        this.see(partial + decoder.decode());
        await process.exited;
        if (!this.stopped) await Bun.sleep(LOG_AGAIN_MS);
      }
    } catch (error) {
      // Nothing awaits this loop: the waiting `next` throws what stopped it.
      this.failure = error instanceof Error ? error : new Error(String(error));
      this.stop();
      this.wake?.();
    }
  }

  private see(line: string): void {
    const read = parseTimedTuplesLine(line);
    if (read === undefined) return;
    const held = this.newest.get(read.key);
    if (held !== undefined && compareTimestamps(read.at, held.at) <= 0) return;
    this.newest.set(read.key, { at: read.at, lines: (held?.lines ?? 0) + 1, tuples: read.tuples });
    this.wake?.();
  }

  /** The count of `key` the next new line read after now names, waiting at most `timeoutMs`. */
  async next(key: string, timeoutMs: number): Promise<number> {
    const before = this.newest.get(key)?.lines ?? 0;
    const until = Date.now() + timeoutMs;
    for (;;) {
      const held = this.newest.get(key);
      if (held !== undefined && held.lines > before) return held.tuples;
      if (this.failure !== undefined) throw this.failure;
      if (Date.now() >= until) {
        throw new Error(
          `the preview's log printed no PREVIEW-TUPLES line of ${key} in ${timeoutMs / 1000} s`
        );
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      const timer = setTimeout(resolve, Math.max(0, until - Date.now()));
      this.wake = resolve;
      await promise;
      clearTimeout(timer);
      this.wake = undefined;
    }
  }

  stop(): void {
    this.stopped = true;
    this.process?.kill();
  }
}

/** How long the seeder waits for the next `PREVIEW-TUPLES` line of a stand-in: the Job prints one
 *  every 30 s, after the count's statement has run for each issue. */
const TUPLES_WAIT_MS = 180_000;

/** The most rounds of tuple writes for one stand-in. */
const CHURN_ROUNDS = 200;

/** How the seeder waits for the private stand-in project to be private: every 10 s, 5 minutes at
 *  most. */
const PRIVATE_INTERVAL_MS = 10_000;
const PRIVATE_TIMEOUT_MS = 300_000;

const USAGE = `usage: DISPATCH_URL=... \\
       bun packages/dispatch/e2e/preview-links-seed.ts <preview address> <KEY>[=<tuples>]... \\
       [--login <login>] [--reader <login>] [--seeded <file>] [--settle <seconds>] \\
       [--churn <paragraphs>] [-- <preview log command>...]
  <KEY>=<tuples>       write block links until the stand-in holds this many tuples
  --login <login>      write the preview as this person, who owns ${PRIVATE_STAND_IN} (default ${DEFAULT_WRITER})
  --reader <login>     the person the reading signs in as, whom ${PRIVATE_STAND_IN} leaves out (default ${DEFAULT_READER})
  --seeded <file>      reuse the stand-in issues a previous run's PREVIEW-LINKS-SEEDED line names
  --settle <seconds>   how long to read the preview's counts again until each is production's
                       (default 600)
  --churn <paragraphs> block links a round of tuple writes adds (default 200)
  -- <command>...      prints the preview pod's log with kubectl's time before each line, which
                       holds the PREVIEW-TUPLES lines (kubectl -n <namespace> logs --timestamps
                       pod/<pod>); needed where a key names tuples`;

interface Options {
  readonly preview: URL;
  readonly keys: readonly { readonly key: string; readonly tuples: number }[];
  readonly writer: string;
  readonly reader: string;
  readonly seeded: readonly string[] | undefined;
  readonly settleMs: number;
  readonly churn: number;
  readonly logCommand: readonly string[];
}

function whole(flag: string, raw: string | undefined, fallback: number, least: number): number {
  if (raw === undefined) return fallback;
  const value = Number(raw);
  if (!Number.isInteger(value) || value < least) {
    throw new UsageError(`${flag} is a whole number of at least ${least}, not ${raw}`);
  }
  return value;
}

/** The flags and positionals before `--`, as `parseArgs` reads them; a refusal is a usage
 *  error. */
function readArgs(args: string[]) {
  try {
    return parseArgs({
      allowPositionals: true,
      args,
      options: {
        churn: { type: "string" },
        help: { short: "h", type: "boolean" },
        login: { type: "string" },
        reader: { type: "string" },
        seeded: { type: "string" },
        settle: { type: "string" },
      },
      strict: true,
    });
  } catch (error) {
    throw new UsageError(error instanceof Error ? error.message : String(error));
  }
}

export function parseOptions(argv: readonly string[]): Options | "help" {
  const split = argv.indexOf("--");
  const { positionals, values } = readArgs(split < 0 ? [...argv] : argv.slice(0, split));
  if (values.help) return "help";
  const [address, ...named] = positionals;
  if (address === undefined || named.length === 0)
    throw new UsageError("name the preview and each issue");
  let preview: URL;
  try {
    preview = new URL(address);
  } catch {
    throw new UsageError(`${address} is no address`);
  }
  const keys = named.map((word) => {
    const [key = "", tuples] = word.split("=");
    if (!isIssueKey(key)) throw new UsageError(`${key} is no issue key`);
    return { key, tuples: whole(`the tuples of ${key}`, tuples, 0, 1) };
  });
  if (new Set(keys.map(({ key }) => key)).size !== keys.length)
    throw new UsageError("name each issue once");
  const writer = values.login ?? DEFAULT_WRITER;
  const reader = values.reader ?? DEFAULT_READER;
  if (writer === reader) throw new UsageError("the reader is another person than the writer");
  const logCommand = split < 0 ? [] : argv.slice(split + 1);
  if (keys.some(({ tuples }) => tuples > 0) && logCommand.length === 0) {
    throw new UsageError("a key names tuples: name the preview's log command after --");
  }
  const seeded =
    values.seeded === undefined ? undefined : seededStandIns(readFileSync(values.seeded, "utf8"));
  if (seeded !== undefined && seeded.length !== keys.length) {
    throw new UsageError(`--seeded names ${seeded.length} stand-ins for ${keys.length} keys`);
  }
  return {
    churn: whole("--churn", values.churn, 200, 4),
    keys,
    logCommand,
    preview,
    reader,
    seeded,
    settleMs: whole("--settle", values.settle, 600, 0) * 1000,
    writer,
  };
}

/** Writes rounds of block links into `standIn` until the preview's count of its tuples reaches
 *  `target`, and, with `changeOnce`, until a round removes and retargets links: each round a
 *  document on the issue `on` answers whose `churn` paragraphs link the stand-in, and the last
 *  round's document again with a quarter of its links retargeted to `decoy`. */
async function writeTuples(
  preview: Preview,
  log: Pick<TuplesLog, "next">,
  standIn: string,
  target: number,
  changeOnce: boolean,
  on: () => Promise<string>,
  decoy: string,
  churn: number,
  run: string
): Promise<{ before: number; last: number; rounds: TuplesRound[] }> {
  const names: string[] = [];
  return churnUntil({
    changeOnce,
    nextTuples: () => log.next(standIn, TUPLES_WAIT_MS),
    rounds: CHURN_ROUNDS,
    target,
    write: async (round) => {
      const where = await on();
      const name = `tuples-${standIn.toLowerCase()}-${run.toLowerCase()}-${round + 1}.md`;
      await preview.send("POST", `issues/${where}/artifacts`, {
        content: linkParagraphs(standIn, churn).join("\n\n"),
        name,
      });
      const last = names.at(-1);
      names.push(name);
      if (last === undefined) return { removed: 0, retargeted: 0, written: churn };
      const moved = Math.floor(churn / 4);
      await preview.send("POST", `issues/${where}/artifacts`, {
        content: [
          ...linkParagraphs(decoy, moved),
          ...linkParagraphs(standIn, churn - moved, moved),
        ].join("\n\n"),
        name: last,
      });
      return { removed: moved, retargeted: moved, written: churn };
    },
  });
}

/** What `seedStandIn` did for one stand-in: the preview's counts before it wrote, production's
 *  source documents in the order a first run writes them, its writes and its tuples. */
export interface StandInSeeding {
  readonly before: LinkCounts;
  readonly documents: readonly SourceDocument[];
  readonly seeding: Seeding;
  readonly tuples: TuplesReport;
}

/** Writes into the stand-in `standIn` the sources of production's (`sources` and `counts`, both
 *  under stand-in projects) the preview lacks, each source document holding at least the blocks
 *  `production` reads of it, then, where `target` names tuples, rounds of block links until `log`
 *  reads that many; a stand-in this run `made` also gets rounds until one removes and retargets
 *  links, as production's links were written and then removed or changed. A stand-in that holds
 *  every link gets no write, and one a run before made whose tuples meet the target no round, so
 *  a rerun reads production and the preview again and writes nothing. */
export async function seedStandIn(options: {
  readonly preview: Preview;
  readonly production: { blocks(id: string): Promise<number | null> };
  readonly log: Pick<TuplesLog, "next"> | undefined;
  readonly standIn: string;
  readonly made: boolean;
  readonly sources: readonly LinkSource[];
  readonly counts: LinkCounts;
  readonly target: number;
  readonly sourceIssue: (project: string) => Promise<string>;
  readonly decoy: string;
  readonly churn: number;
  readonly run: string;
  readonly say: (line: string) => void;
}): Promise<StandInSeeding> {
  const { preview, standIn, target } = options;
  const before = linkCounts(await preview.references(standIn));
  const blocks = new Map<string, number | null>();
  for (const source of options.sources) {
    const { links } = source;
    if (source.document === undefined) continue;
    if ((links["document block"] ?? 0) + (links["attached document"] ?? 0) > 0) {
      blocks.set(source.key, await options.production.blocks(source.document));
    }
  }
  const blocksOf = (source: LinkSource) => blocks.get(source.key) ?? 0;
  const plan = seedPlan(options.sources, options.counts, before, blocksOf);
  options.say(`${standIn} lacks ${plan.length} sources`);
  const seeding = await writePlan(preview, standIn, plan, options.sourceIssue, options.run);
  for (const refusal of seeding.refusals) options.say(`refused ${refusal}`);
  const tuples: TuplesReport =
    target > 0 && options.log !== undefined
      ? {
          target,
          ...(await writeTuples(
            preview,
            options.log,
            standIn,
            target,
            options.made,
            () => options.sourceIssue(FIRST_STAND_IN),
            options.decoy,
            options.churn,
            options.run
          )),
        }
      : { before: null, last: null, rounds: [], target };
  // A first run's plan, for a new stand-in that holds one link, its spec attached to it: the
  // documents that run wrote, in the order it wrote them. It drops production's own spec where
  // only that attached link stands in for it, and keeps the spec where it also cites the issue.
  const fresh = { "attached document": { [issueProject(standIn)]: 1 } };
  const documents = seedPlan(options.sources, options.counts, fresh, blocksOf)
    .filter(({ links }) => (links["document block"] ?? 0) + (links["attached document"] ?? 0) > 0)
    .map((entry) => ({
      blocks: blocks.get(entry.key) ?? null,
      links: entry.links["document block"] ?? 0,
      own: entry.own,
      project: entry.project,
    }));
  return { before, documents, seeding, tuples };
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options;
  let production: Production;
  let preview: Preview;
  let reader: Preview;
  try {
    const parsed = parseOptions(argv);
    if (parsed === "help") {
      console.log(USAGE);
      return 0;
    }
    options = parsed;
    production = await Production.open(options.preview);
    preview = await Preview.signIn(options.preview, options.writer);
    reader = await Preview.signIn(options.preview, options.reader);
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(`preview-links-seed: ${error.message}\n${USAGE}`);
      return 2;
    }
    console.error(`preview-links-seed: ${error instanceof Error ? error.message : String(error)}`);
    return 1;
  }
  const started = Date.now();
  const run = runStamp();
  const log = options.logCommand.length === 0 ? undefined : new TuplesLog(options.logCommand);
  try {
    // Production, read whole first: the map of projects needs every key's links.
    const readings: { edges: GraphEdge[]; key: string; sources: LinkSource[] }[] = [];
    for (const [position, { key }] of options.keys.entries()) {
      const edges = await production.references(key, position);
      readings.push({ edges, key, sources: linkSources(edges, key) });
    }
    const totals: Record<string, number> = {};
    for (const { edges } of readings) {
      for (const edge of edges) {
        const project = sourceProject(edge);
        totals[project] = (totals[project] ?? 0) + 1;
      }
    }
    // parseOptions refuses a command that names no key, so the first is there.
    const map = standInProjects(issueProject(options.keys[0]?.key ?? ""), totals);
    const standInsOfProjects = [...new Set([...Object.values(map), PRIVATE_STAND_IN])].filter(
      (project) => project !== "-"
    );
    await ensureProjects(preview, standInsOfProjects);

    // The private stand-in project, made private by the preview's Job, before any link is
    // written: its first issue, whose spec the reader is refused once it is private.
    const privateAnswer = await preview.send("POST", "issues", {
      force: true,
      project: PRIVATE_STAND_IN,
      title: "The first issue of the private stand-in project",
    });
    const privateIssue = createdKey(privateAnswer);
    const privateSpec = createdSpec(privateAnswer);
    console.error(`preview-links-seed: waiting for ${PRIVATE_STAND_IN} to be private`);
    await waitUntilPrivate({
      intervalMs: PRIVATE_INTERVAL_MS,
      status: () => reader.status(`artifacts/${privateSpec}`),
      timeoutMs: PRIVATE_TIMEOUT_MS,
      what: `GET /api/v1/artifacts/${privateSpec} (${privateIssue}'s spec) as ${options.reader}`,
    });

    const sourceIssues = new Map<string, string>([[PRIVATE_STAND_IN, privateIssue]]);
    const sourceIssue = async (project: string) => {
      const held = sourceIssues.get(project);
      if (held !== undefined) return held;
      const made = createdKey(
        await preview.send("POST", "issues", {
          force: true,
          project,
          title: `Sources the seeder wrote in ${project}`,
        })
      );
      sourceIssues.set(project, made);
      return made;
    };
    const decoy = createdKey(
      await preview.send("POST", "issues", {
        force: true,
        project: FIRST_STAND_IN,
        title: "The issue the seeder retargets block links to",
      })
    );

    // Each stand-in as it was written, with production's counts and source documents by stand-in
    // project, which name no production project, and the blocks of production's issue's own spec
    // (undefined where its links hold none), for the closing record.
    const tracked: (StandInSeeding & {
      readonly standIn: string;
      readonly production: LinkCounts;
      readonly specBlocks: number | null | undefined;
    })[] = [];
    let seeded = true;
    const say = (line: string) => console.error(`preview-links-seed: ${line}`);
    for (const [position, { edges, key, sources }] of readings.entries()) {
      const spec = sources.find((source) => source.key === `dispatch://${key}/spec`);
      const specBlocks =
        spec?.document === undefined ? undefined : await production.blocks(spec.document);
      const standIn =
        options.seeded?.[position] ?? (await createStandIn(preview, position, specBlocks ?? 0));
      const productionCounts = countsUnder(linkCounts(edges), map);
      if (!Object.values(map).includes(PRIVATE_STAND_IN)) {
        // Production's links come from one project: the private stand-in holds a blocker of each
        // stand-in all the same, a row the reader's list withholds.
        productionCounts.blocker = { ...productionCounts.blocker, [PRIVATE_STAND_IN]: 1 };
      }
      const mapped = sources.map((source) => ({
        ...source,
        project: map[source.project] ?? source.project,
      }));
      if (!Object.values(map).includes(PRIVATE_STAND_IN)) {
        mapped.push({
          document: undefined,
          key: `made:${PRIVATE_STAND_IN}`,
          links: { blocker: 1 },
          newest: new Date(0).toISOString(),
          own: false,
          project: PRIVATE_STAND_IN,
        });
      }
      const done = await seedStandIn({
        churn: options.churn,
        counts: productionCounts,
        decoy,
        log,
        made: options.seeded?.[position] === undefined,
        preview,
        production,
        run,
        say,
        sourceIssue,
        sources: mapped,
        standIn,
        target: options.keys[position]?.tuples ?? 0,
      });
      if (production.unreadDocuments > 0)
        console.error(
          `preview-links-seed: production refused this pod ${production.unreadDocuments} source documents so far; each stand-in holds their linking blocks alone`
        );
      tracked.push({ ...done, production: productionCounts, specBlocks, standIn });
      if (done.seeding.unwritten.length > 0) seeded = false;
    }

    // The preview indexes what a write holds after it answers, so each stand-in's links are read
    // again until each count is production's or the time is up; its source documents are found
    // among the links of the last read.
    const deadline = Date.now() + options.settleMs;
    let reads: {
      readonly edges: GraphEdge[];
      readonly kinds: StandInReport["kinds"];
      readonly stand: (typeof tracked)[number];
    }[] = [];
    for (;;) {
      reads = [];
      for (const stand of tracked) {
        const edges = await preview.references(stand.standIn);
        const kinds = compareCounts(stand.production, stand.before, linkCounts(edges));
        reads.push({ edges, kinds, stand });
      }
      if (countsMet(reads) || Date.now() >= deadline) break;
      await Bun.sleep(Math.min(10_000, Math.max(0, deadline - Date.now())));
    }
    // Production moves after a run writes, so each stand-in document and spec short of production's
    // blocks is brought up to them, and the record reads the preview again once its links hold
    // every document this wrote.
    const issues: StandInReport[] = [];
    for (const read of reads) {
      const { stand } = read;
      let { edges, kinds } = read;
      let documents = await documentCounts(preview, stand.standIn, stand.documents, edges);
      const toppedUp = await topUpDocuments({
        counts: documents,
        documents: stand.documents,
        edges,
        // Each document `writePlan` wrote this run left one entry holding a document's links.
        from: stand.seeding.written.filter(
          ({ links }) =>
            links["attached document"] !== undefined || links["document block"] !== undefined
        ).length,
        preview,
        run,
        say,
        sourceIssue,
        standIn: stand.standIn,
      });
      if (toppedUp.length > 0) {
        const until = Date.now() + options.settleMs;
        for (;;) {
          edges = await preview.references(stand.standIn);
          const held = new Set(linkSources(edges, stand.standIn).map(({ key }) => key));
          const indexed = toppedUp.every(({ document, written }) => !written || held.has(document));
          if (indexed || Date.now() >= until) break;
          await Bun.sleep(Math.min(10_000, Math.max(0, until - Date.now())));
        }
        kinds = compareCounts(stand.production, stand.before, linkCounts(edges));
        documents = await documentCounts(preview, stand.standIn, stand.documents, edges);
      }
      let spec: SpecCount | null = null;
      if (stand.specBlocks !== undefined) {
        spec = await specCount(preview, stand.standIn, stand.specBlocks);
        try {
          const specTopUp = await topUpSpec(preview, stand.standIn, spec);
          if (specTopUp !== undefined) {
            toppedUp.push(specTopUp);
            spec = await specCount(preview, stand.standIn, stand.specBlocks);
          }
        } catch (error) {
          if (!(error instanceof Refused)) throw error;
          say(`refused ${error.message}`);
        }
      }
      issues.push({
        documents,
        kinds,
        spec,
        stand_in: stand.standIn,
        topped_up: toppedUp,
        tuples: stand.tuples,
      });
    }
    for (const issue of issues) console.log(standInSummary(issue));
    console.log(
      seededLine({
        issues,
        reader: options.reader,
        seconds: Math.round((Date.now() - started) / 1000),
        writer: options.writer,
      })
    );
    return seeded && allMet(issues) ? 0 : 1;
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(`preview-links-seed: ${error.message}\n${USAGE}`);
      return 2;
    }
    console.error(`preview-links-seed: ${error instanceof Error ? error.message : String(error)}`);
    return 1;
  } finally {
    log?.stop();
  }
}

// The test imports the grouping, the plan and the writes from this file: the command line runs
// only when bun runs the script itself.
if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
