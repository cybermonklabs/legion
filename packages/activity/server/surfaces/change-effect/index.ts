import { dirname, join, resolve } from "node:path";
import type { RefreshStep } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { effectInputSchema } from "./contract";
import { systemGit } from "./mirror";
import { changeEffectRoutes, parseCases } from "./route";
import { readEvidence, readMerge } from "./source";
import { mirrorReader, mirrorStep } from "./storage";

export { migrations } from "./storage";

const repositoryName = effectInputSchema.shape.repository;

export function mirroredRepositories(env: NodeJS.ProcessEnv) {
  const named = (env.ACTIVITY_CHANGE_EFFECT_REPOSITORIES ?? "")
    .split(",")
    .map((name) => name.trim())
    .filter((name) => name !== "")
    .map((name) => repositoryName.parse(name));
  const cases = parseCases(env.ACTIVITY_CHANGE_EFFECT_CASES);
  return {
    repositories: [...new Set([...named, ...cases.map((entry) => entry.input.repository)])],
    windows: cases.map(({ input }) => ({
      from: Date.parse(input.comparison.from),
      to: Date.parse(input.cutoff),
    })),
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  const database = process.env.ACTIVITY_DB_PATH;
  if (!database) throw new Error("ACTIVITY_DB_PATH names the Activity data directory.");
  const tokenFile = process.env.ACTIVITY_GIT_TOKEN_FILE;
  return [
    mirrorStep({
      store,
      root: join(dirname(resolve(database)), "change-effect-mirrors"),
      ...mirroredRepositories(process.env),
      git: async (args, signal) => {
        // The token is read at each call so that a rotated token takes effect without a restart,
        // and it reaches git through the environment, not the command line.
        const token = tokenFile ? (await Bun.file(tokenFile).text()).trim() : "";
        const header = `AUTHORIZATION: basic ${Buffer.from(`x-access-token:${token}`).toString("base64")}`;
        return systemGit(
          token
            ? {
                ...process.env,
                GIT_CONFIG_COUNT: "1",
                GIT_CONFIG_KEY_0: "http.https://github.com/.extraheader",
                GIT_CONFIG_VALUE_0: header,
              }
            : process.env
        )(args, signal);
      },
    }),
  ];
}

export function routes({ model, store, dispatchOrigin }: SurfaceDependencies) {
  const cases = parseCases(process.env.ACTIVITY_CHANGE_EFFECT_CASES);
  const mirror = mirrorReader(model.db);
  return changeEffectRoutes(cases, {
    evidence: (input, signal, changeNumbers) =>
      readEvidence(store, input, signal, {
        mirror,
        dispatchOrigin: dispatchOrigin ?? null,
        changeNumbers,
      }),
    merge: (repository, number, cutoffMs, signal) =>
      readMerge(store, repository, number, cutoffMs, signal),
  });
}
