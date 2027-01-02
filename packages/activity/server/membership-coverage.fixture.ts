import type { Database } from "bun:sqlite";
import { membershipSources } from "./membership-coverage";

/**
 * Makes the model's coverage prove membership complete through `through` (default: the
 * generation's end) for `sources`, so a test can read the figures the gate otherwise holds back.
 * A test that calls it says "proved" in its name or setup.
 */
export function proveMembership(
  model: { db: Database },
  through?: number,
  // The receipt also names the issue links among the membership sources.
  sources: readonly string[] = [
    "issue links",
    ...membershipSources.issue,
    ...membershipSources.experiment,
  ]
) {
  const end =
    through ??
    model.db.query<{ end_at: number }, []>("SELECT end_at FROM generation").get()?.end_at;
  if (end === undefined) throw new Error("the model has no generation to prove membership through");
  for (const source of sources) {
    const updated = model.db
      .query(
        "UPDATE coverage SET state = 'complete', through = ?2, complete_through = ?2, detail = NULL WHERE source = ?1"
      )
      .run(source, end);
    if (updated.changes === 0)
      model.db
        .query("INSERT INTO coverage VALUES (?1, NULL, ?2, 'complete', NULL, ?2)")
        .run(source, end);
  }
}
