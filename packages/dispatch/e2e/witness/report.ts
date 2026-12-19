/** `bun e2e/witness/report.ts --records <dir> --out <dir> --job <name> --command <text>
 *  --whole-records <text> --link-base <text>`: turns a run's witness records into the documents a
 *  person reads them in: a summary first, then the records of each class on each process count,
 *  and those of the runs across two builds.
 *
 *  It reads every record (`witness-*.json`, `record.ts`) under `--records`, which is where
 *  Playwright's output directory keeps each row's, and writes Markdown documents under `--out`.
 *  `witness-summary.md` holds a table for each class and topology (one process, two processes,
 *  two processes on two builds) with a row for each record: its case, its order, its verdict, each
 *  word, mark and box state of the class's fixture it lost and each text it duplicated, as its
 *  judgement names them, with the surfaces that did, then what it observed beside the verdict:
 *  each block of the fixture a surface lacks, with the surfaces that do, where an agent's inserted
 *  words landed in the stored tree, and the table repair's promotion a writer's view showed; and
 *  a link to the document that holds the record, `--link-base` followed by the slug Dispatch
 *  gives that document's file name, beside the record's heading there. Then
 *  `witness-<class>-one-process.md` and `witness-<class>-two-processes.md` hold each class's
 *  records on each process count, and `witness-cross-build.md` every run whose two processes
 *  served two commits or two dashboard builds. Every document opens with the source commit, the
 *  harness commit, each process's serving commit, the Job, the command, and where the whole
 *  records are (`--whole-records`). A record document then has a table of each case, topology and
 *  order with its verdict and what its summary row names, then each record as compact JSON under
 *  its heading, every field kept but `logs.frames`, every frame of every page's wire and most of a
 *  record's bytes, which reads as its count, `logs.frameCount`; the records on disk stay whole.
 *
 *  A record document holds its records by case, then topology, then order, then start. One that
 *  would pass 1 MiB is packed into numbered parts `-1`, `-2` and on, each holding as many whole
 *  records as fit after the part before it, so its records take as few documents as hold them in
 *  that order. A name whose slug an earlier document's is takes a numeric suffix before its
 *  document is made, so a title is its document's final name and no link reaches another document.
 *  A summary that would pass the bound is split by class. A record whose document of its own would
 *  pass it, or a class whose summary of its own would, is refused, naming it, and no document is
 *  written. A record that met an error reads `error`, never a verdict, and the tool exits 1 when
 *  any record did. It prints each document it wrote, one path a line. */

import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";

import type { WitnessRecord } from "./record";

/** The largest document the tool writes, in bytes, its final newline counted. */
export const DOCUMENT_LIMIT = 1024 * 1024;

const SUMMARY = "witness-summary";

const CROSS_BUILD = "witness-cross-build";

/** What the report is told of its records: where they came from, which heads every document,
 *  where they are kept whole, and where the documents are read. */
export interface ReportHeader {
  readonly job: string;
  readonly command: string;
  /** Where every record is kept whole, its `logs.frames` too: the Jobs' results archives. */
  readonly wholeRecords: string;
  /** What a reference to a document of the issue the documents go to starts with, such as
   *  `dispatch://LINUX-3300/artifact/`: the summary's link to a document adds its slug. */
  readonly linkBase: string;
}

/** One document the tool writes: its file name and its text. */
export interface WitnessDocument {
  readonly name: string;
  readonly text: string;
}

/** A record with its row of its document's table and its block there, each made once however
 *  many parts the record is tried in. */
interface Entry {
  readonly record: WitnessRecord;
  readonly row: string;
  readonly block: string;
}

/** A document of records, with the entries it holds, in its order. */
interface RecordDocument extends WitnessDocument {
  readonly entries: readonly Entry[];
}

/** A record, with the name of the document that holds it. */
interface HeldRecord {
  readonly record: WitnessRecord;
  readonly document: string;
}

