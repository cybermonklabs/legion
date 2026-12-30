import type { Database } from "bun:sqlite";
import { type Bindings, experimentScopeSql } from "../../selection";
import type { StoreReader } from "../../sources/store";
import { readSavedToolCuts, type SavedToolCuts, verifySavedToolCuts } from "./storage";
import type { ExperimentRead } from "./window";

/**
 * What the store verified of a selection's saved tool time before a read (#16939): the generation
 * and the saved cuts that the check read, and the hosts whose saved observations the store still
 * answers, or null where the check itself failed. A privacy fence in the store removes rows that
 * the read model saved, so no route may show saved tool time or the cost derived from it that this
 * check did not verify.
 */
export interface ToolProof {
  generation: string;
  cuts: SavedToolCuts | null;
  verified: ReadonlySet<string> | null;
}

/** The saved tool cuts of each host that the read's selection holds in its window. */
export function savedToolCuts(db: Database, read: ExperimentRead): SavedToolCuts | null {
  const { scope, generation } = read.receipt;
  if (scope.kind !== "experiments" && scope.kind !== "label") return null;
  // Without `launched`, the rows hold every host the reader's own population can hold.
  const { members, bindings } = experimentScopeSql(db, generation, scope, read.from, read.to);
  const hosts = db
    .query<{ host: string }, Bindings>(
      `WITH ${members} SELECT DISTINCT host FROM scoped_experiment_members ORDER BY host`
    )
    .all(bindings)
    .map(({ host }) => host);
  return readSavedToolCuts(db, hosts, read.from, read.to);
}

/** Asks the store about `cuts` (`verifySavedToolCuts`). */
export async function proveSavedTools(
  store: StoreReader,
  generation: string,
  cuts: SavedToolCuts | null,
  signal: AbortSignal
): Promise<ToolProof> {
  return { generation, cuts, verified: await verifySavedToolCuts(store, cuts, signal) };
}

/**
 * The hosts of `read` whose saved tool time `proof` verified, as `readExperiment` takes them: a
 * host whose every saved observation in the read is one the store verified for it, in the proof's
 * generation and tool cut. A read of a window inside the proof's, such as a comparison's period,
 * reuses the proof. With no proof, or a read of another generation or cut, nothing is verified
 * (null), so the read shows its tool time and cost as unknown with the check's reason.
 */
export function verifiedToolsOf(
  db: Database,
  read: ExperimentRead,
  proof: ToolProof | null
): ReadonlySet<string> | null {
  if (proof === null || proof.verified === null || proof.cuts === null) return null;
  if (read.receipt.generation !== proof.generation) return null;
  const own = savedToolCuts(db, read);
  if (
    own === null ||
    own.generation !== proof.cuts.generation ||
    own.toolCut !== proof.cuts.toolCut
  )
    return null;
  const proved = new Map(
    proof.cuts.hosts.map(({ host, observations }) => [host, new Set(observations)])
  );
  const { verified } = proof;
  return new Set(
    own.hosts
      .filter(
        ({ host, observations }) =>
          verified.has(host) &&
          observations.every((observed) => observed !== null && proved.get(host)?.has(observed))
      )
      .map(({ host }) => host)
  );
}
