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
 *  judgement names them, with the surfaces that did, and a link to the document that holds the
 *  record, `--link-base` followed by the slug Dispatch gives that document's file name, beside the
 *  record's heading there. Then `witness-<class>-one-process.md` and
 *  `witness-<class>-two-processes.md` hold each class's records on each process count, and
 *  `witness-cross-build.md` every run whose two processes served two commits or two dashboard
 *  builds. Every document opens with the source commit, the harness commit, each process's serving
 *  commit, the Job, the command, and where the whole records are (`--whole-records`). A record
 *  document then has a table of each case, topology and order with its verdict and what it lost or
 *  duplicated, then each record as compact JSON under its heading, every field kept but
 *  `logs.frames`, every frame of every page's wire and most of a record's bytes, which reads as
 *  its count, `logs.frameCount`; the records on disk stay whole.
 *
 *  A record document that would pass 1 MiB is split by its records' first child type, the block
 *  an item case leaves first in its item; a part still past it by case; and a case still past it
 *  into numbered parts of whole records, in the documents' order. A name that a document before it
 *  took, or whose slug one did, takes a numeric suffix before its document is made, so a title is
 *  its document's final name and no link reaches another document. A summary that would pass the
 *  bound is split by class. A record whose document of its own would pass it, or a class whose
 *  summary of its own would, is refused, naming it, and no document is written. A record that met
 *  an error reads `error`, never a verdict, and the tool exits 1 when any record did. It prints
 *  each document it wrote, one path a line. */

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

/** A document of records, with the records it holds, in its order. */
interface RecordDocument extends WitnessDocument {
  readonly records: readonly WitnessRecord[];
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

/** What a record found, as its table rows read: its harness errors; a schema result's
 *  explanation; else each word, mark and box state it lost and each text it duplicated, named as
 *  its judgement names them, once, with the surfaces that lost or duplicated it, `every surface`
 *  where each surface the judgement read did. */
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
  const found = new Map<string, Set<string>>();
  for (const [what, surface] of named) {
    found.set(what, (found.get(what) ?? new Set<string>()).add(surface));
  }
  const read = judgement.surfaces;
  return cell(
    [...found]
      .map(([what, on]) => {
        const every = read.length > 0 && read.every((surface) => on.has(surface));
        return `${what} (${every ? "every surface" : [...on].join(", ")})`;
      })
      .join("; ")
  );
}

/** A record's topology as its table cell and its refusal read it: how many processes, and each
 *  writer's. */
function topologyText(record: WitnessRecord): string {
  const writers = Object.entries(record.topology.writers)
    .map(([writer, process]) => `${writer} on ${process}`)
    .join(", ");
  return `${record.topology.processes} process(es): ${writers}`;
}

/** A record's topology as its summary table is headed. */
function topologyName(record: WitnessRecord): string {
  if (acrossBuilds(record)) return "two processes on two builds";
  return record.topology.processes === 1 ? "one process" : "two processes";
}

/** The commits every record of `records` names, each once: the sources, the harnesses, and each
 *  process's serving commit with its dashboard build. */
function commitsOf(records: readonly WitnessRecord[]): string[] {
  const lines = new Set<string>();
  for (const record of records) {
    lines.add(`- Source commit: \`${record.commits.source ?? "unknown"}\``);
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
  const run = `${record.case.id} ${record.order.id}, ${record.topology.processes} process(es)`;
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

/** `record` as its document holds it: compact JSON of every field but `logs.frames`, which reads
 *  as its count, `logs.frameCount`. */
function recordText(record: WitnessRecord): string {
  const { frames, ...logs } = record.logs;
  return JSON.stringify({ ...record, logs: { ...logs, frameCount: frames.length } });
}

/** The order of a document's records: by case, then topology, then order, then start. */
function recordOrder(a: WitnessRecord, b: WitnessRecord): number {
  return (
    a.case.id.localeCompare(b.case.id) ||
    a.topology.processes - b.topology.processes ||
    a.order.id.localeCompare(b.order.id) ||
    a.startedAt - b.startedAt
  );
}

/** One document of `records`, titled `name`, its text ending in the newline it is written with:
 *  its header, a table of its records, then each record under its heading. */
function documentOf(
  name: string,
  records: readonly WitnessRecord[],
  header: ReportHeader
): RecordDocument {
  const ordered = [...records].sort(recordOrder);
  const lines = [
    ...headerLines(name, ordered, header),
    "| Case | Topology | Order | Verdict | Lost, duplicated or schema result |",
    "| --- | --- | --- | --- | --- |",
    ...ordered.map(
      (record) =>
        `| ${cell(record.case.id)} | ${cell(topologyText(record))} | ${record.order.id} | ` +
        `${verdictOf(record)} | ${resultDetails(record)} |`
    ),
    "",
    ...ordered.flatMap((record) => [
      recordHeading(record),
      "",
      "```json",
      recordText(record),
      "```",
      "",
    ]),
  ];
  return { name: `${name}.md`, records: ordered, text: `${lines.join("\n")}\n` };
}

/** Whether `document`, as written, is within `DOCUMENT_LIMIT`. */
function fits(document: WitnessDocument): boolean {
  return Buffer.byteLength(document.text) <= DOCUMENT_LIMIT;
}

/** `name`, or where a document already took the slug its file name would have (`taken`), `name`
 *  with the first numeric suffix whose slug none took: a split's part can be named as another's
 *  numbered part is, and two names can differ only in what the slug reads as one dash. */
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
    groups.set(name, [...(groups.get(name) ?? []), item]);
  }
  return [...groups].sort(([a], [b]) => a.localeCompare(b));
}