/** Whether `record`'s processes served two builds: two commits, or two dashboard builds. */
export function acrossBuilds(record: WitnessRecord): boolean {
  const served = Object.values(record.commits.processes);
  const commits = new Set(served.map((build) => build?.commit ?? null));
  const entries = new Set(served.map((build) => build?.dashboardEntry ?? null));
  return commits.size > 1 || entries.size > 1;
}

/** What a record's run measured: `error` where it met one, else its judgement's verdict. */
export function verdictOf(record: WitnessRecord): string {
  if (record.errors.length > 0 || record.judgement === null) return "error";
  return record.judgement.verdict;
}

/** The slug Dispatch gives a document named `name`, which every `dispatch://.../artifact/<slug>`
 *  reference to it names (`ArtifactSlug`, packages/envoy/internal/dispatch/model/model.go): the
 *  name lower-cased, each run of characters outside [a-z0-9] one dash, no dash at either end, and
 *  `artifact` for a name that leaves nothing. */
export function artifactSlug(name: string): string {
  const slug = name
    .toLowerCase()
    .replace(/[^a-z0-9]+/gu, "-")
    .replace(/^-|-$/gu, "");
  return slug || "artifact";
}

function cell(text: string): string {
  return text.replaceAll("|", "\\|").replaceAll("\n", " ");
}

/** Each of `named`'s findings once, with the surfaces it was found on, `every surface` where each
 *  of `read` was one. */
function onSurfaces(
  named: readonly (readonly [string, string])[],
  read: readonly string[]
): string[] {
  const found = new Map<string, Set<string>>();
  for (const [what, surface] of named) {
    found.set(what, (found.get(what) ?? new Set<string>()).add(surface));
  }
  return [...found].map(([what, on]) => {
    const every = read.length > 0 && read.every((surface) => on.has(surface));
    return `${what} (${every ? "every surface" : [...on].join(", ")})`;
  });
}

/** What a record observed beside its verdict: each fixture block a surface lacks (`blocks.ts`),
 *  `every surface` where each surface whose tree it read lacks it, the merged tree before any
 *  cleanup among them; where each word an agent's insert added landed in the stored tree; and the
 *  table repair's promotion a writer's view showed. */
function observedDetails(record: WitnessRecord): string[] {
  const gone = record.blocks.flatMap(({ missing, surface }) =>
    missing.map((block) => {
      const words = block.words.length > 0 ? block.words.join(" ") : "(no word)";
      const deleted = block.deleted ? ", deleted by a step" : "";
      const held =
        block.heldIn === undefined
          ? ""
          : `, its kept words in the ${block.heldIn.block} at ${block.heldIn.at}`;
      return [`gone ${block.block} ${words} at ${block.at}${deleted}${held}`, surface] as const;
    })
  );
  const read = record.blocks
    .filter((surface) => surface.refused === undefined)
    .map(({ surface }) => surface);
  const producers = Object.entries(record.producer);
  const landed = producers.flatMap(([writer, producer]) =>
    (producer?.landed ?? []).map((place) => {
      if (place.at === null) return `${writer}'s ${place.word} stands in no stored block`;
      const where =
        place.within.length === 0 ? "at the top level" : `inside ${place.within.join(" > ")}`;
      const after =
        place.after === null ? "" : `, after the ${place.after.block} at ${place.after.at}`;
      return `${writer}'s ${place.word} landed in the ${place.block} at ${place.at} ${where}${after}`;
    })
  );
  const promoted = producers.flatMap(([writer, producer]) => {
    const promotion = producer?.promotion;
    if (promotion === undefined) return [];
    return [
      `${writer}'s transaction left a ${promotion.transactionFirstRow} first and table repair made it a ${promotion.viewFirstRow} reading ${promotion.viewFirstRowText}`,
    ];
  });
  return [...onSurfaces(gone, read), ...landed, ...promoted];
}

