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

export const DEFAULT_WRITER = "seeder";

export interface StandInReport {
  readonly stand_in: string;
  readonly tuples: TuplesReport;
  readonly kinds: Record<string, Record<string, KindCount>>;
  readonly documents: readonly DocumentCount[];
  readonly spec: SpecCount | null;
  readonly topped_up: readonly TopUp[];
}

export function countsMet(issues: readonly Pick<StandInReport, "kinds">[]): boolean {
  return issues.every((issue) =>
    Object.values(issue.kinds).every((projects) =>
      Object.values(projects).every((row) => row.verdict === "met")
    )
  );
}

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
    const map = standInProjects(issueProject(options.keys[0]?.key ?? ""), totals);
    const standInsOfProjects = [...new Set([...Object.values(map), PRIVATE_STAND_IN])].filter(
      (project) => project !== "-"
    );
    await ensureProjects(preview, standInsOfProjects);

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
    const issues: StandInReport[] = [];
    for (const read of reads) {
      const { stand } = read;
      let { edges, kinds } = read;
      let documents = await documentCounts(preview, stand.standIn, stand.documents, edges);
      const toppedUp = await topUpDocuments({
        counts: documents,
        documents: stand.documents,
        edges,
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

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
