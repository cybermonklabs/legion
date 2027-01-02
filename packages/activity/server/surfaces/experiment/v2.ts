import type { z } from "zod";
import { experimentLabelKey, projectKeySchema } from "../../../shared/contract";
import {
  experimentCollectionSchema,
  experimentComparisonSchema,
  experimentItemSchema,
} from "../../../shared/experiment-api";
import { experimentId, labelExperimentId } from "../../../shared/experiment-label";
import { nanosPerMs, utcNanos } from "../../../shared/experiment-window";
import type { AnswerCache } from "../../answer-cache";
import { quartersOf } from "../../compare/method";
import { type ItemNumbers, type ReadItem, readComparison } from "../../compare/read";
import { defineV2Route } from "../../http";
import type { ReadModel } from "../../model";
import { type ProblemCode, ProblemError } from "../../problem";
import type { StoreReader } from "../../sources/store";
import {
  type DecodedQuery,
  type ExactWindow,
  enumList,
  exactWindow,
  listPage,
  text,
} from "../../v2-query";
import { answerComparison, comparisonPath } from "./comparison-answers";
import { type ItemFacts, itemAnswer, itemNumbers, windowText } from "./v2-item";
import {
  type ItemSelection,
  proveItemTools,
  readCollectionFromExperimentReader,
  readItemFromExperimentReader,
  readPeriodItems,
} from "./v2-reader";
import type { ToolProof } from "./v2-tool-cuts";

type ExperimentComparison = z.output<typeof experimentComparisonSchema>;

const labelRule =
  "a label is experiment:<id>, and the ID matches the launcher's rule ^[a-z][a-z0-9-]{1,29}$";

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

/**
 * Why a comparison reads whole milliseconds: it cuts each selection into 4 periods and places the
 * change against their bounds, and a bound finer than a millisecond would not divide exactly.
 */
const wholeMsReason = "a comparison cuts each selection into 4 exact periods";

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
      `${JSON.stringify(id)} is not an experiment ID: it breaks the launcher's rule ^[a-z][a-z0-9-]{1,29}$`
    );
  return valid;
}

/**
 * A comparison's windows, in epoch nanoseconds: a period of `quartersOf` is an exact quarter of
 * the window, so its bounds can fall inside a millisecond. The time text a reader sends is parsed
 * once, by `utcNanos` in `exactWindow`; this converts a number the comparison derived.
 */
function windowOfMs(from: number, to: number): ExactWindow {
  const nanos = (ms: number) => {
    const whole = Math.floor(ms);
    return BigInt(whole) * nanosPerMs + BigInt(Math.round((ms - whole) * Number(nanosPerMs)));
  };
  return { fromNs: nanos(from), toNs: nanos(to), from: Math.floor(from), to: Math.floor(to) };
}

/**
 * The comparison's item reader: each selection's whole window and its 4 periods come from one
 * read of its sessions (`readPeriodItems`), and the answers are kept for this request alone, so
 * the 10 windows of a comparison read 2 session populations, not 10. A whole window also carries
 * the issue contributions that a verdict needs, which the item read takes in its own read. The
 * store checks each selection's saved tool time once, over its whole window, before the read
 * (`proveItemTools`), and that check serves the periods too; `proved` hears each check, for an
 * answer cache that must see what the store verified. The comparison asks for a whole window and
 * its periods together, so each period waits on its whole window's read, which is kept before the
 * check starts.
 */