/** What a record found, as its table rows read: its harness errors; a schema result's
 *  explanation; else each word, mark and box state it lost and each text it duplicated, named as
 *  its judgement names them, once, with the surfaces that lost or duplicated it, `every surface`
 *  where each surface the judgement read did, then what it observed beside the verdict
 *  (`observedDetails`). */
function resultDetails(record: WitnessRecord): string {
  if (record.errors.length > 0) return record.errors.map(cell).join("; ");
  const judgement = record.judgement;
  if (judgement === null) return "";
  if (judgement.verdict === "not producible") return cell(judgement.reason);
  const named = [
    ...judgement.lost.map((loss) => [`lost ${loss.kind} ${loss.what}`, loss.surface] as const),
    ...judgement.duplicated.map((duplicate) => {
      const of = duplicate.kind === "word" ? "" : ` of ${duplicate.of}`;
      return [`duplicated ${duplicate.kind} ${duplicate.text}${of}`, duplicate.surface] as const;
    }),
  ];
  return cell([...onSurfaces(named, judgement.surfaces), ...observedDetails(record)].join("; "));
}

/** A record's topology as its table cell and its refusal read it: how many processes, and each
 *  writer's. */
function topologyText(record: WitnessRecord): string {
  const writers = Object.entries(record.topology.writers)
    .map(([writer, process]) => {
      const page = record.topology.pages?.[writer as "A" | "B"];
      return page === undefined || page === process
        ? `${writer} on ${process}`
        : `${writer} page from ${page}, socket/API on ${process}`;
    })
    .join(", ");
  const variant = record.topology.name ?? "default";
  const suffix = variant === "default" ? "" : ` @${variant}`;
  return `${record.topology.processes} process(es)${suffix}: ${writers}`;
}

/** A record's topology as its summary table is headed. */
function topologyName(record: WitnessRecord): string {
  const builds = acrossBuilds(record) ? "two processes on two builds" : undefined;
  const base = builds ?? (record.topology.processes === 1 ? "one process" : "two processes");
  const variant = record.topology.name ?? "default";
  return variant === "default" ? base : `${base} @${variant}`;
}

/** The commits every record of `records` names, each once: the sources, the harnesses, and each
 *  process's serving commit with its dashboard build. The source is the checkout of the run that
 *  wrote the record: a witness target's result that Bazel serves from its cache brings back that
 *  run's record, so a later run can show an older commit, which declared the same inputs. */
function commitsOf(records: readonly WitnessRecord[]): string[] {
  const lines = new Set<string>();
  for (const record of records) {
    lines.add(
      `- Source commit (the checkout of the run that wrote this record): \`${record.commits.source ?? "unknown"}\``
    );
    lines.add(`- Harness commit: \`${record.commits.harness ?? "unknown"}\``);
    for (const [process, build] of Object.entries(record.commits.processes)) {
      const commit = build?.commit ?? "not stamped";
      const entry = build?.dashboardEntry ?? "none";
      lines.add(`- Process ${process} serves commit \`${commit}\`, dashboard build \`${entry}\``);
    }
  }
  return [...lines];
}

/** What opens every document: its title, the commits its records name, the Job, the command, and
 *  where the records are kept whole. */
function headerLines(
  name: string,
  records: readonly WitnessRecord[],
  header: ReportHeader
): string[] {
  return [
    `# ${name}`,
    "",
    ...commitsOf(records),
    `- Job: ${header.job}`,
    `- Command: \`${header.command}\``,
    `- Whole records, \`logs.frames\` included: ${header.wholeRecords}`,
    "",
  ];
}

/** What a record's heading in its document reads: its case, order and process count, and when a
 *  transaction made a step, rather than a reader's gesture or an agent's API write. */
