import { once } from "node:events";
import { existsSync } from "node:fs";
import { mkdtemp, rename, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, extname, join, resolve } from "node:path";
import {
  calibrationLengths,
  calibrationHourMs as hour,
  type ObservedPair,
} from "../server/compare/calibration";
import { type IssueContribution, issueComparison } from "../server/compare/issues";

interface PoolConfig {
  name: string;
  sessionHours: string[];
  members: string[];
  toolwork?: string[];
  toolstate?: string[];
  merges?: string;
}

type ExperimentConfig = PoolConfig & { merges: string };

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
const { loadPopulation, buildWindow } = await import(resolve(root, "main/data75.ts"));
const { loadIssueData } = await import(resolve(root, "main/issues75.ts"));
const { changeShare } = await import(resolve(root, "main/lib75.ts"));
const dataDir = resolve(root, "data");
const wanted = [
  "part_share:work",
  "part_share:waiting",
  "role_share:implementer",
  "tool_share:tool:eval",
];
const configBytes = await Bun.file(config).arrayBuffer();
if (sha256(configBytes) !== configHash) throw new Error("The study configuration digest differs.");
const { pools } = JSON.parse(new TextDecoder().decode(configBytes)) as { pools: PoolConfig[] };
const experiments = pools.filter(
  (pool): pool is ExperimentConfig => typeof pool.merges === "string"
);
if (experiments.length === 0)
  throw new Error("The configuration names no experiment repositories.");
const [header, ...files] = (await Bun.file(manifest).text()).trimEnd().split("\n");
if (header !== "population\tkind\tpath\tbytes\tsha256\tmtime_utc") {
  throw new Error("Unexpected study manifest fields.");
}

function sha256(contents: ArrayBuffer | string): string {
  return new Bun.CryptoHasher("sha256").update(contents).digest("hex");
}

async function loadRecordedPool(experiment: ExperimentConfig, entries: string[]) {
  const { name } = experiment;
  if (basename(name) !== name) throw new Error(`Invalid experiment filename: ${name}.`);
  const staging = await mkdtemp(join(tmpdir(), "activity-calibration-"));
  try {
    const verified = new Map<string, string>();
    const kinds = new Set<string>();
    for (const [index, row] of entries.entries()) {
      const [, kind, path, size, expectedHash] = row.split("\t");
      if (!(kind && path && size && expectedHash)) {
        throw new Error(`Incomplete manifest row for ${name}.`);
      }
      const source = resolve(path);
      const contents = await Bun.file(source)
        .arrayBuffer()
        .catch((cause) => {
          throw new Error(`Cannot read the recorded ${kind} file for ${name}.`, { cause });
        });
      if (contents.byteLength !== Number(size) || sha256(contents) !== expectedHash) {
        throw new Error(`Recorded ${kind} file has changed for ${name}.`);
      }
      const snapshot = join(staging, `input-${index}${extname(source)}`);
      await Bun.write(snapshot, contents);
      verified.set(`${kind}\t${source}`, snapshot);
      kinds.add(kind);
    }
    for (const kind of ["sessionHours", "members", "toolwork", "toolstate", "issues"]) {
      if (!kinds.has(kind)) throw new Error(`The manifest omits the ${kind} input for ${name}.`);
    }
    const verifiedPath = (kind: string, path: string) => {
      const snapshot = verified.get(`${kind}\t${resolve(path)}`);
      if (!snapshot) throw new Error(`The manifest does not list the ${kind} input for ${name}.`);
      return snapshot;
    };
    const plainIssues = join(dataDir, `issues-${name}.tsv`);
    const issues = existsSync(`${plainIssues}.gz`) ? `${plainIssues}.gz` : plainIssues;
    await rename(verifiedPath("issues", issues), join(staging, basename(issues)));
    const credit = join(dataDir, `merge-credit-${name}.tsv`);
    if (kinds.has("merge-credit") || existsSync(credit)) {
      await rename(verifiedPath("merge-credit", credit), join(staging, basename(credit)));
    }
    const stagedPool = {
      ...experiment,
      sessionHours: experiment.sessionHours.map((path) => verifiedPath("sessionHours", path)),
      members: experiment.members.map((path) => verifiedPath("members", path)),
      toolwork: experiment.toolwork?.map((path) => verifiedPath("toolwork", path)),
      toolstate: experiment.toolstate?.map((path) => verifiedPath("toolstate", path)),
      merges: verifiedPath("merges", experiment.merges),
    };
    const stagedConfig = join(staging, "config.json");
    const stagedConfigText = JSON.stringify({ pools: [stagedPool] });
    await Bun.write(stagedConfig, stagedConfigText);
    const { pool } = loadPopulation(stagedConfig, sha256(stagedConfigText), name) as {
      pool: Population;
    };
    const { counts } = loadIssueData([pool], staging);
    return { pool, issueCounts: counts.get(name) };
  } finally {
    await rm(staging, { recursive: true, force: true });
  }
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

for (const experiment of experiments) {
  const { name } = experiment;
  const entries = files.filter((row) => row.startsWith(`${name}\t`));
  const { pool, issueCounts } = await loadRecordedPool(experiment, entries);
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
