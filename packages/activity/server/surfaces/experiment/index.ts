import { parseExperimentWindow } from "../../../shared/experiment-window";
import { defineRoute, HttpError } from "../../http";
import { type Bindings, experimentScopeSql, staleGeneration } from "../../selection";
import { createMlflowReaders } from "../../sources/mlflow";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentListSchema, experimentSchema } from "./contract";
import { gradeMigrations, gradesRefresh } from "./grades";
import { mergeFactsMigrations, mergeFactsRefresh } from "./merge-facts";
import { experimentMessageMigrations, experimentMessageRefresh } from "./message-presence";
import { type ExperimentConfiguration, readExperiment, readExperimentList } from "./read";
import { recordMigrations, recordRefresh } from "./record";
import {
  refresh as costAndToolsRefresh,
  readSavedToolCuts,
  migrations as storageMigrations,
  verifySavedToolCuts,
} from "./storage";
import { type ExperimentRead, withExperimentSelection } from "./window";

export const migrations = [
  ...storageMigrations,
  ...gradeMigrations,
  ...mergeFactsMigrations,
  ...experimentMessageMigrations,
  ...recordMigrations,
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
 * Tool time, model cost, message presence, project-scoped merge and grade facts, and the record
 * each experiment keeps of itself.
 */
export function refresh(store: StoreReader) {
  const { project } = configuration();
  return [
    ...costAndToolsRefresh(store),
    experimentMessageRefresh(store),
    recordRefresh(createMlflowReaders()),
    ...(project === undefined
      ? []
      : [mergeFactsRefresh(store, project), gradesRefresh(store, project)]),
  ];
}

export function routes({ model, store }: Pick<SurfaceDependencies, "model" | "store">) {
  const settings = configuration();
  const { db } = model;
  const savedCuts = ({ receipt, from, to }: ExperimentRead) => {
    if (receipt.scope.kind !== "experiments")
      throw new HttpError(400, "experiment_scope", "Select one or more experiments.");
    const { members, bindings } = experimentScopeSql(
      db,
      receipt.generation,
      receipt.scope,
      from,
      to
    );
    const hosts = db
      .query<{ host: string }, Bindings>(
        `WITH ${members} SELECT DISTINCT host FROM scoped_experiment_members ORDER BY host`
      )
      .all(bindings)
      .map(({ host }) => host);
    return readSavedToolCuts(db, hosts, from, to);
  };
  return [
    defineRoute({
      path: "/api/experiment",
      schema: experimentSchema,
      experiments: true,
      fixedWindow: parseExperimentWindow,
      readsStore: true,
      summary:
        "Read the selected experiments' delivered proofs, other merges, CI grades, agent time, model cost and the record each experiment keeps of itself in MLflow. The window includes its start and excludes its end, and spans at most 168 hours.",
      async handle({ selection, signal }) {
        const { generation, cuts } = withExperimentSelection(model, selection, (read) => ({
          generation: read.receipt.generation,
          cuts: savedCuts(read),
        }));
        const verified = await verifySavedToolCuts(store, cuts, signal);
        return withExperimentSelection(model, selection, (read) => {
          if (read.receipt.generation !== generation) throw staleGeneration();
          const sameCut = JSON.stringify(savedCuts(read)) === JSON.stringify(cuts);
          return readExperiment(db, read, settings, sameCut ? verified : null);
        });
      },
    }),
    defineRoute({
      path: "/api/experiment/list",
      schema: experimentListSchema,
      experiments: true,
      fixedWindow: parseExperimentWindow,
      // Experiment IDs, labels and session counts: no issue, session or project row.
      projectRows: false,
      summary:
        "Read one page of the confirmed experiments with sessions in the selected window, most sessions first, then by ID. The total is unknown if membership is incomplete. The window includes its start and excludes its end, and spans at most 168 hours.",
      parameters: [
        {
          name: "limit",
          description: "The most experiments to return, from 1 to 200; 50 by default.",
        },
        { name: "offset", description: "The experiments to skip first, 0 or more; 0 by default." },
      ],
      handle({ selection, url }) {
        const page = { limit: pageNumber(url, "limit"), offset: pageNumber(url, "offset") };
        return withExperimentSelection(model, selection, (read) =>
          readExperimentList(model.db, read, page)
        );
      },
    }),
  ];
}
