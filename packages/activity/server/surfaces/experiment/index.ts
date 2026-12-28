import { defineRoute } from "../../http";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations } from "./grades";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import type { ExperimentConfiguration } from "./merges";
import { readExperiment, readExperimentList, refuseBrokenHours, wholeHours } from "./read";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";

export const migrations = [...storageMigrations, ...gradeMigrations, ...mergeFactsMigrations];

const configuration = (): ExperimentConfiguration => ({
  owner: process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER || undefined,
  project: process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined,
});

/**
 * Tool time and model cost, and the merge facts, from the store. The merge facts step runs only
 * while `ACTIVITY_EXPERIMENT_REPOSITORY_OWNER` and `ACTIVITY_EXPERIMENT_PROJECT` are both set;
 * otherwise the read says which is missing. The grades wait for their scoped read (`grades.ts`).
 */
export function refresh(store: StoreReader) {
  const { owner, project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    ...(owner === undefined || project === undefined
      ? []
      : [mergeFactsRefresh(store, owner, project)]),
  ];
}

export function routes({ model }: SurfaceDependencies) {
  const settings = configuration();
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      summary:
        "Read the selected experiments' delivered proofs and other merges, with the CI grades beside them, beside their agents' time and model cost by role, with each role's sessions of most work and the age of each source. Each bound of the window is a whole UTC hour: a fixed window with another bound is refused, and a rolling window's bounds are set down to their whole hours.",
      handle({ selection }) {
        refuseBrokenHours(selection.window);
        return withSelection(model, selection, (read) =>
          readExperiment(model.db, wholeHours(read, selection.window), settings)
        );
      },
    }),
    defineRoute({
      path: "/api/experiment/list",
      schema: experimentListSchema,
      experiments: true,
      summary: "Read the experiments with sessions in the selected window, most sessions first.",
      handle({ selection }) {
        return withSelection(model, selection, (read) =>
          readExperimentList(model.db, read, settings.owner)
        );
      },
    }),
  ];
}
