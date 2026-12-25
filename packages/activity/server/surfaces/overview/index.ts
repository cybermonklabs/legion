import { timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import { iso, readHostCoverage, withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { readPullHolds } from "../pulls/holds";
import { readActivitySummary } from "./activity";
import { checkinMigrations, checkinRefresh, checkinRoutes } from "./checkin";
import { overviewSchema } from "./contract";
import { discoveryDecisionRoute, discoveryPageRoute, readDiscovery } from "./discovery";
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
        "Read open work, Discovery leads and linked sessions for the selection. Read changes since a checkpoint from /api/overview/checkin.",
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
            const { summary: activity, members } = readActivitySummary(model.db, read);
            return {
              receipt: {
                ...read.receipt,
                coverage: [...read.receipt.coverage, ...readHostCoverage(model.db, read, members)],
              },
              observedAt: iso(observedAt),
              activity,
              work: readWork(model.db, read, { dispatchOrigin, observedAt }),
              discovery: readDiscovery(model, read, { observedAt }),
            };
          },
          generation
        );
      },
    }),
    ...checkinRoutes({ model, dispatchOrigin, pulls: readPullHolds }),
    ...workRoutes({ model, dispatchOrigin }),
    discoveryDecisionRoute(model),
    discoveryPageRoute(model),
  ];
}
