/** Whether this run starts the real GitHub webhook listener and a JetStream server of its own for
 *  the signed-event rows of `e2e/github-snippet-cache.multiprocess.e2e.ts` and
 *  `e2e/verification-ci.multiprocess.e2e.ts`.
 *
 *  `DISPATCH_E2E_GITHUB_EVENTS=1` is the harness-only profile that turns it on, in the verified
 *  OIDC two-process run alone (`DISPATCH_E2E_PROCESSES=2`, `DISPATCH_E2E_SIGNIN=oidc`): the pool
 *  gives the run's stack the bus every bus run has (`e2e/harness-bus.ts`, `stackBus`), both
 *  Dispatch processes take its loopback address as `DISPATCH_E2E_NATS_URLS`, which turns their
 *  delivery intake on (`e2e/run-server.sh`), and the listener table starts the head's
 *  `packages/envoy/cmd/listener`, the binary `DISPATCH_E2E_LISTENER_BIN` names, after the bus and
 *  before Dispatch A and B (`e2e/run-github-listener.sh`). The listener reaches that same bus and
 *  nothing else: its environment is built from nothing, with a throwaway webhook secret the pool
 *  makes for the stack (`DISPATCH_E2E_GITHUB_WEBHOOK_SECRET`), so no live Envoy or NATS setting of
 *  the caller's shell reaches it. The fake Envoy stays the listener every other row reads.
 *
 *  Unset or empty starts neither. Any other value is refused naming the allowed ones, and so is
 *  `1` outside the verified OIDC two-process run or without the listener binary, before anything
 *  starts: a run that asked for the events and got none would fail each event row for a reason the
 *  rows cannot name.
 *
 *  Like `e2e/harness-signin.ts`, this module reads only the environment and opens nothing, so every
 *  process in `e2e/` may import it. */

import { accessSync, constants } from "node:fs";
import { dirname, isAbsolute, join, resolve } from "node:path";

import { harnessProcessCount } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";

export const githubEventsVariable = "DISPATCH_E2E_GITHUB_EVENTS";
export const listenerBinVariable = "DISPATCH_E2E_LISTENER_BIN";

/** The variable each stack of an events run carries its throwaway webhook secret in: the pool
 *  makes one per stack (e2e/harness-pool.ts), the listener verifies every delivery with it, and a
 *  row signs the deliveries it posts with it. */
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

/** The real listener binary an events run starts, absolute, refused by name when it is not an
 *  executable file or when no executable `fixturebuckets` stands beside it, the fixture
 *  `e2e/run-github-listener.sh` provisions the stack's bus with first, since no listener creates
 *  a bucket it copies. Read only where `githubEventsRun` holds. */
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

/** `DISPATCH_E2E_GITHUB_BODIES=1` has an events run's listener carry GitHub's body on each non-CI
 *  envelope (`ENVOY_GITHUB_BODIES=on`, set by `e2e/run-github-listener.sh`), for the rows of
 *  `e2e/github-bodies.multiprocess.e2e.ts`: with it they hold each envelope to its body, and
 *  without it to none. Unset or empty leaves the bodies off. Any other value is refused, and so is
 *  1 outside an events run, which starts no listener to turn them on. */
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
