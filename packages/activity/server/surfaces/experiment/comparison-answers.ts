import type { z } from "zod";
import type { experimentComparisonSchema } from "../../../shared/experiment-api";
import type { AnswerCache } from "../../answer-cache";
import { Keepable, KeptBody } from "../../http";
import type { ReadModel } from "../../model";
import { commitStamp } from "../../model/commit-stamp";
import type { ComparisonQuery } from "./v2";

type ExperimentComparison = z.output<typeof experimentComparisonSchema>;

/** The comparison's path, which the warm process asks too. */
export const comparisonPath = "/api/v2/activity/experiment-comparison";

/**
 * The request part of a comparison answer's key: each field that the route's query declaration
 * decodes, in its order, so a field added to the declaration joins the key; and the setting that
 * the item read takes beside the query (`ACTIVITY_EXPERIMENT_PROJECT`).
 */
export function comparisonRequest(query: ComparisonQuery): string {
  return JSON.stringify(
    [process.env.ACTIVITY_EXPERIMENT_PROJECT || null, Object.entries(query)],
    (_key, value: unknown) => (typeof value === "bigint" ? value.toString() : value)
  );
}

/**
 * The query string that asks for `query` again, for the warm process. The route takes only whole
 * milliseconds in its bounds, so each bound's ISO text decodes to the same window.
 */
export function comparisonSearch(query: ComparisonQuery): string {
  const time = (ms: number) => new Date(ms).toISOString();
  const search = new URLSearchParams({
    experiment: query.experiment,
    from: time(query.window.from),
    to: time(query.window.to),
    compare_from: time(query.compared.from),
    compare_to: time(query.compared.to),
  });
  if (query.compare_experiment !== null) search.set("compare_experiment", query.compare_experiment);
  if (query.change_at !== null) search.set("change_at", query.change_at);
  return search.toString();
}

/**
 * The comparison's answer through the service's shared answer cache.
 *
 * Served from the cache: the bytes kept for this request at the read model's current commit
 * stamp (`commitStamp`). A publication, a history part, a refusal or a visibility hold moves the
 * stamp, so no answer is served across a hold.
 *
 * Kept: a new 200 answer, as the exact bytes the route sends, when the stamp did not move while
 * it was computed. A refusal and an answer past the deadline are never kept. A request not served
 * from the cache is recorded for the warm process.
 */
export async function answerComparison(
  { model, answers }: { model: ReadModel; answers: AnswerCache },
  query: ComparisonQuery,
  compute: () => Promise<ExperimentComparison>
): Promise<ExperimentComparison | KeptBody | Keepable<ExperimentComparison>> {
  const stamp = commitStamp(model.db);
  if (stamp === null) return compute();
  const request = comparisonRequest(query);
  const kept = answers.get(request, stamp);
  if (kept !== undefined) return new KeptBody(kept.body);
  answers.want(request, `${comparisonPath}?${comparisonSearch(query)}`);
  const answer = await compute();
  return new Keepable(answer, (body) => {
    if (commitStamp(model.db) !== stamp) return;
    answers.keep(request, stamp, body, "[]");
  });
}
