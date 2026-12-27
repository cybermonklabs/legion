import { defineRoute } from "../../http";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations, gradesRefresh } from "./grades";
import { readExperiment, readExperimentList } from "./read";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";

export const migrations = [...storageMigrations, ...gradeMigrations];

/** Tool time and model cost from the store, and the CI grades through GitHub with the Overview's token. */
export function refresh(store: StoreReader) {
  const tokenFile = process.env.ACTIVITY_GIT_TOKEN_FILE;
  const token = async () => (tokenFile ? (await Bun.file(tokenFile).text()).trim() : "");
  return [...costAndToolsRefresh(store), ...gradesRefresh(token)];
}

export function routes({ model }: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      summary:
        "Read the selected experiments' graded output and merges beside their agents' time and model cost by role, with each role's sessions of most work.",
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
