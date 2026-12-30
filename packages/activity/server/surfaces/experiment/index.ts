import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { gradeMigrations, gradesRefresh } from "./grades";
import { experimentIssueTimeMigrations, experimentIssueTimeRefresh } from "./issue-time";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import { experimentMessageMigrations, experimentMessageRefresh } from "./message-presence";
import type { ExperimentConfiguration } from "./read";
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
];

const configuration = (): ExperimentConfiguration => ({
  project: process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined,
});

/** Tool time, model cost, message presence and project-scoped merge and grade facts. */
export function refresh(store: StoreReader) {
  const { project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    experimentMessageRefresh(store),
    experimentIssueTimeRefresh(store),
    experimentTimeSplitRefresh(store),
    ...(project === undefined
      ? []
      : [mergeFactsRefresh(store, project), gradesRefresh(store, project)]),
  ];
}

export function routes({ model, store }: Pick<SurfaceDependencies, "model" | "store">) {
  return [...v2Routes({ model, store })] as const;
}
