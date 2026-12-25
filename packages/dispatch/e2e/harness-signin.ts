import { harnessProcessCount } from "./harness-processes";

export type HarnessSignIn = "dev" | "oidc";

export const oidcSignIn = {
  clientId: "dispatch-e2e",
  group: "dispatch-e2e-people",
  person: "alice@example.com",
} as const;

function resolveSignIn(): HarnessSignIn {
  const requested = process.env.DISPATCH_E2E_SIGNIN;
  if (requested === undefined || requested === "") return "dev";
  if (requested !== "oidc") {
    throw new Error(
      `DISPATCH_E2E_SIGNIN must be "oidc" or unset, not ${JSON.stringify(requested)}. Leave it ` +
        "unset to sign people in through dev sign-in, or set it to oidc, with " +
        "DISPATCH_E2E_PROCESSES=2, to sign in through the dev OIDC issuer."
    );
  }
  if (harnessProcessCount !== 2) {
    throw new Error(
      "DISPATCH_E2E_SIGNIN=oidc needs DISPATCH_E2E_PROCESSES=2: its one spec starts a sign-in on " +
        "Dispatch A and completes it on B. Run `DISPATCH_E2E_SIGNIN=oidc bun run e2e:multiprocess`."
    );
  }
  return "oidc";
}

export const harnessSignIn = resolveSignIn();

function resolvePageCapture(): boolean {
  const requested = process.env.DISPATCH_E2E_PAGE_CAPTURE;
  if (requested === undefined || requested === "") return false;
  if (requested !== "1") {
    throw new Error(
      `DISPATCH_E2E_PAGE_CAPTURE must be "1" or unset, not ${JSON.stringify(requested)}. Set it ` +
        "to 1 to run e2e/question-map-capture.e2e.ts alone, as packages/envoy/loadtest/" +
        "capture-pages.sh does."
    );
  }
  if (harnessSignIn !== "oidc") {
    throw new Error(
      "DISPATCH_E2E_PAGE_CAPTURE=1 needs DISPATCH_E2E_SIGNIN=oidc and DISPATCH_E2E_PROCESSES=2: " +
        "the capture signs its person in through the dev OIDC issuer, as a deployment does, on " +
        "two processes. packages/envoy/loadtest/capture-pages.sh runs it with both."
    );
  }
  return true;
}

export const harnessPageCapture = resolvePageCapture();
