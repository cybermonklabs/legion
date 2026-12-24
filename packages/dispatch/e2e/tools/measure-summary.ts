import type { MeasureRecord } from "../measure-reporter";

const usage =
  "usage: bun e2e/tools/measure-summary.ts <records.jsonl> [more.jsonl ...]\n" +
  "  <records.jsonl>  the rows one measured run wrote (E2E_MEASURE_FILE)";

type MeasuredMs = "resetSqlMs" | "resetFakesMs" | "signInMs" | "firstPageLoadMs";

interface Part {
  readonly part: string;
  readonly field: MeasuredMs;
}

const parts: readonly Part[] = [
  { part: "reset-sql", field: "resetSqlMs" },
  { part: "reset-fakes", field: "resetFakesMs" },
  { part: "sign-in", field: "signInMs" },
  { part: "first-page-load", field: "firstPageLoadMs" },
];

const WORKER_SCOPED_SHARE = 0.1;

export interface PartSummary {
  part: string;
  medianMs: number;
  rows: number;
}

export interface Summary {
  parts: PartSummary[];
  sum: PartSummary;
}

function median(values: readonly number[]): number {
  if (values.length === 0) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

function shares(records: readonly MeasureRecord[], field: MeasuredMs): (number | undefined)[] {
  const byWorker = new Map<number, number[]>();
  records.forEach((record, index) => {
    const rows = byWorker.get(record.workerIndex);
    if (rows === undefined) byWorker.set(record.workerIndex, [index]);
    else rows.push(index);
  });
  const counted: (number | undefined)[] = records.map(() => undefined);
  for (const rows of byWorker.values()) {
    const paid = rows.filter((index) => records[index][field] > 0);
    if (paid.length === 0) continue;
    if (paid.length < rows.length * WORKER_SCOPED_SHARE) {
      const total = paid.reduce((sum, index) => sum + records[index][field], 0);
      const share = total / rows.length;
      for (const index of rows) counted[index] = share;
      continue;
    }
    for (const index of paid) counted[index] = records[index][field];
  }
  return counted;
}

export function summarise(records: readonly MeasureRecord[]): Summary {
  const rowTotals = records.map(() => 0);
  const rowCounts = records.map(() => false);
  const summaries = parts.map(({ part, field }) => {
    const values: number[] = [];
    shares(records, field).forEach((ms, index) => {
      if (ms === undefined) return;
      values.push(ms);
      rowTotals[index] += ms;
      rowCounts[index] = true;
    });
    return { part, medianMs: median(values), rows: values.length };
  });
  const totals = rowTotals.filter((_, index) => rowCounts[index]);
  return {
    parts: summaries,
    sum: { part: "sum", medianMs: median(totals), rows: totals.length },
  };
}

export function markdownTable(summary: Summary): string {
  const lines = ["| part | median ms | rows |", "| --- | ---: | ---: |"];
  for (const row of [...summary.parts, summary.sum]) {
    lines.push(`| ${row.part} | ${row.medianMs.toFixed(1)} | ${row.rows} |`);
  }
  lines.push(
    "",
    "The `sum` row is the median of each row's own summed parts, not the sum of the medians above."
  );
  return lines.join("\n");
}

function parseRecords(text: string, file: string): MeasureRecord[] {
  const records: MeasureRecord[] = [];
  const lines = text.split("\n");
  for (let i = 0; i < lines.length; i += 1) {
    if (lines[i].trim() === "") continue;
    try {
      records.push(JSON.parse(lines[i]) as MeasureRecord);
    } catch (error) {
      console.error(
        `measure-summary: ${file}:${i + 1} is not a record: ` +
          (error instanceof Error ? error.message : String(error))
      );
      process.exit(1);
    }
  }
  return records;
}

if (import.meta.main) {
  const files = process.argv.slice(2);
  if (files.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  const tables: string[] = [];
  for (const file of files) {
    let text: string;
    try {
      text = await Bun.file(file).text();
    } catch (error) {
      console.error(
        `measure-summary: cannot read ${file}: ` +
          (error instanceof Error ? error.message : String(error))
      );
      console.error(usage);
      process.exit(2);
    }
    const records = parseRecords(text, file);
    if (records.length === 0) {
      console.error(`measure-summary: ${file} holds no records, so there is nothing to summarise`);
      process.exit(1);
    }
    tables.push(`## ${file}\n\n${markdownTable(summarise(records))}`);
  }
  process.stdout.write(`${tables.join("\n\n")}\n`);
}
