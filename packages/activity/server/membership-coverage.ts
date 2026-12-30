/**
 * The one gate on figures that sum, count or rank the sessions of an issue or an experiment: such
 * a figure is known only once the store shows its records of which sessions belong complete through
 * the selection's end. Each surface asks it with its own sources.
 */

/** The coverage sources whose rows record which sessions belong to an issue or an experiment. */
export const membershipSources = {
  /** Dispatch issue ties. */
  issue: ["memberships"],
  /** An experiment's sessions come from issue ties and its own label records. */
  experiment: ["memberships", "experiment membership"],
} as const satisfies Record<string, readonly string[]>;

/** A coverage row as the read model keeps it (`coverage` table). */
export interface MembershipCoverageRow {
  source: string;
  /** Null: the store does not show the source complete to any time. */
  complete_through: number | null;
}

/**
 * Whether `rows` prove each of `sources` complete through `through` (epoch ms, the selection's
 * end). Rows of other sources are ignored. A source with no row is not proved, so a writer that
 * never reports a source keeps the gate shut, and so does any row of a source that stops short.
 */
export function membershipProved(
  rows: readonly MembershipCoverageRow[],
  sources: readonly string[],
  through: number
): boolean {
  const own = rows.filter((row) => sources.includes(row.source));
  return (
    sources.every((source) => own.some((row) => row.source === source)) &&
    own.every((row) => row.complete_through !== null && row.complete_through >= through)
  );
}
