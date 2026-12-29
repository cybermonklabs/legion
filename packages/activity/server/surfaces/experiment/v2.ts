import type { z } from "zod";
import { projectKeySchema } from "../../../shared/contract";
import {
  experimentCollectionSchema,
  experimentComparisonSchema,
  experimentItemSchema,
} from "../../../shared/experiment-api";
import { experimentId, labelExperimentId } from "../../../shared/experiment-label";
import { utcNanos } from "../../../shared/experiment-window";
import { defineV2Route } from "../../http";
import type { ReadModel } from "../../model";
import { type ProblemCode, ProblemError } from "../../problem";
import { enumList, exactWindow, listPage, text } from "../../v2-query";
import { itemAnswer, windowText } from "./v2-item";
import {
  type ListGaps,
  readCollectionFromExperimentReader,
  readItemFromExperimentReader,
  requireProjects,
} from "./v2-reader";

/*
 * The prototype's experiment routes under `/api/v2`, as the API design's section "The experiment
 * routes: the agreed contract" gives them (dispatch://INFRA-9398, artifact activity-api-design-md).
 * Dispatch serves the two label routes with the same paths and answers, and T5b's parity driver
 * compares the two servers member by member.
 */

const labelRule =
  "a label is experiment:<id>, and the ID matches LINUX-3995's rule ^[a-z][a-z0-9-]{1,29}$";

/**
 * The refusals of every route that reads the read model: while its first data set builds, and after
 * a refresh failed (review 1, N1). Each route lists them, so the runner passes them on with their
 * own code and Retry-After instead of INTERNAL. STALE_GENERATION is not listed: these routes take
 * no generation (API design v80: "A chooser page has no generation pin"), so none can answer it.
 */
const modelCodes = [
  "MODEL_BUILDING",
  "MODEL_UNAVAILABLE",
] as const satisfies readonly ProblemCode[];

/** The `{key}` of a project route, or 400 `INVALID_PROJECT`. */
function projectKey(key: string): string {
  if (!projectKeySchema.safeParse(key).success)
    throw new ProblemError(
      "INVALID_PROJECT",
      `${JSON.stringify(key)} is not a project key: a key is upper-case letters and digits, such as ACME`
    );
  return key;
}

/** The experiment ID of a route's label, or 400 `INVALID_QUERY` naming the rule. */
export function experimentOfLabel(label: string): string {
  const id = labelExperimentId(label);
  if (id === null)
    throw new ProblemError("INVALID_QUERY", `${JSON.stringify(label)}: ${labelRule}`);
  return id;
}

/** The experiment ID of the top-level item, or 400 `INVALID_QUERY` naming the rule. */
function experimentOfId(id: string): string {
  const valid = experimentId(id);
  if (valid === null)
    throw new ProblemError(
      "INVALID_QUERY",
      `${JSON.stringify(id)} is not an experiment ID: it matches LINUX-3995's rule ^[a-z][a-z0-9-]{1,29}$`
    );
  return valid;
}

type TotalUnknown = NonNullable<z.input<typeof experimentCollectionSchema>["total_unknown"]>;

/**
 * The collection's `total`: the count of confirmed experiments, or null with why the list may be
 * incomplete. A gap never reads as 0, which R8 forbids (API design v80, "The collection's answer").
 * A window outside the read model comes first, since nothing of it was read; then a refused
 * membership read, since it hides candidates as well as confirmed experiments.
 */
export function listTotal(
  confirmed: number,
  { windowNotCovered, membershipRefused, unverifiedCandidates }: ListGaps
): { total: number; total_unknown: null } | { total: null; total_unknown: TotalUnknown } {
  if (windowNotCovered !== null)
    return {
      total: null,
      total_unknown: { reason: "window_not_covered", detail: windowNotCovered },
    };
  if (membershipRefused !== null)
    return {
      total: null,
      total_unknown: { reason: "membership_refused", detail: membershipRefused },
    };
  if (unverifiedCandidates.length > 0)
    return {
      total: null,
      total_unknown: {
        reason: "unverified_candidate",
        detail: `${unverifiedCandidates.join(", ")} ${unverifiedCandidates.length === 1 ? "is" : "are"} linked to the project and not verified.`,
      },
    };
  return { total: confirmed, total_unknown: null };
}

const comparisonUnavailable =
  "the comparison module (T3's server/compare/) is not merged into this server yet";

