import type { Database } from "bun:sqlite";
import type { HostCoverageError, HostCoverageRange, HostCoverageStatus } from "../sources/store";
import type { SurfacePreparation } from "./surface-steps";

type Kind = "core" | "foreground" | "history";
type Preparation = Pick<SurfacePreparation, "generation" | "observedAt">;

type Refusal = HostCoverageRange & { host: string; status: HostCoverageStatus };

export function experimentRefusals(db: Database, saved: Preparation | null) {
  if (
    saved?.generation == null ||
    saved.observedAt == null ||
    !db.query("SELECT 1 FROM sqlite_schema WHERE name = 'experiment_read_refusals'").get()
  )
    return new Map<Kind, Refusal[]>();
  return new Map(
    db
      .query<{ kind: Kind; refusals: string }, [string, number]>(
        `SELECT kind, refusals FROM experiment_read_refusals
         WHERE generation_id = ? AND observed_at = ?`
      )
      .all(saved.generation, saved.observedAt)
      .map(({ kind, refusals }) => [kind, JSON.parse(refusals) as Refusal[]] as const)
  );
}

function saveRefusals(db: Database, kind: Kind, saved: Preparation, refusals: Refusal[]) {
  db.run(
    `INSERT OR REPLACE INTO experiment_read_refusals (kind, generation_id, observed_at, refusals)
     VALUES (?, ?, ?, ?)`,
    [kind, saved.generation, saved.observedAt, JSON.stringify(refusals)]
  );
}

export function recordExperimentRefusal(
  db: Database,
  kind: Kind,
  saved: Preparation | null,
  error: HostCoverageError,
  range: HostCoverageRange
) {
  if (saved?.generation == null || saved.observedAt == null || range.from >= range.to) return;
  const refusals = [
    ...(experimentRefusals(db, saved).get(kind) ?? []),
    ...error.hosts.map((host) => ({ ...range, ...host })),
  ].sort(
    (a, b) => a.host.localeCompare(b.host) || a.status.localeCompare(b.status) || a.from - b.from
  );
  const combined: Refusal[] = [];
  for (const refusal of refusals) {
    const previous = combined.at(-1);
    if (
      previous?.host === refusal.host &&
      previous.status === refusal.status &&
      previous.to >= refusal.from
    ) {
      previous.to = Math.max(previous.to, refusal.to);
      previous.observedAt = Math.max(previous.observedAt, refusal.observedAt);
    } else combined.push(refusal);
  }
  saveRefusals(db, kind, saved, combined);
}

export function publishExperimentHostProof(
  db: Database,
  before: Preparation | null,
  after: Preparation,
  hosts: readonly string[],
  proof: HostCoverageRange
) {
  const proven = new Set(hosts);
  for (const [kind, refusals] of experimentRefusals(db, before)) {
    const remaining = refusals.flatMap((refusal) => {
      if (
        !proven.has(refusal.host) ||
        proof.observedAt < refusal.observedAt ||
        proof.from >= proof.to ||
        proof.to <= refusal.from ||
        refusal.to <= proof.from
      )
        return [refusal];
      const pieces: Refusal[] = [];
      if (refusal.from < proof.from) pieces.push({ ...refusal, to: proof.from });
      if (proof.to < refusal.to) pieces.push({ ...refusal, from: proof.to });
      return pieces;
    });
    // An empty list still identifies the saved reason as having had structured evidence.
    saveRefusals(db, kind, after, remaining);
  }
}
