import type {
  ApproverGrantResp,
  CredentialPendingRow,
  GatedStep,
  RecordResponse,
} from "@legion/contracts";
import type { LauncherCredentialResp, PersonSignInResp } from "@legion/contracts/dispatch-api-v2";
import { test } from "@playwright/test";
import { brokerProof, newBrokerKey, projectDaemonToken } from "./fake-broker-proof";
import { usesFakeBroker } from "./harness-broker";
import { baseUrlOf, harnessPorts } from "./harness-ports";
import { harnessSignIn } from "./harness-signin";
import { verifiedPersonOf } from "./verified-identity";

export type FakePendingRequest = CredentialPendingRow & { readonly approver: string };

export interface FakeMachineLogin {
  readonly code: string;
  readonly record: RecordResponse;
  readonly signInId?: string;
}

export type FakeSignIn = PersonSignInResp & { readonly person: string };

export type FakeGrant = ApproverGrantResp & { readonly listedFor: string };

export type FakeLauncherCredential = LauncherCredentialResp & { readonly listedFor: string };

interface FakeDecision {
  readonly action: "approve" | "deny";
  readonly browserHeader: string | null;
  readonly recordId: string;
  readonly scopes: readonly string[] | null;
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

export async function setGatedSteps(
  project: string,
  steps: GatedStep[]
): Promise<{ project: string; steps: GatedStep[] }> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  const url = new URL(
    `/api/v1/projects/${encodeURIComponent(project)}/gated-steps`,
    baseUrlOf()
  ).toString();
  const person = harnessSignIn === "oidc" ? verifiedPersonOf("alice").email : "alice";
  const key = await newBrokerKey();
  const token = await projectDaemonToken(key, project, person);
  const response = await fetch(url, {
    body: JSON.stringify({ steps }),
    headers: {
      Authorization: `DPoP ${token}`,
      "Content-Type": "application/json",
      DPoP: await brokerProof(key, "PUT", url, token),
    },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`PUT ${url}: ${response.status} ${await response.text()}`);
  }
  return response.json();
}
