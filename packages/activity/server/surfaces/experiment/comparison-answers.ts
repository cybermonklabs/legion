import type { z } from "zod";
import type { experimentComparisonSchema } from "../../../shared/experiment-api";
import type { AnswerCache } from "../../answer-cache";
import { Keepable, KeptBody } from "../../http";
import type { ReadModel } from "../../model";
import { commitStamp } from "../../model/commit-stamp";
import type { StoreReader } from "../../sources/store";
import { type SavedToolCuts, verifySavedToolCuts } from "./storage";
import type { ComparisonQuery } from "./v2";
import type { ToolProof } from "./v2-tool-cuts";

type ExperimentComparison = z.output<typeof experimentComparisonSchema>;

/** The comparison's path, which the warm process asks too. */
export const comparisonPath = "/api/v2/activity/experiment-comparison";

/**
 * One selection's store check as a kept answer holds it: null where the window had no saved tool
 * time to check, else the saved cuts the check read and the hosts the store verified, sorted.
 */
type KeptProof = { cuts: SavedToolCuts | null; verified: string[] | null } | null;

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

// The store refused or could not answer the check: the answer shows tool time and cost unknown
// for a reason of that moment, which a later request must not be served.
const checkFailed = (proof: ToolProof | null) =>
  proof !== null && proof.cuts !== null && proof.verified === null;

/**
 * Asks the store again about each selection's kept cuts (`verifySavedToolCuts`), the privacy
 * fence that decides which saved tool time an answer may show: "same" when it verifies the hosts
 * it verified for the kept answer, "changed" when it verifies others, "failed" when it cannot
 * answer.
 */
async function recheckFence(
  store: StoreReader,
  proofs: readonly KeptProof[],
  signal: AbortSignal
): Promise<"same" | "changed" | "failed"> {
  const checks = await Promise.all(
    proofs.map(async (proof) => {
      if (proof === null || proof.cuts === null) return "same";
      const verified = await verifySavedToolCuts(store, proof.cuts, signal);
      if (verified === null) return "failed";
      const kept = proof.verified ?? [];
      return verified.size === kept.length && kept.every((host) => verified.has(host))
        ? "same"
        : "changed";
    })
  );
  return checks.includes("changed") ? "changed" : checks.includes("failed") ? "failed" : "same";
}

/**
 * The comparison's answer through the service's shared answer cache.
 *
 * Served from the cache: the bytes kept for this request at the read model's current commit
 * stamp (`commitStamp`), once the store verifies the same hosts for each selection's kept cuts
 * and the stamp has not moved during that check. A publication, a history part, a refusal or a
 * visibility hold moves the stamp, so no answer is served across a hold. When the store verifies
 * other hosts, the fence changed and every kept answer is dropped.
 *
 * Kept: a new 200 answer, as the exact bytes the route sends, when the stamp did not move while
 * it was computed and each selection's store check either succeeded or had no saved tool time to
 * check. A refusal, an answer past the deadline and an answer whose store check failed are never
 * kept. A request not served from the cache is recorded for the warm process.
 */
export async function answerComparison(
  { model, store, answers }: { model: ReadModel; store: StoreReader; answers: AnswerCache },
  query: ComparisonQuery,
  signal: AbortSignal,
  compute: (proved: (proof: ToolProof | null) => void) => Promise<ExperimentComparison>
): Promise<ExperimentComparison | KeptBody | Keepable<ExperimentComparison>> {
  const stamp = commitStamp(model.db);
  if (stamp === null) return compute(() => undefined);
  const request = comparisonRequest(query);
  const kept = answers.get(request, stamp);
  if (kept !== undefined) {
    const fence = await recheckFence(store, JSON.parse(kept.proof) as KeptProof[], signal);
    if (fence === "same" && commitStamp(model.db) === stamp) return new KeptBody(kept.body);
    if (fence === "changed") answers.drop();
  }
  answers.want(request, `${comparisonPath}?${comparisonSearch(query)}`);
  const proofs: (ToolProof | null)[] = [];
  const answer = await compute((proof) => proofs.push(proof));
  return new Keepable(answer, (body) => {
    if (proofs.some(checkFailed) || commitStamp(model.db) !== stamp) return;
    const keptProofs: KeptProof[] = proofs.map((proof) =>
      proof === null
        ? null
        : {
            cuts: proof.cuts,
            verified: proof.verified === null ? null : [...proof.verified].sort(),
          }
    );
    answers.keep(request, stamp, body, JSON.stringify(keptProofs));
  });
}