function headingText(record: WitnessRecord): string {
  const variant = record.topology.name ?? "default";
  const suffix = variant === "default" ? "" : ` @${variant}`;
  const run = `${record.case.id} ${record.order.id}${suffix}, ${record.topology.processes} process(es)`;
  if (record.judgement?.verdict === "not producible") {
    return `${run} — not producible (no transaction or raw Yjs frame attempted)`;
  }
  const transactions = Object.entries(record.producer)
    .filter(([, producer]) => producer?.programmatic)
    .map(([writer, producer]) => `${writer}: ${producer?.producer}`);
  return transactions.length === 0 ? run : `${run} — programmatic (${transactions.join(", ")})`;
}

/** The first line of a record in its document (`headingText`). */
export function recordHeading(record: WitnessRecord): string {
  return `## ${headingText(record)}`;
}

/** `record`'s entry: its row of its document's table, and its block there, its heading over its
 *  compact JSON, every field but `logs.frames`, which reads as its count, `logs.frameCount`. */
function entryOf(record: WitnessRecord): Entry {
  const { frames, ...logs } = record.logs;
  const json = JSON.stringify({ ...record, logs: { ...logs, frameCount: frames.length } });
  const block = [recordHeading(record), "", "```json", json, "```", ""].join("\n");
  const row =
    `| ${cell(record.case.id)} | ${cell(topologyText(record))} | ${record.order.id} | ` +
    `${verdictOf(record)} | ${resultDetails(record)} |`;
  return { block, record, row };
}

/** The order of a document's records: by case, then topology, then order, then start. */
function recordOrder(a: WitnessRecord, b: WitnessRecord): number {
  return (
    a.case.id.localeCompare(b.case.id) ||
    a.topology.processes - b.topology.processes ||
    (a.topology.name ?? "default").localeCompare(b.topology.name ?? "default") ||
    a.order.id.localeCompare(b.order.id) ||
    a.startedAt - b.startedAt
  );
}

/** One document of `held`, in its order, titled `name`, its text ending in the newline it is
 *  written with: its header, a table of its records, then each record under its heading. */
function documentOf(name: string, held: readonly Entry[], header: ReportHeader): RecordDocument {
  const lines = [
    ...headerLines(
      name,
      held.map(({ record }) => record),
      header
    ),
    "| Case | Topology | Order | Verdict | Lost, duplicated, blocks gone, landed, promoted or schema result |",
    "| --- | --- | --- | --- | --- |",
    ...held.map(({ row }) => row),
    "",
    ...held.map(({ block }) => block),
  ];
  return { entries: held, name: `${name}.md`, text: `${lines.join("\n")}\n` };
}

/** Whether `document`, as written, is within `DOCUMENT_LIMIT`. */
function fits(document: WitnessDocument): boolean {
  return Buffer.byteLength(document.text) <= DOCUMENT_LIMIT;
}

/** `name`, or where a document already took the slug its file name would have (`taken`), `name`
 *  with the first numeric suffix whose slug none took. Two documents can be slugged alike only
 *  where two class names are, as records read from disk can hold. */
function untaken(name: string, taken: ReadonlySet<string>): string {
  let free = name;
  for (let suffix = 2; taken.has(artifactSlug(`${free}.md`)); suffix += 1) {
    free = `${name}-${suffix}`;
  }
  return free;
}

/** `items` by `key`, in the order of their keys, each group in the order of `items`. */
function groupedBy<T>(items: readonly T[], key: (item: T) => string): [string, T[]][] {
  const groups = new Map<string, T[]>();
  for (const item of items) {
    const name = key(item);
    const group = groups.get(name);
    if (group === undefined) groups.set(name, [item]);
    else group.push(item);
  }
  return [...groups].sort(([a], [b]) => a.localeCompare(b));
}

/** The document a record goes in: its class's on its process count, or the one of the runs across
 *  two builds, in numbered parts where it passes `DOCUMENT_LIMIT`. */
