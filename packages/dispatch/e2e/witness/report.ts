/** `bun e2e/witness/report.ts --records <dir> --out <dir> --job <name> --command <text>`: turns a
 *  run's witness records into the documents a person reads them in, one for each class of the case
 *  table, and one for the runs across two builds.
 *
 *  It reads every record (`witness-*.json`, `record.ts`) under `--records`, which is where
 *  Playwright's output directory keeps each row's, and writes under `--out` one Markdown document
 *  for each class: `witness-list-items.md`, `witness-api-delete.md`, `witness-tables.md`,
 *  `witness-cell-producers.md`, `witness-list-kind-and-tab.md`, and `witness-cross-build.md` for
 *  every run whose two processes served two commits or two dashboard builds. Each opens with
 *  the source commit, the harness commit, each process's serving commit, the Job and the command;
 *  then a table of each case, topology and order with its verdict and what it lost or duplicated;
 *  then each record whole. A document that would pass 1 MiB is split by its records' first child
 *  type, the block an item case leaves first in its item, and failing that by case. A record that
 *  met an error reads `error`, never a verdict, and the tool exits 1 when any record did. It
 *  prints each document it wrote, one path a line. */

import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";

import type { WitnessRecord } from "./record";

/** The largest document the tool writes, in bytes. */
const DOCUMENT_LIMIT = 1024 * 1024;

/** The document each class's records go in. */
const classDocuments: Readonly<Record<WitnessRecord["case"]["className"], string>> = {
  "api-delete": "witness-api-delete",
  "cell-producers": "witness-cell-producers",
  "list-items": "witness-list-items",
  "list-kind-and-tab": "witness-list-kind-and-tab",
  tables: "witness-tables",
};

const CROSS_BUILD = "witness-cross-build";

/** What heads every document: where the records came from. */
export interface ReportHeader {
  readonly job: string;
  readonly command: string;
}

/** One document the tool writes: its file name and its text. */
export interface WitnessDocument {
  readonly name: string;
  readonly text: string;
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

function cell(text: string): string {
  return text.replaceAll("|", "\\|").replaceAll("\n", " ");
}

/** What a record's run lost or duplicated, by surface, or its errors where it met any. */
function lostOrDuplicated(record: WitnessRecord): string {
  if (record.errors.length > 0) return record.errors.map(cell).join("; ");
  const judgement = record.judgement;
  if (judgement === null) return "";
  const lost = judgement.lost.map((loss) => `lost ${loss.what} (${loss.surface})`);
  const duplicated = judgement.duplicated.map((duplicate) => {
    const { kind, of, surface, text } = duplicate;
    return `duplicated ${kind} ${text} of ${of} (${surface})`;
  });
  return cell([...lost, ...duplicated].join("; "));
}

/** A record's topology as its table cell reads: how many processes, and each writer's. */
function topologyText(record: WitnessRecord): string {
  const writers = Object.entries(record.topology.writers)
    .map(([writer, process]) => `${writer} on ${process}`)
    .join(", ");
  return `${record.topology.processes} process(es): ${writers}`;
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

/** The first line of a record in its document says when a transaction made a step, rather than
 *  a reader's gesture or an agent's API write. */
export function recordHeading(record: WitnessRecord): string {
  const transactions = Object.entries(record.producer)
    .filter(([, producer]) => producer?.programmatic)
    .map(([writer, producer]) => `${writer}: ${producer?.producer}`);
  const programmatic =
    transactions.length === 0 ? "" : ` — programmatic (${transactions.join(", ")})`;
  return (
    `## ${record.case.id} ${record.order.id}, ${record.topology.processes} process(es)` +
    programmatic
  );
}

/** One document of `records`, titled `name`. */
function documentOf(
  name: string,
  records: readonly WitnessRecord[],
  header: ReportHeader
): WitnessDocument {
  const ordered = [...records].sort(
    (a, b) =>
      a.case.id.localeCompare(b.case.id) ||
      a.topology.processes - b.topology.processes ||
      a.order.id.localeCompare(b.order.id)
  );
  const lines = [
    `# ${name}`,
    "",
    ...commitsOf(ordered),
    `- Job: ${header.job}`,
    `- Command: \`${header.command}\``,
    "",
    "| Case | Topology | Order | Verdict | Lost or duplicated |",
    "| --- | --- | --- | --- | --- |",
    ...ordered.map(
      (record) =>
        `| ${cell(record.case.id)} | ${cell(topologyText(record))} | ${record.order.id} | ` +
        `${verdictOf(record)} | ${lostOrDuplicated(record)} |`
    ),
    "",
    ...ordered.flatMap((record) => [
      recordHeading(record),
      "",
      "```json",
      JSON.stringify(record, null, 2),
      "```",
      "",
    ]),
  ];
  return { name: `${name}.md`, text: lines.join("\n") };
}

/** The documents of `records`, a document past `DOCUMENT_LIMIT` split by first child type, then
 *  by case. */
export function witnessDocuments(
  records: readonly WitnessRecord[],
  header: ReportHeader
): WitnessDocument[] {
  const groups = new Map<string, WitnessRecord[]>();
  for (const record of records) {
    const name = acrossBuilds(record) ? CROSS_BUILD : classDocuments[record.case.className];
    groups.set(name, [...(groups.get(name) ?? []), record]);
  }
  const documents: WitnessDocument[] = [];
  for (const [name, group] of [...groups].sort(([a], [b]) => a.localeCompare(b))) {
    const whole = documentOf(name, group, header);
    if (Buffer.byteLength(whole.text) <= DOCUMENT_LIMIT) {
      documents.push(whole);
      continue;
    }
    const parts = new Map<string, WitnessRecord[]>();
    for (const record of group) {
      const part = record.case.block ?? record.case.id;
      parts.set(part, [...(parts.get(part) ?? []), record]);
    }
    for (const [part, partRecords] of [...parts].sort(([a], [b]) => a.localeCompare(b))) {
      documents.push(documentOf(`${name}-${part}`, partRecords, header));
    }
  }
  return documents;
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
      out: { type: "string" },
      records: { type: "string" },
    },
  });
  const { command, job, out, records } = values;
  if (records === undefined || out === undefined || job === undefined || command === undefined) {
    console.error(
      "usage: bun e2e/witness/report.ts --records <dir> --out <dir> --job <name> --command <text>"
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
  mkdirSync(out, { recursive: true });
  for (const document of witnessDocuments(witnessed, { command, job })) {
    const path = join(out, document.name);
    writeFileSync(path, `${document.text}\n`);
    console.log(path);
  }
  const failed = witnessed.filter((record) => verdictOf(record) === "error");
  for (const record of failed) {
    console.error(`${record.case.id} ${record.order.id}: ${record.errors.join("; ")}`);
  }
  process.exit(failed.length === 0 ? 0 : 1);
}
