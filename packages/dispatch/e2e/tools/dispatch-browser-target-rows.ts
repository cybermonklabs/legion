import { appendFileSync, existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";

import { type LegRows, legRowFaults, shownRow } from "../leg-rows";

export type ExpectedTarget =
  | { readonly label: string; readonly lane: string; readonly shard: number }
  | { readonly label: string; readonly project: string };

export type TargetRecord = {
  readonly label: string;
  readonly source: string;
  readonly outputs: string;
};

class InputError extends Error {}

/** The seconds of Playwright run one spec group may take: browser-groups.bzl packs each group to
 *  about 35 s of rows, and a group and its setup must end inside the 10 minutes a test-browser leg
 *  may take. */
export const GROUP_SECONDS = 600;

function canonicalLabel(label: string): string {
  return label.replace(/^@@?(?=\/\/)/u, "");
}

function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

export function parseExpected(text: string, source = "browser-expected.json"): ExpectedTarget[] {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    throw new InputError(
      `${source} is not JSON: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const targets = field(value, "targets");
  if (!Array.isArray(targets)) throw new InputError(`${source} holds no "targets" list`);
  const seen = new Set<string>();
  return targets.map((entry: unknown, index): ExpectedTarget => {
    const where = `${source}'s target ${index}`;
    if (typeof entry !== "object" || entry === null) {
      throw new InputError(`${where} is not an object`);
    }
    const label = field(entry, "label");
    const lane = field(entry, "lane");
    const shard = field(entry, "shard");
    const project = field(entry, "project");
    if (typeof label !== "string" || !canonicalLabel(label).startsWith("//")) {
      throw new InputError(`${where} has no label of the form //<package>:<target>`);
    }
    const canonical = canonicalLabel(label);
    if (seen.has(canonical)) throw new InputError(`${where} names ${canonical} a second time`);
    seen.add(canonical);
    if (project !== undefined) {
      if (lane !== undefined || shard !== undefined) {
        throw new InputError(`${where} (${canonical}) gives both a project and a lane`);
      }
      if (typeof project !== "string" || !/^[a-z][a-z0-9-]*$/u.test(project)) {
        throw new InputError(`${where} (${canonical}) gives a project that is no project name`);
      }
      return { label: canonical, project };
    }
    if (
      typeof lane !== "string" ||
      !/^[a-z][a-z0-9-]*$/u.test(lane) ||
      typeof shard !== "number" ||
      !Number.isInteger(shard) ||
      shard < 1
    ) {
      throw new InputError(
        `${where} (${canonical}) gives neither a lane with a whole shard number from 1 nor a project`
      );
    }
    return { label: canonical, lane, shard };
  });
}

