import { defineRoute } from "../../http";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations, gradesRefresh } from "./grades";
import { mergeMigrations } from "./merges";
import { readExperiment, readExperimentList } from "./read";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";

export const migrations = [...storageMigrations, ...gradeMigrations, ...mergeMigrations];

/** Tool time, model cost and the CI grades, all from the store. */
export function refresh(store: StoreReader) {
  return [...costAndToolsRefresh(store), ...gradesRefresh(store)];
}

export function routes({ model }: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      summary:
        "Read the selected experiments' delivered proofs and other merges, with the CI grades beside them, beside their agents' time and model cost by role, with each role's sessions of most work and the age of each source.",
      handle({ selection }) {
        return withSelection(model, selection, (read) => readExperiment(model.db, read));
      },
    }),
    defineRoute({
      path: "/api/experiment/list",
      schema: experimentListSchema,
      experiments: true,
      summary: "Read the experiments with sessions in the selected window, most sessions first.",
      handle({ selection }) {
        return withSelection(model, selection, (read) => readExperimentList(model.db, read));
      },
    }),
  ];
}
