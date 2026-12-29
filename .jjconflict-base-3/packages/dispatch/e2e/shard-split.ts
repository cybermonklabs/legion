import { titleSeparator } from "./configurations";

export type ShardWeights = {
  readonly source: {
    readonly read: string;
    readonly command: string;
    readonly runs: readonly { readonly run: number; readonly commit: string }[];
  };
  readonly projects: Readonly<Record<string, number>>;
  readonly files: Readonly<Record<string, Readonly<Record<string, number>>>>;
  readonly rows: Readonly<
    Record<string, Readonly<Record<string, Readonly<Record<string, number>>>>>
  >;
};

export type Row = {
  readonly project: string;
  readonly file: string;
  readonly title: string;
  readonly runs: boolean;
};

export type Unit = { readonly key: string; readonly rows: readonly Row[] };

export type Placed<U extends Unit = Unit> = U & {
  readonly seconds: number;
  readonly estimated: number;
  readonly shard: number;
};

export type UnitKind = "row" | "describe" | "file";

export function unitKey(
  kind: UnitKind,
  project: string,
  file: string,
  repeat: number,
  titles: readonly string[]
): string {
  return JSON.stringify([project, file, repeat, kind, titles.join(titleSeparator)]);
}

export function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1
    ? (sorted[middle] as number)
    : ((sorted[middle - 1] as number) + (sorted[middle] as number)) / 2;
}

function rowSeconds(
  row: Pick<Row, "project" | "file" | "title">,
  weights: ShardWeights
): { seconds: number; by: "row" | "file" | "project" } {
  const own = weights.rows[row.project]?.[row.file]?.[row.title];
  if (own !== undefined) return { by: "row", seconds: own };
  const file = weights.files[row.project]?.[row.file];
  if (file !== undefined) return { by: "file", seconds: file };
  const projectMedian = weights.projects[row.project] ?? median(Object.values(weights.projects));
  return { by: "project", seconds: projectMedian };
}

export function placeUnits<U extends Unit>(
  units: readonly U[],
  weights: ShardWeights,
  total: number
): { placed: Placed<U>[]; loads: number[] } {
  if (!Number.isInteger(total) || total < 1) {
    throw new Error(`a run splits into a whole number of legs, at least one, not ${total}`);
  }
  if (Object.keys(weights.projects).length === 0) {
    throw new Error("e2e/shard-weights.json holds no project, so no unit has a weight");
  }
  const weighed = units.map((unit) => {
    let seconds = 0;
    let estimated = 0;
    for (const row of unit.rows) {
      if (!row.runs) continue;
      const weight = rowSeconds(row, weights);
      seconds += weight.seconds;
      if (weight.by === "project") estimated += 1;
    }
    return { ...unit, estimated, seconds };
  });
  weighed.sort((a, b) => b.seconds - a.seconds || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  const loads = Array.from({ length: total }, () => 0);
  const placed = weighed.map((unit) => {
    let lightest = 0;
    for (let leg = 1; leg < total; leg += 1) {
      if ((loads[leg] as number) < (loads[lightest] as number)) lightest = leg;
    }
    loads[lightest] = (loads[lightest] as number) + unit.seconds;
    return { ...unit, shard: lightest + 1 };
  });
  return { loads, placed };
}

const tableDaysAtMost = 7;

const estimatedShareAtMost = 0.1;

export function tableWarnings(read: string, now: Date, rows: number, estimated: number): string[] {
  const warnings: string[] = [];
  const days = (now.getTime() - Date.parse(read)) / 86_400_000;
  if (!(days <= tableDaysAtMost)) {
    warnings.push(
      `e2e/shard-weights.json was read ${Number.isNaN(days) ? "at no date it names" : `${days.toFixed(1)} days ago`} ` +
        `(${read}), past the ${tableDaysAtMost} days of drift the browser step's hang guard allows for; ` +
        "read it again from packages/dispatch: bun e2e/tools/shard-weights.ts --main 17"
    );
  }
  if (rows > 0 && estimated / rows >= estimatedShareAtMost) {
    warnings.push(
      `${estimated} of this leg's ${rows} rows are in files e2e/shard-weights.json has no entry for, ` +
        `at least ${estimatedShareAtMost * 100}% of them; read it again from packages/dispatch: ` +
        "bun e2e/tools/shard-weights.ts --main 17"
    );
  }
  return warnings;
}

export function dependencyProjects(
  projects: readonly { readonly dependencies?: readonly string[]; readonly teardown?: string }[]
): Set<string> {
  const names = new Set<string>();
  for (const project of projects) {
    for (const name of project.dependencies ?? []) names.add(name);
    if (project.teardown !== undefined) names.add(project.teardown);
  }
  return names;
}
