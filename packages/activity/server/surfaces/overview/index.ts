import { dirname, join, resolve } from "node:path";
import { type Coverage, timestampSchema } from "../../../shared/contract";
import { sessionMembershipGapReason } from "../../../shared/session-membership";
import { defineRoute, HttpError } from "../../http";
import { identifier, param } from "../../pages";
import { iso, withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { gitEnvironment } from "../change-effect";
import { systemGit } from "../change-effect/mirror";
import { readPullHolds } from "../pulls/holds";
import { readActivitySummary, selectionMembers } from "./activity";
import {
  checkinMigrations,
  checkinRefresh,
  checkinRoutes,
  defaultCheckpoint,
  readIssueHours,
} from "./checkin";
import { claimContext, claimsFor, readOverviewSources, tablesObserved } from "./claims";
import { overviewSchema } from "./contract";
import { deploysMigrations, deploysStep } from "./deploys";
import { githubRepository } from "./deploys-github";
import { readWork, workMigrations, workRefresh, workRoutes } from "./work";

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
        "Read open work and linked sessions for the selection. Read changes since a checkpoint from /api/overview/checkin.",
      parameters: [
        {
          name: "since",
          description:
            "Optional UTC checkpoint, as on /api/overview/checkin. The should-move card reads staleness from it; without it, the same default the check-in resolves.",
        },
        { name: "observedAt", description: "Optional UTC cutoff for source receipts." },
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ selection, url, caller }) {
        const observation = param(url, "observedAt", timestampSchema);
        const since = param(url, "since", timestampSchema);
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
            const activity = readActivitySummary(model.db, read, { sources, claims, observedAt });
            const incompleteMembership =
              activity.linkedSessions === 0 &&
              sessionMembershipGapReason(read.receipt) !== undefined;
            const sessions: Coverage = incompleteMembership
              ? {
                  ...claims.sessions,
                  state: "unknown",
                  through: null,
                  detail: "Activity could not verify which sessions belong to this selection.",
                }
              : claims.sessions;
            // The card reads the checkpoint the page was asked for: the reader's own `since`,
            // else the default the check-in resolves, so both show one period.
            const checkpoint =
              since ??
              defaultCheckpoint(
                model.db,
                read,
                sources,
                caller,
                tablesObserved(sources, observedAt),
                dispatchOrigin
              ).at;
            return {
              receipt: { ...read.receipt, coverage: [...read.receipt.coverage, ...sources.hosts] },
              observedAt: iso(observedAt),
              claims: { issues: claims.issues, sessions },
              activity: incompleteMembership ? { ...activity, linkedSessions: null } : activity,
              work: readWork(model.db, read, {
                observedAt,
                dispatchOrigin,
                sources,
                since: checkpoint,
              }),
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
