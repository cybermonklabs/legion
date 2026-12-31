import type { Migration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { checkinMigrations, checkinRefresh } from "./checkin/storage";
import { stuckRoutes } from "./stuck";
import { workMigrations, workRefresh } from "./work/storage";

const retiredDeploysSurface = "overview-deploys";
const retiredDeploysTables = [
  "repo",
  "program",
  "merge",
  "change",
  "folder",
  "publication",
  "merged",
  "read",
  "retry",
  "discovery",
].map((name) => `overview_deploy_${name}`);

/**
 * The production placement step fed only the check-in, which no page reads any more. Its tables
 * go, and so do its preparation rows: a preparation that no refresh writes again would leave its
 * replica read unproved for every later generation.
 */
const retireDeploys: Migration = {
  id: "overview.deploys.007",
  sql: `${retiredDeploysTables.map((table) => `DROP TABLE IF EXISTS ${table};`).join("\n")}
    ${[
      "surface_preparations",
      "surface_history_status",
      "surface_history_unverified",
      "surface_replica_reads",
    ]
      .map((table) => `DELETE FROM ${table} WHERE surface = '${retiredDeploysSurface}';`)
      .join("\n")}`,
};

export const migrations = [...checkinMigrations, ...workMigrations, retireDeploys];

/** The Dispatch records and issue snapshots the stuck list reads. */
export function refresh(store: StoreReader) {
  return [...checkinRefresh(store), ...workRefresh(store)];
}

export function routes({ model, dispatchOrigin }: SurfaceDependencies) {
  return stuckRoutes({ model, dispatchOrigin });
}
