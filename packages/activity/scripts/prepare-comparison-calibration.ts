import { once } from "node:events";
import { join } from "node:path";
import {
  calibrationLengths,
  calibrationHourMs as hour,
  type ObservedPair,
} from "../server/compare/calibration";
import { type IssueContribution, issueComparison } from "../server/compare/issues";

interface Population {
  name: string;
  first: number;
  T: number;
  shares: { name: string }[];
  issueStatus: string;
}

interface StudyWindow {
  G: number;
  N: Float64Array[];
  D: Float64Array[];
  NH: Float64Array[];
  DH: Float64Array[];
  unknown: boolean[];
}

interface WindowMeasure {
  observed: IssueContribution[];
  doubled: IssueContribution[];
  reason: string | null;
}

const [root, config, configHash, manifest] = process.argv.slice(2);
if (!(root && config && configHash && manifest)) {
  throw new Error(
    "Usage: bun scripts/prepare-comparison-calibration.ts <study root> <pool config> <config sha256> <file manifest>"
  );
}
/** @internal The operator supplies the archived study's module directory at runtime. */
const { loadPopulation, buildWindow } = await import(join(root, "main/data75.ts"));
const { loadIssueData } = await import(join(root, "main/issues75.ts"));
const { changeShare } = await import(join(root, "main/lib75.ts"));
const dir = join(root, "data");
const wanted = [
  "part_share:work",
  "part_share:waiting",
  "role_share:implementer",
  "tool_share:tool:eval",
];
const populations = (await Bun.file(config).json()).pools as { name: string; merges?: string }[];
const experiments = populations.filter((population) => population.merges !== undefined);
if (experiments.length === 0)
  throw new Error("The configuration names no experiment repositories.");
const [header, ...files] = (await Bun.file(manifest).text()).trimEnd().split("\n");
if (header !== "population\tkind\tpath\tbytes\tsha256\tmtime_utc") {
  throw new Error("Unexpected study manifest fields.");
}

function recordedAt<T>(values: ArrayLike<T>, index: number): T {
  const value = values[index];
  if (value === undefined) throw new Error(`The study reader omitted input at index ${index}.`);
  return value;
}

function measureOf(pool: Population, win: StudyWindow, name: string, hours: number): WindowMeasure {
  const index = pool.shares.findIndex((measure) => measure.name === name);
  if (pool.issueStatus !== "ok" || index < 0 || win.unknown[index]) {
    return {
      observed: [],
      doubled: [],
      reason:
        pool.issueStatus !== "ok"
          ? "Issue mapping is unavailable for this experiment."
          : index < 0
            ? "The source does not record this measure in this experiment."
            : "At least one issue contribution has unknown tool work.",
    };
  }
  const numerators = win.N[index];
  const denominators = win.D[index];
  if (numerators?.length !== win.G || denominators?.length !== win.G) {
    throw new Error(`The study reader gave incomplete issue contributions for ${name}.`);
  }
  const observed = Array.from(numerators, (numerator, i) => ({
    numerator,
    denominator: recordedAt(denominators, i),
  }));
  const { c } = changeShare(
    recordedAt(win.NH, index),
    recordedAt(win.DH, index),
    win.G,
    hours,
    new Uint8Array(win.G).fill(1)
  ) as { c: Float64Array };
  if (c.length !== win.G) {
    throw new Error(`The study reader gave incomplete doubled contributions for ${name}.`);
  }
  const doubled = observed.map(({ numerator, denominator }, i) => ({
    numerator: numerator + recordedAt(c, i),
    denominator,
  }));
  return { observed, doubled, reason: null };
}

function score(a: WindowMeasure, b: WindowMeasure, doubled: boolean) {
  const unavailable = a.reason ?? b.reason;
  if (unavailable !== null) return { value: null, reason: unavailable };
  const result = issueComparison(a.observed, doubled ? b.doubled : b.observed);
  return result.reason !== undefined
    ? { value: null, reason: result.reason }
    : { value: Math.abs(result.difference) / result.baseThreshold, reason: null };
}

for (const { name } of experiments) {
  const entries = files.filter((row) => row.startsWith(`${name}\t`));
  const kinds = new Set<string>();
  for (const row of entries) {
    const [, kind, path, size, expectedHash] = row.split("\t");
    if (!(kind && path && size && expectedHash))
      throw new Error(`Incomplete manifest row for ${name}.`);
    const file = Bun.file(path);
    const contents = await file.arrayBuffer();
    const hash = new Bun.CryptoHasher("sha256").update(contents).digest("hex");
    if (contents.byteLength !== Number(size) || hash !== expectedHash) {
      throw new Error(`Recorded ${kind} file has changed for ${name}.`);
    }
    kinds.add(kind);
  }
  if (
    !["sessionHours", "members", "toolwork", "toolstate", "issues"].every((kind) => kinds.has(kind))
  ) {
    throw new Error(`The manifest omits a required input for ${name}.`);
  }
  const { pool } = loadPopulation(config, configHash, name) as { pool: Population };
  const { counts } = loadIssueData([pool], dir);
  const issueCounts = counts.get(name);
  if (
    !issueCounts ||
    issueCounts.lines === 0 ||
    issueCounts.sumMismatch !== 0 ||
    issueCounts.unmatched !== 0
  ) {
    throw new Error(`Issue-time rows do not reconcile with the session hours for ${name}.`);
  }
  console.error(
    JSON.stringify({
      experiment: name,
      hours: pool.T,
      inputs: entries.length,
      issue_counts: issueCounts,
    })
  );
  for (const hours of calibrationLengths) {
    const starts = Math.max(pool.T - hours + 1, 0);
    const windows = Array.from({ length: starts }, (_, offset) => {
      const window = buildWindow(pool, offset, hours, offset, { withLists: false }) as StudyWindow;
      return wanted.map((measure) => measureOf(pool, window, measure, hours));
    });
    let adjacent = 0;
    let nonoverlapping = 0;
    for (let a = 0; a + hours < starts; a++) {
      for (let b = a + hours; b < starts; b++) {
        const baseline = [pool.first + a * hour, pool.first + (a + hours) * hour] as const;
        const compared = [pool.first + b * hour, pool.first + (b + hours) * hour] as const;
        nonoverlapping++;
        const forms: ObservedPair["form"][] = ["two_selections"];
        if (b === a + hours) {
          forms.push("before_after");
          adjacent++;
        }
        const first = recordedAt(windows, a);
        const second = recordedAt(windows, b);
        for (const [i, measure] of wanted.entries()) {
          const aMeasure = recordedAt(first, i);
          const bMeasure = recordedAt(second, i);
          const unchanged = score(aMeasure, bMeasure, false);
          const doubled = score(aMeasure, bMeasure, true);
          for (const form of forms) {
            const row: ObservedPair = {
              experiment: name,
              measure,
              form,
              baseline,
              compared,
              unchanged: unchanged.value,
              doubled: doubled.value,
              unchanged_reason: unchanged.reason,
              doubled_reason: doubled.reason,
            };
            if (!process.stdout.write(`${JSON.stringify(row)}\n`)) {
              await once(process.stdout, "drain");
            }
          }
        }
      }
    }
    console.error(JSON.stringify({ experiment: name, length: hours, adjacent, nonoverlapping }));
  }
}