function documentGroup(record: WitnessRecord): string {
  const variant = record.topology.name ?? "default";
  const suffix = variant === "default" ? "" : `-${variant}`;
  if (acrossBuilds(record)) return `${CROSS_BUILD}${suffix}`;
  const processes = record.topology.processes === 1 ? "one-process" : "two-processes";
  return `witness-${record.case.className}-${processes}${suffix}`;
}

/** The documents of `held` under `name`: one where it fits, else as few numbered parts as hold it
 *  (`numberedParts`). Each name is untaken when its document is made, and its slug is added to
 *  `taken`. */
function fittedDocuments(
  name: string,
  held: readonly Entry[],
  header: ReportHeader,
  taken: Set<string>
): RecordDocument[] {
  const whole = documentOf(untaken(name, taken), held, header);
  if (!fits(whole)) return numberedParts(name, held, header, taken);
  taken.add(artifactSlug(whole.name));
  return [whole];
}

/** `held` in parts `<name>-1`, `<name>-2` and on, each name untaken, in its order, each part
 *  holding as many whole records as fit after the part before it. A record is never cut: one
 *  whose part of its own would pass `DOCUMENT_LIMIT` is refused. Each part's slug is added to
 *  `taken`. */
function numberedParts(
  name: string,
  held: readonly Entry[],
  header: ReportHeader,
  taken: Set<string>
): RecordDocument[] {
  const documents: RecordDocument[] = [];
  let part: RecordDocument | undefined;
  for (const entry of held) {
    const partName = untaken(`${name}-${documents.length + 1}`, taken);
    const grown = documentOf(partName, [...(part?.entries ?? []), entry], header);
    if (fits(grown)) {
      part = grown;
      continue;
    }
    if (part !== undefined) documents.push(part);
    const alone =
      part === undefined
        ? grown
        : documentOf(untaken(`${name}-${documents.length + 1}`, taken), [entry], header);
    if (!fits(alone)) {
      const { record } = entry;
      throw new Error(
        `the record of ${record.case.id} ${record.order.id}, ${topologyText(record)}, is ` +
          `${Buffer.byteLength(alone.text)} bytes in a document of its own, past the ` +
          `${DOCUMENT_LIMIT}-byte bound of a report document, which holds a record whole`
      );
    }
    part = alone;
  }
  if (part !== undefined) documents.push(part);
  for (const document of documents) taken.add(artifactSlug(document.name));
  return documents;
}

const SUMMARY_COLUMNS = [
  "| Case | Order | Verdict | Lost, duplicated, blocks gone, landed, promoted, schema result or error | Document |",
  "| --- | --- | --- | --- | --- |",
];

/** The summary of `held`, titled `name`: a table for each class and topology, by class, each
 *  holding a row for each record in the documents' order, which links the document that holds
 *  the record and names the record's heading there. */
function summaryOf(
  name: string,
  held: readonly HeldRecord[],
  header: ReportHeader
): WitnessDocument {
  const ordered = [...held].sort((a, b) => recordOrder(a.record, b.record));
  const lines = headerLines(
    name,
    ordered.map(({ record }) => record),
    header
  );
  for (const [className, ofClass] of groupedBy(ordered, ({ record }) => record.case.className)) {
    for (const [topology, rows] of groupedBy(ofClass, ({ record }) => topologyName(record))) {
      lines.push(
        `## ${className}, ${topology}`,
        "",
        ...SUMMARY_COLUMNS,
        ...rows.map(({ document, record }) => {
          const link = `[${document}](${header.linkBase}${artifactSlug(document)})`;
          return (
            `| ${cell(record.case.id)} | ${record.order.id} | ${verdictOf(record)} | ` +
            `${resultDetails(record)} | ${link}: ${cell(headingText(record))} |`
          );
        }),
        ""
      );
    }
  }
  return { name: `${name}.md`, text: `${lines.join("\n")}\n` };
}

/** The summary of `held`: one document where it fits, else one for each class. A class whose own
 *  would pass `DOCUMENT_LIMIT` is refused. */
