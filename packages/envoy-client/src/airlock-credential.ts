import { createHash } from "node:crypto";
import { type NativeJsonSource, readNativeJson } from "@legion/contracts/dispatch-api-v2";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import type { RequestCredential, ResultRunIdentity } from "./bearer";

export const AIRLOCK_RESULTS_VAR = "DISPATCH_RESULTS_TOKEN";
export const AIRLOCK_RESULTS_RUN_VAR = "DISPATCH_RESULTS_RUN";

function projectedRun(placeholder: string, projection: string): ResultRunIdentity | undefined {
  try {
    const sources = new WeakMap<object, NativeJsonSource>();
    const value: unknown = readNativeJson(projection, sources);
    if (
      value === null ||
      typeof value !== "object" ||
      sources.get(value)?.doubled !== false ||
      Object.keys(value).length !== 3
    ) {
      return undefined;
    }
    const data = value as Record<string, unknown>;
    const repository = data["repository"];
    const checkRunId = data["check_run_id"];
    if (
      typeof repository !== "string" ||
      parseGitHubRepository(repository) === undefined ||
      typeof checkRunId !== "string" ||
      /^[1-9][0-9]{0,18}$/.exec(checkRunId)?.[0] !== checkRunId ||
      BigInt(checkRunId) > 9_223_372_036_854_775_807n ||
      data["placeholder_sha256"] !== createHash("sha256").update(placeholder).digest("hex")
    ) {
      return undefined;
    }
    return { repository, checkRunId };
  } catch {
    return undefined;
  }
}

export function airlockCredential(placeholder: string, projection?: string): RequestCredential {
  const resultRun = projection === undefined ? undefined : projectedRun(placeholder, projection);
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${placeholder}` }),
    ...(resultRun === undefined ? {} : { resultRun }),
    secret: () => placeholder,
  };
}
