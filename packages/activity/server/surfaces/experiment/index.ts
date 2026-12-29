import { parseExperimentWindow } from "../../../shared/experiment-window";
import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations, gradesRefresh } from "./grades";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import { experimentMessageMigrations, experimentMessageRefresh } from "./message-presence";
import { type ExperimentConfiguration, readExperiment, readExperimentList } from "./read";
import { refresh as costAndToolsRefresh, migrations as storageMigrations } from "./storage";
import { routes as v2Routes } from "./v2";
import { withExperimentSelection } from "./window";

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

/** Tool time, model cost, message presence and project-scoped merge and grade facts. */
export function refresh(store: StoreReader) {
  const { project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    experimentMessageRefresh(store),
    ...(project === undefined
      ? []
      : [mergeFactsRefresh(store, project), gradesRefresh(store, project)]),
  ];
}

export function routes({ model }: SurfaceDependencies) {
  const settings = configuration();
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      fixedWindow: parseExperimentWindow,
      summary:
        "Read the selected experiments' delivered proofs, other merges, CI grades, agent time and model cost. The window includes its start and excludes its end, and spans at most 168 hours.",
      handle({ selection }) {
        return withExperimentSelection(model, selection, (read) =>
          readExperiment(model.db, read, settings)
        );
      },
    }),
    defineRoute({
      path: "/api/experiment/list",
      schema: experimentListSchema,
      experiments: true,
      fixedWindow: parseExperimentWindow,
      summary:
        "Read one page of the experiments with sessions in the selected window, most sessions first, then by ID, with the exact number of such experiments. The window includes its start and excludes its end, and spans at most 168 hours.",
      parameters: [
        {
          name: "limit",
          description: "The most experiments to return, from 1 to 200; 50 by default.",
        },
        { name: "offset", description: "The experiments to skip first, 0 or more; 0 by default." },
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ selection, url }) {
        const page = { limit: pageNumber(url, "limit"), offset: pageNumber(url, "offset") };
        return withExperimentSelection(
          model,
          selection,
          (read) => readExperimentList(model.db, read, page),
          param(url, "generation", identifier)
        );
      },
    }),
    ...v2Routes({ model }),
  ] as const;
}