function labelParts(label: string): [string, string] {
  const body = canonicalLabel(label).replace(/^\/\//u, "");
  const colon = body.lastIndexOf(":");
  if (colon >= 0) return [body.slice(0, colon), body.slice(colon + 1)];
  return [body, body.slice(body.lastIndexOf("/") + 1)];
}

function recordsOf(file: string): TargetRecord[] {
  const labels = new Set<string>();
  readFileSync(file, "utf8")
    .split("\n")
    .forEach((line, index) => {
      if (line.trim() === "") return;
      let label: unknown;
      try {
        label = field(field(JSON.parse(line), "id"), "label");
      } catch (error) {
        throw new InputError(
          `${file}:${index + 1} is not JSON: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      if (typeof label !== "string" || label === "") {
        throw new InputError(`${file}:${index + 1} names no label (id.label)`);
      }
      labels.add(canonicalLabel(label));
    });
  return [...labels].sort().map((label) => {
    const [pkg, name] = labelParts(label);
    return {
      label,
      source: file,
      outputs: join(dirname(file), "testlogs", pkg, name, "test.outputs"),
    };
  });
}

export function readRecords(dir: string): TargetRecord[] {
  if (!existsSync(dir) || !statSync(dir).isDirectory()) {
    throw new InputError(`${dir} is not a directory of the legs' evidence`);
  }
  const legs = readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => entry.name)
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  const records: TargetRecord[] = [];
  for (const leg of legs) {
    const file = join(dir, leg, "ordinary", "test-results.jsonl");
    if (existsSync(file)) records.push(...recordsOf(file));
  }
  return records;
}

function owedFiles(target: ExpectedTarget): {
  readonly blob: string;
  readonly count: string;
  readonly seconds?: string;
  readonly lists?: { readonly leg: string; readonly selection: string; readonly ran: string };
} {
  if ("project" in target) {
    return {
      blob: `blob-report/report-alone-${target.project}.zip`,
      count: `rows/alone-${target.project}.txt`,
    };
  }
  const leg = `${target.lane}-shard-${target.shard}`;
  return {
    blob: `blob-report/report-${leg}.zip`,
    count: `rows/${leg}.txt`,
    seconds: `rows/${leg}.seconds`,
    lists: { leg, selection: `rows/${leg}.selection.jsonl`, ran: `rows/${leg}.ran.jsonl` },
  };
}

function shown(target: ExpectedTarget): string {
  return "project" in target
    ? `${target.label} (project ${target.project})`
    : `${target.label} (lane ${target.lane}, shard ${target.shard})`;
}

export function targetRowFaults(
  expected: readonly ExpectedTarget[],
  records: readonly TargetRecord[]
): { faults: string[]; lanes: string[]; slow: string[] } {
  const faults: string[] = [];
  const slow: string[] = [];
  const recordsOfLabel = new Map<string, TargetRecord[]>();
  for (const record of records) {
    recordsOfLabel.set(record.label, [...(recordsOfLabel.get(record.label) ?? []), record]);
  }
  const expectedLabels = new Set(expected.map((target) => target.label));
  for (const [label, theirs] of [...recordsOfLabel].sort(([a], [b]) => (a < b ? -1 : 1))) {
    if (!expectedLabels.has(label)) {
      faults.push(
        `${label} left a record (${theirs.map((record) => record.source).join(", ")}) but is no ` +
          "browser target this run selected, so the legs ran a target the selection did not hold"
      );
    }
  }
  const lanes = new Map<string, { owed: number; legs: LegRows[] }>();
  for (const target of expected) {
    let tally: { owed: number; legs: LegRows[] } | undefined;
    if ("lane" in target) {
      tally = lanes.get(target.lane) ?? { owed: 0, legs: [] };
      tally.owed += 1;
      lanes.set(target.lane, tally);
    }
    const theirs = recordsOfLabel.get(target.label) ?? [];
    if (theirs.length === 0) {
      faults.push(`${shown(target)} left no record in any leg, so nothing shows that it ran`);
      continue;
    }
    if (theirs.length > 1) {
      faults.push(
        `${shown(target)} left ${theirs.length} records ` +
          `(${theirs.map((record) => record.source).join(", ")}), so it ran in more than one leg`
      );
      continue;
    }
    const [record] = theirs as [TargetRecord];
    const owed = owedFiles(target);
    const wanted = [owed.blob, owed.count];
    if (owed.seconds) wanted.push(owed.seconds);
    if (owed.lists) wanted.push(owed.lists.selection, owed.lists.ran);
    const absent = wanted.filter((file) => !existsSync(join(record.outputs, file)));
    if (absent.length > 0) {
      faults.push(
        `${shown(target)} owes ${absent.join(", ")} in ${record.outputs}, which ` +
          `${absent.length === 1 ? "is" : "are"} missing`
      );
      continue;
    }
    const count = readFileSync(join(record.outputs, owed.count), "utf8").trim();
    if (!/^[0-9]+$/u.test(count)) {
      faults.push(
        `${shown(target)} wrote the row count '${count}' in ${join(record.outputs, owed.count)}, ` +
          "not a whole number of rows"
      );
      continue;
    }
    if (owed.seconds) {
      const seconds = readFileSync(join(record.outputs, owed.seconds), "utf8").trim();
      if (!/^[0-9]+$/u.test(seconds)) {
        faults.push(
          `${shown(target)} wrote the seconds '${seconds}' in ${join(record.outputs, owed.seconds)}, ` +
            "not a whole number of seconds"
        );
        continue;
      }
      if (Number(seconds) > GROUP_SECONDS) {
        slow.push(
          `${shown(target)} took ${seconds} s, more than the ${GROUP_SECONDS} s a spec group ` +
            "may take: move specs from its list in packages/dispatch/browser-groups.bzl to a shorter group"
        );
      }
    }
    if (owed.lists && tally) {
      const rows = (file: string) =>
        readFileSync(join(record.outputs, file), "utf8")
          .split("\n")
          .filter((line) => line !== "");
      tally.legs.push({
        leg: owed.lists.leg,
        selection: rows(owed.lists.selection),
        ran: rows(owed.lists.ran),
      });
    }
  }
  const accounted: string[] = [];
  for (const [lane, { owed, legs }] of [...lanes].sort(([a], [b]) => (a < b ? -1 : 1))) {
    if (legs.length !== owed) continue;
    accounted.push(lane);
    for (const fault of legRowFaults(legs, shownRow)) faults.push(`lane ${lane}: ${fault}`);
  }
  return { faults, lanes: accounted, slow };
}

const usage =
  "usage: bun packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts " +
  "--expected <browser-expected.json> --records <dir>\n" +
  "  --expected  the browser targets ci.yaml's targets job selected, with their identities\n" +
  "  --records   the test-browser legs' evidence: each leg artifact's ordinary/test-results.jsonl\n" +
  "              and ordinary/testlogs/";

export function readTargetRows(argv: readonly string[]): { status: 0 | 1 | 2; lines: string[] } {
  let expectedPath: string | undefined;
  let recordsDir: string | undefined;
  for (let index = 0; index < argv.length; index += 2) {
    const [flag, value] = [argv[index], argv[index + 1]];
    if (value === undefined) return { status: 2, lines: [usage] };
    if (flag === "--expected") expectedPath = value;
    else if (flag === "--records") recordsDir = value;
    else return { status: 2, lines: [usage] };
  }
  if (expectedPath === undefined || recordsDir === undefined) return { status: 2, lines: [usage] };
  let expected: ExpectedTarget[];
  let records: TargetRecord[];
  try {
    if (!existsSync(expectedPath)) throw new InputError(`${expectedPath} does not exist`);
    expected = parseExpected(readFileSync(expectedPath, "utf8"), expectedPath);
    records = readRecords(recordsDir);
  } catch (error) {
    if (!(error instanceof InputError)) throw error;
    return {
      status: 2,
      lines: [`::error title=dispatch-browser target rows::${error.message}`],
    };
  }
  const { faults, lanes, slow } = targetRowFaults(expected, records);
  const warnings = slow.map((line) => `::warning title=dispatch-browser group time::${line}`);
  if (faults.length > 0) {
    return {
      status: 1,
      lines: [
        ...warnings,
        ...faults.map((fault) => `::error title=dispatch-browser target rows::${fault}`),
      ],
    };
  }
  const accounted =
    lanes.length > 0
      ? `, and the shard targets of ${lanes.join(", ")} ran each row of their selection once`
      : "";
  return {
    status: 0,
    lines: [
      ...warnings,
      `::notice title=dispatch-browser target rows::the ${expected.length} browser targets each ` +
        `left one record with the blob report and row count it owes${accounted}`,
    ],
  };
}

if (import.meta.main) {
  const { status, lines: printed } = readTargetRows(process.argv.slice(2));
  const summary = process.env.GITHUB_STEP_SUMMARY;
  for (const line of printed) {
    if (line === usage) {
      console.error(line);
      continue;
    }
    console.log(line);
    if (summary) appendFileSync(summary, `${line.replace(/^::[^:]*::/, "")}\n\n`);
  }
  process.exit(status);
}
