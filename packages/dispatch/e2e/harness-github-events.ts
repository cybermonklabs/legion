import { accessSync, constants } from "node:fs";
import { dirname, isAbsolute, join, resolve } from "node:path";

import { harnessProcessCount } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";

export const githubEventsVariable = "DISPATCH_E2E_GITHUB_EVENTS";
export const listenerBinVariable = "DISPATCH_E2E_LISTENER_BIN";

export const webhookSecretVariable = "DISPATCH_E2E_GITHUB_WEBHOOK_SECRET";

function resolveGithubEvents(): boolean {
  const requested = process.env[githubEventsVariable];
  if (requested === undefined || requested === "") return false;
  if (requested !== "1") {
    throw new Error(
      `${githubEventsVariable} must be "1" or unset, not ${JSON.stringify(requested)}. Set it to 1, ` +
        "with DISPATCH_E2E_PROCESSES=2, DISPATCH_E2E_SIGNIN=oidc and " +
        `${listenerBinVariable}, to run the signed GitHub event rows against the real listener.`
    );
  }
  if (harnessProcessCount !== 2 || harnessSignIn !== "oidc") {
    throw new Error(
      `${githubEventsVariable}=1 needs DISPATCH_E2E_PROCESSES=2 and DISPATCH_E2E_SIGNIN=oidc: the ` +
        "event rows read what both Dispatch processes serve to verified readers."
    );
  }
  return true;
}

export const githubEventsRun = resolveGithubEvents();

export function listenerBinary(env: NodeJS.ProcessEnv = process.env): string {
  const given = (env[listenerBinVariable] ?? "").trim();
  if (given === "") {
    throw new Error(
      `${githubEventsVariable}=1 needs ${listenerBinVariable}: the envoy-listener built from this ` +
        "head (packages/envoy/cmd/listener) in a builds-linux Job. The harness builds no listener."
    );
  }
  const binary = isAbsolute(given) ? given : resolve(given);
  try {
    accessSync(binary, constants.X_OK);
  } catch {
    throw new Error(`${listenerBinVariable}=${given} is not an executable file`);
  }
  const provisioner = join(dirname(binary), "fixturebuckets");
  try {
    accessSync(provisioner, constants.X_OK);
  } catch {
    throw new Error(
      `${listenerBinVariable}=${given} has no executable fixturebuckets beside it: build ` +
        "./internal/testnats/cmd/fixturebuckets from packages/envoy into the listener's directory."
    );
  }
  return binary;
}

if (githubEventsRun) listenerBinary();

export const githubBodiesVariable = "DISPATCH_E2E_GITHUB_BODIES";

function resolveGithubBodies(): boolean {
  const requested = process.env[githubBodiesVariable];
  if (requested === undefined || requested === "") return false;
  if (requested !== "1") {
    throw new Error(
      `${githubBodiesVariable} must be "1" or unset, not ${JSON.stringify(requested)}`
    );
  }
  if (!githubEventsRun) {
    throw new Error(
      `${githubBodiesVariable}=1 needs ${githubEventsVariable}=1, which starts the listener it turns on`
    );
  }
  return true;
}

export const githubBodiesRun = resolveGithubBodies();
