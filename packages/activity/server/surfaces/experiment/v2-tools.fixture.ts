import type { Database } from "bun:sqlite";
import type { ReadModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import { readyReplicaProjection } from "../../sources/store.fixture";
import { routes } from "./index";
import { experimentSurface } from "./storage";
import { comparisonReader } from "./v2";

/**
 * A store whose replica status view is ready and which still answers each saved tool observation,
 * so the v2 routes' check (`proveItemTools`) verifies every saved cut. It answers no other read.
 */
export const verifyingStore: StoreReader = async function* (sql, _params, decode) {
  if (sql.includes("FROM events.activity_replica_status_v1")) yield decode(readyReplicaProjection);
  else if (sql.startsWith("/* experiment:tool-cut */")) yield decode({ rows: 0 });
  else throw new Error(`Unexpected store read: ${sql.slice(0, 60)}`);
};

/**
 * Saves the tool rows a test wrote as the Experiment refresh saves them (`keepWindow`,
 * `insertRows`): a read window from the generation's start with its tool cut at the surface's
 * observation, that observation on each row without one, and one slice from the hour's start for
 * each hour row without slices. A window that the test saved itself stays as it is.
 */
export function saveToolCut(db: Database) {
  db.run(
    `INSERT OR IGNORE INTO experiment_read_window (id, read_from, read_to, tool_cut)
     SELECT 1, g.start_at, p.observed_at, p.observed_at
     FROM surface_preparations p CROSS JOIN generation g
     WHERE p.surface = ? AND p.observed_at IS NOT NULL AND g.start_at IS NOT NULL`,
    [experimentSurface]
  );
  db.run(
    `UPDATE experiment_tool_hours
     SET observed_at = (SELECT tool_cut FROM experiment_read_window WHERE id = 1)
     WHERE observed_at IS NULL`
  );
  db.run(
    `INSERT INTO experiment_tool_slices (host, session_id, hour, class, slices)
     SELECT host, session_id, hour, class, json_array(json_array(0, ms, calls))
     FROM experiment_tool_hours h WHERE NOT EXISTS (
       SELECT 1 FROM experiment_tool_slices s
       WHERE (s.host, s.session_id, s.hour, s.class) = (h.host, h.session_id, h.hour, h.class)
     )`
  );
}

/** The Experiment surface's routes over `model`, after `saveToolCut`, with `verifyingStore`. */
export function verifiedRoutes(model: ReadModel, store: StoreReader = verifyingStore) {
  saveToolCut(model.db);
  return routes({ model, store });
}

/** The comparison's item reader over `model`, after `saveToolCut`, with `verifyingStore`. */
export function verifiedComparisonReader(model: ReadModel, store: StoreReader = verifyingStore) {
  saveToolCut(model.db);
  return comparisonReader(model, store, new AbortController().signal);
}
