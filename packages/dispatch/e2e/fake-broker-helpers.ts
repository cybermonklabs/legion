import { test } from "@playwright/test";

import type { RecordResponse } from "../web/src/api/types";
import type {
  FakeDecision,
  FakeGrant,
  FakeLauncherCredential,
  FakeMachineLogin,
  FakePendingRequest,
  FakeSignIn,
} from "./fake-broker";
import { usesFakeBroker } from "./harness-broker";
import { harnessPorts } from "./harness-ports";

export async function fakeLegionSessionHeaders(
  project: string,
  session: string,
  method: "PATCH" | "PUT",
  url: URL
): Promise<Record<string, string>> {
  if (
    process.env.DISPATCH_E2E_AGENT_SECRETS_URL !== undefined ||
    process.env.PLAYWRIGHT_BASE_URL ||
    url.origin !== `http://127.0.0.1:${harnessPorts().dispatch.port}`
  ) {
    throw new Error("Legion fixture credentials require the local fake broker");
  }
  const { newDpopKey } = await import("@legion/cipher-client/dpop");
  const { fakeBrokerToken, jwkThumbprint } = await import("./fake-broker-token");
  const key = await newDpopKey();
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 60,
    jkt: await jwkThumbprint(key.publicJwk),
    person: "alice",
    project_scope: "named",
    projects: [project],
    ...(session === `legion-daemon:${project}` ? { scope: "legion-status" } : {}),
    session,
    valid_for: 8,
  });
  return {
    Authorization: `DPoP ${token}`,
    DPoP: await key.proof({ accessToken: token, method, url: url.href }),
  };
}

async function fixtureRequest(path: string, body?: unknown): Promise<Response> {
  const response = await fetch(
    `http://127.0.0.1:${harnessPorts().fakeBroker.port}${path}`,
    body === undefined
      ? { method: "GET" }
      : {
          body: JSON.stringify(body),
          headers: { "Content-Type": "application/json" },
          method: "PUT",
        }
  );
  if (!response.ok) {
    throw new Error(`fake broker ${path}: ${response.status}`);
  }
  return response;
}

export async function setPendingCredentialRequests(
  requests: readonly FakePendingRequest[]
): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/pending", requests);
}

export function expiredCredentialRequest(
  row: Omit<FakePendingRequest, "expires_at" | "state">,
  expiresAt: string
): FakePendingRequest {
  return { ...row, expires_at: expiresAt, state: "expired" };
}

export async function setCredentialGrants(grants: readonly FakeGrant[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/grants", grants);
}

export async function setLauncherCredentials(
  credentials: readonly FakeLauncherCredential[]
): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/launcher-credentials", credentials);
}

export async function setMachineLogins(logins: readonly FakeMachineLogin[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await seedMachineLogins(logins);
}

export async function seedMachineLogins(logins: readonly FakeMachineLogin[]): Promise<void> {
  await fixtureRequest("/__fixture/machine-logins", logins);
}

export function expiredMachineLogin(
  code: string,
  record: Omit<RecordResponse, "decided" | "expires_at" | "state">,
  expiresAt: string
): FakeMachineLogin {
  return { code, record: { ...record, decided: null, expires_at: expiresAt, state: "pending" } };
}

export async function setSignIns(signIns: readonly FakeSignIn[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/signins", signIns);
}

export async function fakeBrokerDecisions(): Promise<readonly FakeDecision[]> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  const response = await fixtureRequest("/__fixture/decisions");
  return response.json();
}

export async function setBrokerDeviceGrant(served: boolean): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/device-grant", { served });
}

export async function resetFakeBroker(): Promise<void> {
  if (!usesFakeBroker) return;
  await fixtureRequest("/__fixture/reset", {});
}