export function comparisonReader(
  model: ReadModel,
  store: StoreReader,
  signal: AbortSignal,
  proved?: (proof: ToolProof | null) => void
): ReadItem {
  const answers = new Map<string, Promise<ItemNumbers>>();
  const key = (ref: string, from: number, to: number) => `${ref} ${from} ${to}`;
  const numbers = (facts: ItemFacts): ItemNumbers => {
    const answer = itemNumbers(facts);
    // While membership is not proved the item lists no tool class, so the comparison takes the
    // classes of the session rows it holds: each keeps its share measure, unknown with the reason.
    const classes =
      facts.notProved === undefined || "reason" in facts.read
        ? null
        : [...new Set(facts.read.sessions.flatMap(({ tools }) => tools.map((t) => t.class)))];
    return {
      ...answer,
      ...(classes !== null && {
        total: {
          ...answer.total,
          tools: classes
            .toSorted()
            .map((name) => ({ class: name, ms: null, work_ms: null, starts: null })),
          tools_work_unknown: answer.total.tools_unknown,
        },
      }),
      ...(facts.durationsNs === undefined ? {} : { durationsNs: facts.durationsNs }),
    };
  };
  return (ref, from, to) => {
    const kept = answers.get(key(ref, from, to));
    if (kept !== undefined) return kept;
    const periods = quartersOf(from, to);
    const read = (async () => {
      const { project, id } = comparedExperiment("experiment", ref);
      const selection: ItemSelection = {
        project,
        experiment: id,
        label: project === null ? null : `experiment:${id}`,
        window: windowOfMs(from, to),
      };
      const tools = await proveItemTools(model, store, selection, signal);
      proved?.(tools);
      return readPeriodItems(
        model,
        selection,
        periods.map(([a, b]) => windowOfMs(a, b)),
        tools
      );
    })();
    const whole = read.then(({ window }) => ({ ...numbers(window), issues: window.issues }));
    answers.set(key(ref, from, to), whole);
    for (const [k, [a, b]] of periods.entries()) {
      const period = read.then((facts) => {
        const answer = facts.periods[k];
        if (answer === undefined) throw new Error("A comparison period was not read.");
        return numbers(answer);
      });
      // The whole window's caller sees a failed read; a period no one asks for must not raise it
      // again as an unhandled rejection.
      period.catch(() => undefined);
      answers.set(key(ref, a, b), period);
    }
    return whole;
  };
}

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

export const comparisonQuery = {
  experiment: text({
    required: true,
    description: "The baseline: <KEY>/experiment:<id> for a project's label, or an ID.",
  }),
  window: exactWindow("", `in whole milliseconds, because ${wholeMsReason}`),
  compare_experiment: text({
    description: "The compared experiment, in the same form; the baseline's when absent.",
  }),
  compared: exactWindow("compare_", `in whole milliseconds, because ${wholeMsReason}`),
  change_at: text({
    description: `An RFC 3339 time in whole milliseconds, because ${wholeMsReason}: the baseline ends at or before it, the compared starts at or after it.`,
  }),
};
export type ComparisonQuery = DecodedQuery<typeof comparisonQuery>;

/**
 * The v2 experiment routes. Each item route and the comparison read the store before the read
 * model: the store must verify the saved tool time a read shows (`proveItemTools`), so they read
 * on the store's lane (`readsStore`). Their read of the read model then holds the worker's event
 * loop, for seconds at the real size, so each takes a store-lane worker alone (`holdsWorker`).
 * With `answers`, the comparison serves and keeps whole answers (`answerComparison`).
 */
