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
      from: Date.parse(input.baseline.from),
      to: Date.parse(input.cutoff),
    })),
    changes: cases.map(({ input }) => ({
      repository: input.repository,
      revision: input.revision,
    })),
  };
}

// The token reaches git through the environment, not the command line, as one more config entry
// after any the host already sets.
export function gitEnvironment(env: NodeJS.ProcessEnv, token: string): NodeJS.ProcessEnv {
  if (!token) return env;
  const count = Number.parseInt(env.GIT_CONFIG_COUNT ?? "0", 10) || 0;
  return {
    ...env,
    GIT_CONFIG_COUNT: String(count + 1),
    [`GIT_CONFIG_KEY_${count}`]: "http.https://github.com/.extraheader",
    [`GIT_CONFIG_VALUE_${count}`]: `AUTHORIZATION: basic ${Buffer.from(`x-access-token:${token}`).toString("base64")}`,
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  const env = process.env;
  const database = env.ACTIVITY_DB_PATH;
  if (!database) throw new Error("ACTIVITY_DB_PATH names the Activity data directory.");
  const tokenFile = env.ACTIVITY_GIT_TOKEN_FILE;
  return [
    mirrorStep({
      store,
      root: join(dirname(resolve(database)), "change-effect-mirrors"),
      ...mirroredRepositories(env),
      git: async (args, signal, input) => {
        // The token is read at each call so that a rotated token takes effect without a restart.
        const token = tokenFile ? (await Bun.file(tokenFile).text()).trim() : "";
        return systemGit(gitEnvironment(env, token))(args, signal, input);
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
