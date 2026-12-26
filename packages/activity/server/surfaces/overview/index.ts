import { timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import { iso, withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { readPullHolds } from "../pulls/holds";
import { readActivitySummary, selectionMembers } from "./activity";
import { checkinMigrations, checkinRefresh, checkinRoutes, readIssueHours } from "./checkin";
import { claimContext, claimsFor, readOverviewSources } from "./claims";
import { overviewSchema } from "./contract";
import { readWork, workMigrations, workRefresh, workRoutes } from "./work";

export const migrations = [...checkinMigrations, ...workMigrations];

export function refresh(store: StoreReader) {
  return [...checkinRefresh(store), ...workRefresh(store)];
}

export function routes({ model, dispatchOrigin }: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/overview",
      schema: overviewSchema,
      experiments: true,
      summary:
        "Read open work and linked sessions for the selection. Read changes since a checkpoint from /api/overview/checkin.",
      parameters: [
        { name: "observedAt", description: "Optional UTC cutoff for source receipts." },
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ selection, url }) {
        const observation = param(url, "observedAt", timestampSchema);
        const generation = param(url, "generation", identifier);
        return withSelection(
          model,
          selection,
          (read) => {
            const observedAt =
              observation === undefined ? read.observedAt : Date.parse(observation);
            if (observedAt > read.observedAt)
              throw new HttpError(
                409,
                "observation_not_ready",
                "The read model has not reached that observation time."
              );
            const sources = readOverviewSources(model.db, read, {
              observedAt,
              hosts: () => selectionMembers(model.db, read),
            });
            const claims = claimsFor(sources, claimContext(read));
            return {
              receipt: { ...read.receipt, coverage: [...read.receipt.coverage, ...sources.hosts] },
              observedAt: iso(observedAt),
              claims: { issues: claims.issues, sessions: claims.sessions },
              activity: readActivitySummary(model.db, read, { sources, claims, observedAt }),
              work: readWork(model.db, read, { observedAt, dispatchOrigin, sources }),
            };
          },
          generation
        );
      },
    }),
    ...checkinRoutes({ model, dispatchOrigin, pulls: readPullHolds, hours: readIssueHours }),
    ...workRoutes({ model, dispatchOrigin }),
  ];
}
