import {
  card,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import type { Selection } from "../../../../shared/contract";
import { windowTime } from "./answer-time";
import { useExperimentProofCounts } from "./proof-counts";

const count = new Intl.NumberFormat();
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);

export function ExperimentProofFacts({ selection }: { selection: Selection }) {
  const counts = useExperimentProofCounts(selection);
  if (counts.state === "loading")
    return (
      <p role="status" className="loading">
        Loading the proof counts…
      </p>
    );
  if (counts.state === "unread")
    return <p className={`text-sm ${textSecondaryOnSurface}`}>{counts.reason}</p>;
  if (counts.state === "failed")
    return (
      <p role="alert" className={`text-sm ${textSecondaryOnSurface}`}>
        {sentence(`The proof counts were not read: ${counts.error}`)}
      </p>
    );
  const facts = [...counts.delivered, ...counts.graded];
  return (
    <section
      aria-labelledby="experiment-proof-counts"
      className={`min-w-0 rounded-lg border ${card} p-4`}
      data-facts="experiment-proofs"
    >
      <h3 id="experiment-proof-counts" className="mb-3 text-sm font-semibold">
        Counts for {windowTime(counts.from)} to {windowTime(counts.through)} UTC
      </h3>
      <dl className="grid grid-cols-[repeat(auto-fit,minmax(14rem,1fr))] gap-4">
        {facts.map((fact) => (
          <div key={fact.id} className="min-w-0" data-fact={fact.id}>
            <dt className={`text-xs ${textMutedOnSurface}`}>{fact.label}</dt>
            <dd className="text-xl font-semibold tabular-nums">
              {fact.value === null ? "Unknown" : count.format(fact.value)}
            </dd>
            {fact.reason !== null && (
              <dd className={`text-xs ${textSecondaryOnSurface}`}>{sentence(fact.reason)}</dd>
            )}
            {fact.detail !== null && (
              <dd className={`text-xs ${textSecondaryOnSurface}`}>{fact.detail}</dd>
            )}
          </div>
        ))}
      </dl>
    </section>
  );
}
