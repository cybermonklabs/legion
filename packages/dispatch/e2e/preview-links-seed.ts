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
import { issueProject } from "../web/src/lib/issue-key";
import {
  compareCounts,
  countsUnder,
  FIRST_STAND_IN,
  type KindCount,
  PRIVATE_STAND_IN,
  standInProjects,
} from "./preview-links-seed/plan";
import {
  type LinkCounts,
  type LinkSource,
  linkCounts,
  linkSources,
  Production,
} from "./preview-links-seed/production";
import {
  type RoundWrites,
  TuplesLog,
  type TuplesReport,
  waitUntilPrivate,
} from "./preview-links-seed/tuples";
import { UsageError } from "./preview-links-seed/usage-error";
import {
  createdKey,
  createdSpec,
  createStandIn,
  type DocumentCount,
  documentCounts,
  ensureProjects,
  Preview,
  Refused,
  type SpecCount,
  type StandInSeeding,
  seedStandIn,
  specCount,
  type TopUp,
  topUpDocuments,
  topUpSpec,
} from "./preview-links-seed/writes";
import { DEFAULT_READER, isIssueKey, runStamp, sourceProject } from "./referenced-by-reading";

/** The person of the preview the seeder writes as, and owns the private stand-in project as. */
export const DEFAULT_WRITER = "seeder";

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

// The tests import the options and the report lines from this file: the command line runs only
// when bun runs the script itself.
if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
