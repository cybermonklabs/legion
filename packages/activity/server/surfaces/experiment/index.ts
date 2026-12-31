import { createMlflowReaders } from "../../sources/mlflow";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies, SurfaceProcess } from "../../surface-modules";
import { warmComparisons } from "./comparison-warm";
import { gradeMigrations, gradesRefresh } from "./grades";
import { experimentIssueTimeMigrations, experimentIssueTimeRefresh } from "./issue-time";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import { experimentMessageMigrations, experimentMessageRefresh } from "./message-presence";
import type { ExperimentConfiguration } from "./read";
import { recordMigrations, recordRefresh } from "./record";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";
import { experimentTimeSplitRefresh } from "./time-split-refresh";
import { experimentTimeSplitMigrations } from "./time-split-store";
import { routes as v2Routes } from "./v2";

export const migrations = [
  ...storageMigrations,
  ...gradeMigrations,
  ...mergeFactsMigrations,
  ...experimentMessageMigrations,
  ...experimentIssueTimeMigrations,
  ...experimentTimeSplitMigrations,
  ...recordMigrations,
];

const configuration = (): ExperimentConfiguration => ({
  project: process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined,
});

/**
 * Tool time, model cost, message presence, project-scoped merge and grade facts, and the record
 * each experiment keeps of itself.
 */
export function refresh(store: StoreReader) {
  const { project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    experimentMessageRefresh(store),
    experimentIssueTimeRefresh(store),
    experimentTimeSplitRefresh(store),
    recordRefresh(createMlflowReaders()),
    ...(project === undefined
      ? []
      : [mergeFactsRefresh(store, project), gradesRefresh(store, project)]),
  ];
}

export function routes({
  model,
  store,
  answers,
}: Pick<SurfaceDependencies, "model" | "store" | "answers">) {
  return [...v2Routes({ model, store, answers })] as const;
}

/**
 * The comparison's warm process: it recomputes the comparisons clients asked for at each new
 * commit stamp of the read model, so a repeat request answers from the answer cache.
 */
export const surfaceProcess: SurfaceProcess = {
  name: "experiment-answers",
  background: true,
  async run({ model, store, answers }) {
    if (answers === undefined)
      throw new Error("The comparison warm process needs the answer cache.");
    await warmComparisons({ model, store, answers }, new AbortController().signal);
  },
};