/** The document a record goes in before any split: its class's on its process count, or the one
 *  of the runs across two builds. */
function documentGroup(record: WitnessRecord): string {
  if (acrossBuilds(record)) return CROSS_BUILD;
  const processes = record.topology.processes === 1 ? "one-process" : "two-processes";
  return `witness-${record.case.className}-${processes}`;
}

/** What a part past `DOCUMENT_LIMIT` is split by, in turn: its records' first child type, the
 *  block an item case leaves first in its item (the case itself for a case that names none), then
 *  its records' case. */
const SPLITS: readonly ((record: WitnessRecord) => string)[] = [
  (record) => record.case.block ?? record.case.id,
  (record) => record.case.id,
];

/** The documents of `records` under `name`: one where it fits, else the parts of the first of
 *  `splits` that parts them, each named after its key and split in turn by the rest, and past the
 *  last numbered parts of whole records (`numberedParts`). Each document's name is untaken when it
 *  is made, and its slug is added to `taken`. */
function fittedDocuments(
  name: string,
  records: readonly WitnessRecord[],
  header: ReportHeader,
  splits: readonly ((record: WitnessRecord) => string)[],
  taken: Set<string>
): RecordDocument[] {
  const whole = documentOf(untaken(name, taken), records, header);
  if (fits(whole)) {
    taken.add(artifactSlug(whole.name));
    return [whole];
  }
  for (const [index, split] of splits.entries()) {
    const parts = groupedBy(records, split);
    if (parts.length === 1) continue;
    const rest = splits.slice(index + 1);
    return parts.flatMap(([part, held]) =>
      fittedDocuments(`${name}-${part}`, held, header, rest, taken)
    );
  }
  return numberedParts(name, records, header, taken);
}

/** `records` in parts `<name>-1`, `<name>-2` and on, each name untaken, in their order, each
 *  holding as many whole records as fit. A record is never cut: one whose part of its own would
 *  pass `DOCUMENT_LIMIT` is refused. Each part's slug is added to `taken`. */
function numberedParts(
  name: string,
  records: readonly WitnessRecord[],
  header: ReportHeader,
  taken: Set<string>
): RecordDocument[] {
  const documents: RecordDocument[] = [];
  let part: RecordDocument | undefined;
  for (const record of [...records].sort(recordOrder)) {
    const held = [...(part?.records ?? []), record];
    const partName = untaken(`${name}-${documents.length + 1}`, taken);
    const grown = documentOf(partName, held, header);
    if (fits(grown)) {
      part = grown;
      continue;
    }
    if (part !== undefined) documents.push(part);
    const alone =
      part === undefined
        ? grown
        : documentOf(untaken(`${name}-${documents.length + 1}`, taken), [record], header);
    if (!fits(alone)) {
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
  "| Case | Order | Verdict | Lost, duplicated, schema result or error | Document |",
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
  const lines = headerLines(name, ordered.map(({ record }) => record), header);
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
 *  one for the runs across two builds, a document past `DOCUMENT_LIMIT` split by first child type,
 *  then by case, then into numbered parts, and a summary past it by class. Throws where a record
 *  cannot fit a document of its own, or a class's summary a document of its own. A name that
 *  coincides with an earlier document's, or whose slug does, takes a numeric suffix
 *  (`untaken`), so no document is written over another or linked in its place. */
export function witnessDocuments(
  records: readonly WitnessRecord[],
  header: ReportHeader
): WitnessDocument[] {
  const taken = new Set<string>();
  const parts = groupedBy(records, documentGroup).flatMap(([name, group]) =>
    fittedDocuments(name, group, header, SPLITS, taken)
  );
  const held = parts.flatMap((part) =>
    part.records.map((record) => ({ document: part.name, record }))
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
