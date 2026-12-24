import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";

import type { WitnessRecord } from "./record";

const DOCUMENT_LIMIT = 1024 * 1024;

const SUMMARY = "witness-summary";

const CROSS_BUILD = "witness-cross-build";

export interface ReportHeader {
  readonly job: string;
  readonly command: string;
  readonly wholeRecords: string;
  readonly linkBase: string;
}

export interface WitnessDocument {
  readonly name: string;
  readonly text: string;
}

interface Entry {
  readonly record: WitnessRecord;
  readonly row: string;
  readonly block: string;
}

interface RecordDocument extends WitnessDocument {
  readonly entries: readonly Entry[];
}

interface HeldRecord {
  readonly record: WitnessRecord;
  readonly document: string;
}

export function acrossBuilds(record: WitnessRecord): boolean {
  const served = Object.values(record.commits.processes);
  const commits = new Set(served.map((build) => build?.commit ?? null));
  const entries = new Set(served.map((build) => build?.dashboardEntry ?? null));
  return commits.size > 1 || entries.size > 1;
}

function verdictOf(record: WitnessRecord): string {
  if (record.errors.length > 0 || record.judgement === null) return "error";
  return record.judgement.verdict;
}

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

function topologyText(record: WitnessRecord): string {
  const writers = Object.entries(record.topology.writers)
    .map(([writer, process]) => `${writer} on ${process}`)
    .join(", ");
  return `${record.topology.processes} process(es): ${writers}`;
}

function topologyName(record: WitnessRecord): string {
  if (acrossBuilds(record)) return "two processes on two builds";
  return record.topology.processes === 1 ? "one process" : "two processes";
}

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

export function recordHeading(record: WitnessRecord): string {
  return `## ${headingText(record)}`;
}

function entryOf(record: WitnessRecord): Entry {
  const { frames, ...logs } = record.logs;
  const json = JSON.stringify({ ...record, logs: { ...logs, frameCount: frames.length } });
  const block = [recordHeading(record), "", "```json", json, "```", ""].join("\n");
  const row =
    `| ${cell(record.case.id)} | ${cell(topologyText(record))} | ${record.order.id} | ` +
    `${verdictOf(record)} | ${resultDetails(record)} |`;
  return { block, record, row };
}

function recordOrder(a: WitnessRecord, b: WitnessRecord): number {
  return (
    a.case.id.localeCompare(b.case.id) ||
    a.topology.processes - b.topology.processes ||
    a.order.id.localeCompare(b.order.id) ||
    a.startedAt - b.startedAt
  );
}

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

function fits(document: WitnessDocument): boolean {
  return Buffer.byteLength(document.text) <= DOCUMENT_LIMIT;
}

function untaken(name: string, taken: ReadonlySet<string>): string {
  let free = name;
  for (let suffix = 2; taken.has(artifactSlug(`${free}.md`)); suffix += 1) {
    free = `${name}-${suffix}`;
  }
  return free;
}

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

function documentGroup(record: WitnessRecord): string {
  if (acrossBuilds(record)) return CROSS_BUILD;
  const processes = record.topology.processes === 1 ? "one-process" : "two-processes";
  return `witness-${record.case.className}-${processes}`;
}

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
