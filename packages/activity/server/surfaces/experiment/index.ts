import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations } from "./grades";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import { experimentMessageMigrations, experimentMessageRefresh } from "./message-presence";
import {
  type ExperimentConfiguration,
  readExperiment,
  readExperimentList,
  refuseWindow,
  wholeHours,
} from "./read";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";

export const migrations = [
  ...storageMigrations,
  ...gradeMigrations,
  ...mergeFactsMigrations,
  ...experimentMessageMigrations,
];

const configuration = (): ExperimentConfiguration => ({
  project: process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined,
});

const pageRules = {
  limit: { fallback: 50, min: 1, max: 200, rule: "a whole number from 1 to 200" },
  offset: {
    fallback: 0,
    min: 0,
    max: Number.MAX_SAFE_INTEGER,
    rule: "a whole number of 0 or more",
  },
} as const;

function pageNumber(url: URL, name: keyof typeof pageRules) {
  const { fallback, min, max, rule } = pageRules[name];
  const values = url.searchParams.getAll(name);
  if (values.length === 0) return fallback;
  const value = Number(values[0]);
  if (values.length > 1 || !/^\d+$/.test(values[0] ?? "") || value < min || value > max)
    throw new HttpError(400, "INVALID_QUERY", `Supply one ${name}: ${rule}.`, undefined, name);
  return value;
}

/**
 * Tool time, model cost, message presence and merge facts from the store. The merge facts step
 * runs only while `ACTIVITY_EXPERIMENT_PROJECT` is set. The grades wait for their scoped read
 * (`grades.ts`).
 */
export function refresh(store: StoreReader) {
  const { project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    experimentMessageRefresh(store),
    ...(project === undefined ? [] : [mergeFactsRefresh(store, project)]),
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
        "Read the selected experiments' delivered proofs and other merges, with the CI grades beside them, beside their agents' time and model cost by role, with each role's sessions of most work and the age of each source. Each bound of the window is a whole UTC hour, and the window is 168 hours or less: a fixed window with another bound or a longer one is refused with 400 INVALID_QUERY, and a rolling window's bounds are set down to their whole hours.",
      handle({ selection }) {
        refuseWindow(selection.window);
        return withSelection(model, selection, (read) =>
          readExperiment(model.db, wholeHours(read, selection.window), settings)
        );
      },
    }),
    defineRoute({
      path: "/api/experiment/list",
      schema: experimentListSchema,
      experiments: true,
      summary:
        "Read one page of the experiments with sessions in the selected window, most sessions first, then by ID, with the exact number of such experiments. The window takes the Experiment item's rule: whole UTC hours, 168 hours or less.",
      parameters: [
        {
          name: "limit",
          description: "The most experiments to return, from 1 to 200; 50 by default.",
        },
        { name: "offset", description: "The experiments to skip first, 0 or more; 0 by default." },
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ selection, url }) {
        refuseWindow(selection.window);
        const page = { limit: pageNumber(url, "limit"), offset: pageNumber(url, "offset") };
        return withSelection(
          model,
          selection,
          (read) => readExperimentList(model.db, wholeHours(read, selection.window), page),
          param(url, "generation", identifier)
        );
      },
    }),
  ];
}
