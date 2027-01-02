import { dirname, join, resolve } from "node:path";
import { timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import { iso, withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { gitEnvironment } from "../change-effect";
import { systemGit } from "../change-effect/mirror";
import { readPullHolds } from "../pulls/holds";
import { readActivitySummary, selectionMembers } from "./activity";
import { checkinMigrations, checkinRefresh, checkinRoutes, readIssueHours } from "./checkin";
import { claimContext, claimsFor, readOverviewSources } from "./claims";
import { overviewSchema } from "./contract";
import { deploysMigrations, deploysStep } from "./deploys";
import { githubRepository } from "./deploys-github";
import { stuckRoutes } from "./stuck";
import { workMigrations, workRefresh } from "./work";

export const migrations = [...checkinMigrations, ...workMigrations, ...deploysMigrations];

/**
 * The Overview's own steps, and, where the service keeps Change effect's mirrors, the step that
 * says which merges the running builds hold. Without a data directory there is no mirror to read
 * ancestry from, so that step is left out and every merge's production state is not known.
 */
export function refresh(store: StoreReader) {
  const env = process.env;
  const database = env.ACTIVITY_DB_PATH;
  const steps = [...checkinRefresh(store), ...workRefresh(store)];
  if (!database) return steps;
  const tokenFile = env.ACTIVITY_GIT_TOKEN_FILE;
  const token = async () => (tokenFile ? (await Bun.file(tokenFile).text()).trim() : "");
  return [
    ...steps,
    deploysStep({
      store,
      root: join(dirname(resolve(database)), "change-effect-mirrors"),
      git: async (args, signal, input) =>
        systemGit(gitEnvironment(env, await token()))(args, signal, input),
      repository: githubRepository(token),
    }),
  ];
}

export function routes({ model, dispatchOrigin }: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/overview",
      schema: overviewSchema,
      experiments: true,
      summary:
        "Read the issue count and the linked sessions of the selection. Read changes since a checkpoint from /api/overview/checkin.",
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
              members: () => selectionMembers(model.db, read),
            });
            const claims = claimsFor(sources, claimContext(read));
            const { activity, issuesClaim, sessionsClaim } = readActivitySummary(model.db, read, {
              sources,
              claims,
              observedAt,
            });
            return {
              receipt: { ...read.receipt, coverage: [...read.receipt.coverage, ...sources.hosts] },
              observedAt: iso(observedAt),
              claims: { issues: issuesClaim, sessions: sessionsClaim },
              activity,
            };
          },
          generation
        );
      },
    }),
    ...checkinRoutes({ model, dispatchOrigin, pulls: readPullHolds, hours: readIssueHours }),
    ...stuckRoutes({ model, dispatchOrigin }),
  ];
}