/** An experiment of the comparison: `<KEY>/experiment:<id>` for a project's label, or the ID. */
function comparedExperiment(key: string, value: string) {
  const slash = value.indexOf("/");
  if (slash === -1) {
    if (experimentId(value) === null)
      throw new ProblemError(
        "INVALID_QUERY",
        `${key} is <KEY>/experiment:<id> for a project's label, or an experiment ID; ${labelRule}`
      );
    return { project: null, id: value };
  }
  const project = value.slice(0, slash);
  const id = labelExperimentId(value.slice(slash + 1));
  if (!projectKeySchema.safeParse(project).success || id === null)
    throw new ProblemError(
      "INVALID_QUERY",
      `${key} is <KEY>/experiment:<id> for a project's label, or an experiment ID; ${labelRule}`
    );
  return { project, id };
}

export function routes({ model }: { model: ReadModel }) {
  return [
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments",
      summary:
        "List the project's confirmed experiment labels with sessions in the window [from, to), most sessions first, with each label's session count. total is null, with total_unknown, while the list may be incomplete.",
      query: { window: exactWindow(), page: listPage() },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", ...modelCodes],
      schema: experimentCollectionSchema,
      handle({ params, query }) {
        const key = projectKey(params.key);
        requireProjects(model, [key]);
        const { confirmed, gaps, window, ...list } = readCollectionFromExperimentReader(
          model,
          key,
          query.window,
          query.page
        );
        return { ...list, ...listTotal(confirmed, gaps), window: windowText(window) };
      },
    }),
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments/{label}",
      summary:
        "Read one experiment label of the project over the window [from, to): its sessions, agent time by role, model cost, tool time, delivered proofs, grades and record.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", "NOT_FOUND", ...modelCodes],
      schema: experimentItemSchema,
      handle({ params, query }) {
        const project = projectKey(params.key);
        const experiment = experimentOfLabel(params.label);
        requireProjects(model, [project]);
        const facts = readItemFromExperimentReader(model, {
          project,
          experiment,
          label: params.label,
          window: query.window,
        });
        return itemAnswer(facts, query.include);
      },
    }),
    defineV2Route({
      path: "/api/v2/activity/experiments/{id}",
      summary:
        "Read one experiment by its LINUX-3995 ID over the window [from, to), with the same answer as a project's label.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["NOT_FOUND", ...modelCodes],
      schema: experimentItemSchema,
      handle({ params, query }) {
        const facts = readItemFromExperimentReader(model, {
          project: null,
          experiment: experimentOfId(params.id),
          label: null,
          window: query.window,
        });
        return itemAnswer(facts, query.include);
      },
    }),
    defineV2Route({
      path: "/api/v2/activity/experiment-comparison",
      summary:
        "Compare two selections of experiments and windows, before and after a change or side by side (T3's method).",
      query: {
        experiment: text({
          required: true,
          description: "The baseline: <KEY>/experiment:<id> for a project's label, or an ID.",
        }),
        window: exactWindow(),
        compare_experiment: text({
          description: "The compared experiment, in the same form; the baseline's when absent.",
        }),
        compared: exactWindow("compare_"),
        change_at: text({
          description:
            "An RFC 3339 time: the baseline ends at or before it, the compared starts at or after it.",
        }),
      },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", "NOT_FOUND", ...modelCodes],
      schema: experimentComparisonSchema,
      handle({ query }) {
        const baseline = comparedExperiment("experiment", query.experiment);
        const compared =
          query.compare_experiment === null
            ? baseline
            : comparedExperiment("compare_experiment", query.compare_experiment);
        if (query.compared.toNs - query.compared.fromNs !== query.window.toNs - query.window.fromNs)
          throw new ProblemError(
            "INVALID_QUERY",
            "the two selections have different lengths: compare_to - compare_from must equal to - from"
          );
        if (query.change_at !== null) {
          // The one shared parser, so a bad time is refused in Dispatch's words.
          const changeAt = utcNanos(query.change_at);
          if (typeof changeAt === "string")
            throw new ProblemError("INVALID_QUERY", changeAt, { members: { key: "change_at" } });
          if (baseline.project !== compared.project || baseline.id !== compared.id)
            throw new ProblemError(
              "INVALID_QUERY",
              "change_at compares one experiment before and after its change: compare_experiment must be the baseline's experiment"
            );
        }
        requireProjects(
          model,
          [baseline.project, compared.project].flatMap((project) => project ?? [])
        );
        throw new ProblemError("UNAVAILABLE", comparisonUnavailable);
      },
    }),
  ];
}
