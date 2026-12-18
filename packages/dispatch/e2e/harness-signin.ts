/** How the harness's Dispatch servers sign a person in.
 *
 * `DISPATCH_E2E_SIGNIN` unset (or empty) is dev sign-in: each server mounts `/auth/_dev/signin`
 * (`DISPATCH_DEV_SIGNIN=1`), where `e2e/users.ts` and `e2e/api.ts` sign `alice` and `bob` in.
 * `oidc` is the production sign-in, through `packages/envoy/cmd/dev-oidc-issuer` as the issuer:
 * the harness starts that issuer (`e2e/run-signin-issuer.sh`), and both servers of two-process
 * mode take it as `DISPATCH_SIGNIN_ISSUER` under one `DISPATCH_SIGNING_KEY` with dev sign-in off,
 * so a browser signs in at `/auth/start` and `/auth/callback` as it does in a deployment. They
 * admit the Workspace domain `oidcSignIn.domain` (`DISPATCH_SIGNIN_DOMAIN`), as production does,
 * with the dev issuer standing in for Google (`DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER=1`), so what
 * Dispatch does once Google refuses a person's refresh is what they do once the issuer refuses one
 * (`e2e/refused-sign-in.ts`). A build `DISPATCH_E2E_BINARY_B` names that predates that setting
 * refuses to start here. The specs that run then are the sign-in specs,
 * `e2e/signin.multiprocess.e2e.ts` and `e2e/refused-sign-in.multiprocess.e2e.ts`, and the
 * verified GitHub profile (`verifiedGithubSpecs`, e2e/configurations.ts), whose people each sign
 * in through the issuer as a verified issuer and subject of their own, queued at the issuer's
 * `/_dev/sign-in-as` (`e2e/verified-identity.ts`): the subject is the fixture's, never one derived
 * from the email.
 * `oidc` needs `DISPATCH_E2E_PROCESSES=2`: what it proves is that a sign-in started on one process
 * completes on the other. Any other value is refused naming the allowed ones, as
 * `e2e/harness-processes.ts` refuses its own, and `e2e/run-server.sh` refuses it the same way.
 *
 * Like `e2e/harness-processes.ts`, this module reads only the environment and opens nothing, so
 * every process in `e2e/` may import it.
 */

import { harnessProcessCount } from "./harness-processes";

export type HarnessSignIn = "dev" | "oidc";

/** Dispatch's confidential client at the dev OIDC issuer, the Workspace domain the servers admit
 *  (`DISPATCH_SIGNIN_DOMAIN`), the person of that domain the issuer signs in with none queued
 *  (`--sign-in-as`), and the sign-in pool group that person is a member of too (`--sign-in-group`),
 *  which a server that admits a group rather than a domain admits (`e2e/served-addresses.e2e.ts`). */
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
