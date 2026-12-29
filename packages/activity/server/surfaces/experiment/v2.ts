import { projectKeySchema } from "../../../shared/contract";
import {
  experimentCollectionSchema,
  experimentComparisonSchema,
  experimentItemSchema,
} from "../../../shared/experiment-api";
import { experimentId, labelExperimentId } from "../../../shared/experiment-label";
import { formatExperimentTime } from "../../../shared/experiment-window";
import { defineV2Route } from "../../http";
import type { ReadModel } from "../../model";
import { ProblemError } from "../../problem";
import {
  type ExactWindow,
  enumList,
  exactWindow,
  hourInWindow,
  listPage,
  text,
} from "../../v2-query";
import { readExperimentList } from "./read";
import { withExperimentSelection } from "./window";

/*
 * The prototype's experiment routes under `/api/v2`, as the API design's section "The experiment
 * routes: the agreed contract" gives them (dispatch://INFRA-9398, artifact activity-api-design-md).
 * Dispatch serves the two label routes with the same paths and answers, and T5b's parity driver
 * compares the two servers member by member.
 */

const labelRule =
  "a label is experiment:<id>, and the ID matches LINUX-3995's rule ^[a-z][a-z0-9-]{1,29}$";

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

function existingProject(model: ReadModel, key: string) {
  const known = model.db
    .query<{ found: 1 }, [string]>("SELECT 1 AS found FROM issues WHERE project = ?1 LIMIT 1")
    .get(key);
  if (known === null) throw new ProblemError("PROJECT_NOT_FOUND", `No project has the key ${key}.`);
}

const windowText = (window: ExactWindow) => ({
  from: formatExperimentTime(window.fromNs),
  to: formatExperimentTime(window.toNs),
});

/**
 * A dollar amount as the routes send it: rounded to 6 decimal places, half away from zero (API
 * design, "The item's answer"). The amount is read in decimal, so a binary fraction just under a
 * half, such as 0.0000005 stored as 4.99…e-7, still rounds up as its decimal text says.
 */
export function sentUsd(usd: number): number {
  const sign = usd < 0 ? -1 : 1;
  const [digits = "0", exponent = "0"] = Math.abs(usd).toExponential(15).split("e");
  const [whole = "0", fraction = ""] = digits.split(".");
  const shift = Number(exponent) + 6;
  const mantissa = BigInt(whole + fraction);
  const places = fraction.length - shift;
  const micros =
    places <= 0
      ? mantissa * 10n ** BigInt(-places)
      : (mantissa + 5n * 10n ** BigInt(places - 1)) / 10n ** BigInt(places);
  return (sign * Number(micros)) / 1e6;
}

/**
 * How many of a session's published hour rows intersect the exact window (API design: "`hours`
 * counts published session-hour rows that intersect the exact admitted window"), or null when the
 * session has no publication. Each row starts at a UTC hour, in epoch milliseconds.
 */
export function publishedHours(rows: readonly number[] | null, window: ExactWindow): number | null {
  return rows === null ? null : new Set(rows.filter((hour) => hourInWindow(hour, window))).size;
}

/** A number the route sends, or null and why. */
export type Known = { value: number; reason: null } | { value: null; reason: string };

/**
 * Work and cost per delivered proof, from the numbers the answer sends: `total.parts.work` and the
 * sent `cost.usd` (API design, `per_proof`). An unknown or zero proof count names its reason
 * before an unknown total does. The cost is divided in whole micro-dollars, since a binary
 * quotient such as 0.123457 / 2 can fall just under the half that rounds up.
 */
export function perProof(work: Known, usd: Known, proofs: Known) {
  const per = (total: Known, quotient: (value: number, by: number) => number): Known => {
    if (proofs.value === null) return { value: null, reason: proofs.reason };
    if (proofs.value === 0) return { value: null, reason: "no delivered proof in the window" };
    return total.value === null
      ? total
      : { value: quotient(total.value, proofs.value), reason: null };
  };
  const workMs = per(work, (ms, by) => Math.floor(ms / by));
  const cost = per(usd, (dollars, by) => {
    const divisor = BigInt(by);
    const micros = BigInt(Math.round(dollars * 1e6));
    return Number((2n * micros + divisor) / (2n * divisor)) / 1e6;
  });
  return {
    work_ms: workMs.value,
    work_ms_reason: workMs.reason,
    usd: cost.value,
    usd_reason: cost.reason,
    proofs: proofs.value,
  };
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

const rfc3339Instant = /^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})$/;

export function routes({ model }: { model: ReadModel }) {
  return [
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments",
      summary:
        "List the project's experiment labels with sessions in the window [from, to), most sessions first, with each label's session count.",
      query: { window: exactWindow(), page: listPage() },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND"],
      schema: experimentCollectionSchema,
      handle({ params, query }) {
        const key = projectKey(params.key);
        existingProject(model, key);
        const list = readCollectionFromExperimentReader(model, key, query.window, query.page);
        return { ...list, window: windowText(query.window) };
      },
    }),
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments/{label}",
      summary:
        "Read one experiment label of the project over the window [from, to): its sessions, agent time by role, model cost, tool time, delivered proofs, grades and record.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", "NOT_FOUND"],
      schema: experimentItemSchema,
      handle({ params }) {
        const key = projectKey(params.key);
        experimentOfLabel(params.label);
        existingProject(model, key);
        throw new ProblemError("UNAVAILABLE", itemUnavailable);
      },
    }),
    defineV2Route({
      path: "/api/v2/activity/experiments/{id}",
      summary:
        "Read one experiment by its LINUX-3995 ID over the window [from, to), with the same answer as a project's label.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["NOT_FOUND"],
      schema: experimentItemSchema,
      handle({ params }) {
        experimentOfId(params.id);
        throw new ProblemError("UNAVAILABLE", itemUnavailable);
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
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", "NOT_FOUND"],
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
          if (!rfc3339Instant.test(query.change_at) || Number.isNaN(Date.parse(query.change_at)))
            throw new ProblemError(
              "INVALID_QUERY",
              "change_at must be an RFC 3339 time with an offset (Z or ±hh:mm), such as 2026-12-26T19:30:00Z"
            );
          if (baseline.project !== compared.project || baseline.id !== compared.id)
            throw new ProblemError(
              "INVALID_QUERY",
              "change_at compares one experiment before and after its change: compare_experiment must be the baseline's experiment"
            );
        }
        for (const { project } of [baseline, compared])
          if (project !== null) existingProject(model, project);
        throw new ProblemError("UNAVAILABLE", comparisonUnavailable);
      },
    }),
  ];
}

const itemUnavailable =
  "the experiment item's answer waits for the experiment reader's session hours, which this server does not read yet";

/**
 * The project's labels from the experiment reader (`readExperimentList`), as collection items. The
 * reader lists experiments by ID; each becomes the label `experiment:<id>`.
 */
function readCollectionFromExperimentReader(
  model: ReadModel,
  project: string,
  window: ExactWindow,
  page: { limit: number; offset: number }
) {
  const list = withExperimentSelection(
    model,
    { scope: { kind: "project", project }, window: windowText(window) },
    (read) => readExperimentList(model.db, read, page)
  );
  return {
    items: list.items.map(({ id, sessions, sessionsReason }) => {
      const label = `experiment:${id}`;
      return {
        label,
        experiment: labelExperimentId(label),
        sessions,
        sessions_unknown: sessionsReason,
      };
    }),
    total: list.total,
    limit: list.limit,
    offset: list.offset,
  };
}
