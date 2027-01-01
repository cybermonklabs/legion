import { harnessProcessCount } from "./harness-processes";

export type HarnessSignIn = "dev" | "oidc";

export const oidcSignIn = {
  clientId: "dispatch-e2e",
  domain: "example.com",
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
      "DISPATCH_E2E_SIGNIN=oidc needs DISPATCH_E2E_PROCESSES=2: e2e/signin.multiprocess.e2e.ts " +
        "starts a sign-in on Dispatch A and completes it on B. Run " +
        "`DISPATCH_E2E_SIGNIN=oidc bun run e2e:multiprocess`."
    );
  }
  return "oidc";
}

export const harnessSignIn = resolveSignIn();
