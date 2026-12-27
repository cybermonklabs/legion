import { defineRoute } from "../../http";
import { withSelection } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { readExperiment, readExperimentList } from "./read";

export { migrations, refresh } from "./storage";

export function routes({ model }: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      summary:
        "Read the selected experiments' delivered proofs beside their agents' time by role, with each role's sessions of most work.",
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