export function routes({
  model,
  store,
  answers,
}: {
  model: ReadModel;
  store: StoreReader;
  answers?: AnswerCache;
}) {
  return [
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments",
      summary:
        "List the project's confirmed experiment labels, most sessions in the window [from, to) first, with each label's session count, which is 0 for a label with no session there. total is null, with total_unknown, while the list may be incomplete. While the store does not show its membership records complete (membership_not_proved), each count is null and the list is ordered by label.",
      query: { window: exactWindow(), page: listPage() },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", ...modelCodes],
      schema: experimentCollectionSchema,
      handle({ params, query }) {
        const key = projectKey(params.key);
        const { limit, offset } = query.page;
        // A list holds fewer than 2^53 items, so each offset past that reads the same empty page.
        const skipped = Number(offset < Number.MAX_SAFE_INTEGER ? offset : Number.MAX_SAFE_INTEGER);
        const { window, ...list } = readCollectionFromExperimentReader(model, key, query.window, {
          limit,
          offset: skipped,
        });
        return { ...list, offset, window: windowText(window) };
      },
    }),
    defineV2Route({
      path: "/api/v2/projects/{key}/activity/experiments/{label}",
      summary:
        "Read one experiment label of the project over the window [from, to): its sessions, agent time by role, model cost, tool time, the grader's proof counts from the record, merged pull requests, grades and record.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["INVALID_PROJECT", "PROJECT_NOT_FOUND", "NOT_FOUND", ...modelCodes],
      schema: experimentItemSchema,
      readsStore: true,
      holdsWorker: true,
      async handle({ params, query, signal }) {
        const project = projectKey(params.key);
        const experiment = experimentOfLabel(params.label);
        const selection = { project, experiment, label: params.label, window: query.window };
        const tools = await proveItemTools(model, store, selection, signal);
        return itemAnswer(readItemFromExperimentReader(model, selection, tools), query.include);
      },
    }),
    defineV2Route({
      path: "/api/v2/activity/experiments/{id}",
      summary:
        "Read one experiment by its ID over the window [from, to), with the same answer as a project's label.",
      query: { window: exactWindow(), include: enumList(["sessions"]) },
      problems: ["NOT_FOUND", ...modelCodes],
      schema: experimentItemSchema,
      readsStore: true,
      holdsWorker: true,
      async handle({ params, query, signal }) {
        const selection = {
          project: null,
          experiment: experimentOfId(params.id),
          label: null,
          window: query.window,
        };
        const tools = await proveItemTools(model, store, selection, signal);
        return itemAnswer(readItemFromExperimentReader(model, selection, tools), query.include);
      },
    }),
    defineV2Route({
      path: comparisonPath,
      summary:
        "Compare two selections of experiments and windows, before and after a change or side by side.",
      query: comparisonQuery,
      // The comparison reads no project path key: a malformed experiment value is INVALID_QUERY.
      problems: ["PROJECT_NOT_FOUND", "NOT_FOUND", ...modelCodes],
      schema: experimentComparisonSchema,
      readsStore: true,
      holdsWorker: true,
      async handle({ query, signal }) {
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
        let changeAtMs: number | null = null;
        if (query.change_at !== null) {
          // The one shared parser, so a bad time is refused in Dispatch's words.
          const changeAt = utcNanos(query.change_at);
          if (typeof changeAt === "string")
            throw new ProblemError("INVALID_QUERY", changeAt, { members: { key: "change_at" } });
          if (changeAt % nanosPerMs !== 0n)
            throw new ProblemError(
              "INVALID_QUERY",
              `change_at must name a whole millisecond: ${wholeMsReason}`,
              { members: { key: "change_at" } }
            );
          changeAtMs = Number(changeAt / nanosPerMs);
          if (baseline.project !== compared.project || baseline.id !== compared.id)
            throw new ProblemError(
              "INVALID_QUERY",
              "change_at compares one experiment before and after its change: compare_experiment must be the baseline's experiment"
            );
        }
        const whole = (window: ExactWindow, keys: string) => {
          if (window.fromNs % nanosPerMs !== 0n || window.toNs % nanosPerMs !== 0n)
            throw new ProblemError(
              "INVALID_QUERY",
              `${keys} must name whole milliseconds: ${wholeMsReason}`
            );
        };
        whole(query.window, "from and to");
        whole(query.compared, "compare_from and compare_to");
        const value = (experiment: { project: string | null; id: string }) =>
          experiment.project === null
            ? experiment.id
            : experimentLabelKey(experiment.project, `experiment:${experiment.id}`);
        const compute = async (proved?: (proof: ToolProof | null) => void) => {
          try {
            // The comparison gives a minimum only for the measures the design names, and the
            // answer schema reads the map as it comes; the route's own schema check is the one
            // that holds.
            const answer = (await readComparison(comparisonReader(model, store, signal, proved), {
              baseline: { ref: value(baseline), from: query.window.from, to: query.window.to },
              compared: {
                ref: value(compared),
                from: query.compared.from,
                to: query.compared.to,
              },
              changeAt: changeAtMs,
            })) as unknown;
            return answer as ExperimentComparison;
          } catch (error) {
            // The one check of the request's own rules lives in the comparison (`checkRequest`),
            // so its words are the refusal.
            if (error instanceof RangeError) throw new ProblemError("INVALID_QUERY", error.message);
            throw error;
          }
        };
        return answers === undefined
          ? compute()
          : answerComparison({ model, store, answers }, query, signal, compute);
      },
    }),
  ];
}