function summaryDocuments(held: readonly HeldRecord[], header: ReportHeader): WitnessDocument[] {
  const whole = summaryOf(SUMMARY, held, header);
  if (fits(whole)) return [whole];
  return groupedBy(held, ({ record }) => record.case.className).map(([className, ofClass]) => {
    const part = summaryOf(`${SUMMARY}-${className}`, ofClass, header);
    if (!fits(part)) {
      throw new Error(
        `the summary of ${className} is ${Buffer.byteLength(part.text)} bytes in a document of ` +
          `its own, past the ${DOCUMENT_LIMIT}-byte bound of a report document`
      );
    }
    return part;
  });
}

/** The documents of `records`: the summary first, then one for each class and process count and
 *  one for the runs across two builds, each holding its records in their order, a document past
 *  `DOCUMENT_LIMIT` packed into as few numbered parts of whole records as hold them, and a summary
 *  past it split by class. Throws where a record cannot fit a document of its own, or a class's
 *  summary a document of its own. A name whose slug an earlier document's is takes a numeric
 *  suffix (`untaken`), so no document is written over another or linked in its place. */
export function witnessDocuments(
  records: readonly WitnessRecord[],
  header: ReportHeader
): WitnessDocument[] {
  const taken = new Set<string>();
  const entries = [...records].sort(recordOrder).map(entryOf);
  const groups = groupedBy(entries, ({ record }) => documentGroup(record));
  const parts = groups.flatMap(([name, group]) => fittedDocuments(name, group, header, taken));
  const held = parts.flatMap((part) =>
    part.entries.map(({ record }) => ({ document: part.name, record }))
  );
  return [...summaryDocuments(held, header), ...parts.map(({ name, text }) => ({ name, text }))];
}

/** Every record file under `directory`, at any depth, once. Playwright copies each attached file
 *  into its row's `attachments` directory under a hashed name, beside the record the row writes
 *  to its output directory, so those copies are left out. */
export function recordFiles(directory: string): string[] {
  return readdirSync(directory).flatMap((entry) => {
    const path = join(directory, entry);
    if (statSync(path).isDirectory()) return entry === "attachments" ? [] : recordFiles(path);
    return /^witness-.+\.json$/u.test(entry) ? [path] : [];
  });
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      command: { type: "string" },
      job: { type: "string" },
      "link-base": { type: "string" },
      out: { type: "string" },
      records: { type: "string" },
      "whole-records": { type: "string" },
    },
  });
  const {
    command,
    job,
    "link-base": linkBase,
    out,
    records,
    "whole-records": wholeRecords,
  } = values;
  if (
    records === undefined ||
    out === undefined ||
    job === undefined ||
    command === undefined ||
    wholeRecords === undefined ||
    linkBase === undefined
  ) {
    console.error(
      "usage: bun e2e/witness/report.ts --records <dir> --out <dir> --job <name> " +
        "--command <text> --whole-records <text> --link-base <text>"
    );
    process.exit(2);
  }
  const read = recordFiles(records).map(
    (path) => JSON.parse(readFileSync(path, "utf8")) as WitnessRecord
  );
  const witnessed = read.filter((record) => record.witness === 1);
  if (witnessed.length === 0) {
    console.error(`no witness record under ${records}`);
    process.exit(1);
  }
  // Every document is made before the first is written, so a refused record leaves none behind.
  const documents = witnessDocuments(witnessed, { command, job, linkBase, wholeRecords });
  mkdirSync(out, { recursive: true });
  for (const document of documents) {
    const path = join(out, document.name);
    writeFileSync(path, document.text);
    console.log(path);
  }
  const failed = witnessed.filter((record) => verdictOf(record) === "error");
  for (const record of failed) {
    console.error(`${record.case.id} ${record.order.id}: ${record.errors.join("; ")}`);
  }
  process.exit(failed.length === 0 ? 0 : 1);
}
