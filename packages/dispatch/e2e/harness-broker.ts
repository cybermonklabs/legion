/** The secrets broker the harness server relays credential requests to, from one switch,
 * `DISPATCH_E2E_AGENT_SECRETS_URL`, which `dispatch-stack`
 * (`packages/envoy/internal/dispatchstack/settings.go`) reads the same way (empty and unset differ):
 *
 * - unset: the fake broker (`packages/envoy/cipherfake`) on `FAKE_BROKER_PORT`, which the launcher
 *   starts for a local run and `resetDatabase()` clears, and where a row seeds the requests it
 *   needs; it verifies no caller, so the server presents a throwaway token file the launcher
 *   writes. Beside it a one-process run starts a real broker and its issuer
 *   (`e2e/harness-real-broker.ts`), which the server never reads: a fake row's `approve_url` names
 *   one of its records, so the browser reaches it;
 * - empty: no broker, the credential feature off (the pending list answers `null`, every other
 *   credential route `404 FEATURE_OFF`), as in a deployment that configures none;
 * - a URL: a broker the caller runs, which lists the ServiceAccount whose token is in
 *   `DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE`; the harness neither starts nor resets it, and
 *   a row that seeds the fake, or reaches the real broker, is skipped.
 *
 * A deployed run (`PLAYWRIGHT_BASE_URL`) starts no server and so no fake broker, whatever the
 * switch says. This module only reads the environment, so any process may import it. */

export type HarnessBroker = "fake" | "none" | "external";

function requireHttpUrl(variable: string, value: string): void {
  let parsed: URL;
  try {
    parsed = new URL(value);
  } catch {
    throw new Error(`${variable} must be an http:// or https:// URL, not ${JSON.stringify(value)}`);
  }
  if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || parsed.host === "") {
    throw new Error(`${variable} must be an http:// or https:// URL, not ${JSON.stringify(value)}`);
  }
}

export function resolveBroker(env: NodeJS.ProcessEnv = process.env): HarnessBroker {
  const baseUrl = env.PLAYWRIGHT_BASE_URL;
  if (baseUrl !== undefined && baseUrl !== "") requireHttpUrl("PLAYWRIGHT_BASE_URL", baseUrl);
  const brokerUrl = env.DISPATCH_E2E_AGENT_SECRETS_URL;
  if (brokerUrl === undefined) return "fake";
  if (brokerUrl === "") return "none";
  requireHttpUrl("DISPATCH_E2E_AGENT_SECRETS_URL", brokerUrl);
  if ((env.DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE ?? "") === "") {
    throw new Error(
      "DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE must accompany DISPATCH_E2E_AGENT_SECRETS_URL: " +
        "it names the ServiceAccount token the broker the run names verifies"
    );
  }
  return "external";
}

export function resolveUsesFakeBroker(env: NodeJS.ProcessEnv = process.env): boolean {
  return resolveBroker(env) === "fake" && !env.PLAYWRIGHT_BASE_URL;
}

export const usesFakeBroker = resolveUsesFakeBroker();
