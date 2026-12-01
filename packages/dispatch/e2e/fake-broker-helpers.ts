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

function fixtureUrl(path: string): string {
  return `http://127.0.0.1:${harnessPorts().fakeBroker.port}${path}`;
}

async function fixtureRequest(path: string, body: unknown): Promise<void> {
  const response = await fetch(fixtureUrl(path), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`fake broker ${path}: ${response.status}`);
  }
}

/** Replaces the fake broker's listed credential requests wholesale, pending and expired, and
 *  forgets every dismissal of the rows it replaces; each waits on `approver`. The test that seeds
 *  them is skipped where this run's server reads no fake broker: a deployed server, or one the
 *  harness switch points at no broker or another (e2e/harness-broker.ts). */
export async function setPendingCredentialRequests(
  requests: readonly FakePendingRequest[]
): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/pending", requests);
}

/** A credential request whose deadline passed before anybody decided it, as the broker lists it:
 *  `row`, a secret request or a machine login, marked `expired` with its deadline `expiresAt`.
 *  Seed it with `setPendingCredentialRequests` beside any pending rows, which the fake lists
 *  before it; a dismissal of it takes it off the fake's list. */
export function expiredCredentialRequest(
  row: Omit<FakePendingRequest, "expires_at" | "state">,
  expiresAt: string
): FakePendingRequest {
  return { ...row, expires_at: expiresAt, state: "expired" };
}

/** Replaces the live grants the fake broker lists wholesale, each beside the login whose list
 *  holds it, which for a grant the model judge approved is not the grant's own approver.
 *  Skipped the same way `setPendingCredentialRequests` is. */
export async function setCredentialGrants(grants: readonly FakeGrant[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/grants", grants);
}

/** Replaces the live machine logins the fake broker lists wholesale
 *  (`GET /v1/launcher-credentials`, which the machine-login page's Machine logins section reads),
 *  each beside the login whose list holds it. A row is relayed as seeded, its `person` with it,
 *  which is what marks a person's pod login. Skipped the same way `setPendingCredentialRequests`
 *  is. */
export async function setLauncherCredentials(
  credentials: readonly FakeLauncherCredential[]
): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/launcher-credentials", credentials);
}

/** Replaces the machine logins a typed code selects on the fake broker, each the code its
 *  machine printed and the record `POST /v1/machine-logins/lookup` answers for it. Deciding one
 *  writes its decision into that record, so a second lookup reads what the broker kept. Skipped
 *  the same way `setPendingCredentialRequests` is. */
export async function setMachineLogins(logins: readonly FakeMachineLogin[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/machine-logins", logins);
}

/** A machine login whose deadline passed before anybody decided it, as the broker stores it: the
 *  code its machine printed, and its record still `pending`, undecided, with the deadline
 *  `expiresAt`. The fake's lookup reads it as expired, as the broker does, and refuses its
 *  approval and its denial (`409 RECORD_TERMINAL`). Seed it with `setMachineLogins`. */
export function expiredMachineLogin(
  code: string,
  record: Omit<RecordResponse, "decided" | "expires_at" | "state">,
  expiresAt: string
): FakeMachineLogin {
  return { code, record: { ...record, decided: null, expires_at: expiresAt, state: "pending" } };
}

/** The record id and the code of the Dispatch sign-in `seedDispatchSignIn` seeds, the code as the
 *  person types it off the screen of the machine that asked. */
export const dispatchSignIn = { code: "QRST-5678", recordId: "record-dispatch-sign-in" } as const;

/** Seeds one pending Dispatch sign-in that waits on alice and asks for `asked`, as the broker
 *  holds it: its row in alice's Inbox, which leads to the machine-login page, and the machine
 *  login that page's lookup of `dispatchSignIn.code` answers, a record whose `dispatch_scopes`
 *  is `asked`. Both replace what the fake listed before. Skipped the same way
 *  `setPendingCredentialRequests` is. */
export async function seedDispatchSignIn(asked: readonly string[]): Promise<void> {
  const identifiers = ["laptop.example.com"];
  const reason = "Sign in to Dispatch from a terminal";
  const requestedAt = new Date().toISOString();
  const expiresAt = new Date(Date.now() + 60 * 60_000).toISOString();
  await setMachineLogins([
    {
      code: dispatchSignIn.code,
      record: {
        approver: "alice",
        decided: null,
        dispatch_scopes: [...asked],
        enrollment: null,
        expires_at: expiresAt,
        identifiers,
        kind: "launcher_credential",
        lifetime_seconds: 900,
        reason,
        record_id: dispatchSignIn.recordId,
        requested_at: requestedAt,
        rules_version: "v3",
        service: null,
        session: { enrollment: null, request: null },
        state: "pending",
      },
    },
  ]);
  await setPendingCredentialRequests([
    {
      approver: "alice",
      dispatch_scopes: [...asked],
      expires_at: expiresAt,
      identifiers,
      kind: "launcher_credential",
      reason,
      record_id: dispatchSignIn.recordId,
      requested_at: requestedAt,
      session: { enrollment: null, request: null },
      state: "pending",
    },
  ]);
}

/** Replaces the sign-ins the fake broker lists wholesale, each the person it belongs to and the
 *  machine they signed in on. Revoking one through Dispatch drops it from this list, so a second
 *  read reports what the broker kept. Skipped the same way `setPendingCredentialRequests` is. */
export async function setSignIns(signIns: readonly FakeSignIn[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/signins", signIns);
}

/** Whether the fake broker's RFC 8414 metadata names RFC 8628's device grant, which is what
 *  Dispatch reads to decide whether to serve the machine-code page. It is served until a row
 *  turns it off, and `resetFakeBroker` turns it back on. Dispatch holds its own read of that
 *  document for `deviceGrantTTL` (packages/envoy/internal/dispatch/cipher/client.go), so a
 *  row that changes it waits for the page to follow rather than expecting the next load to.
 *  Skipped the same way `setPendingCredentialRequests` is. */
export async function setBrokerDeviceGrant(served: boolean): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/device-grant", { served });
}

/** Every decision the fake broker received of a machine login or a Dispatch sign-in since its
 *  last reset, in the order they came: the body Dispatch sent, which of the two decisions it was,
 *  and the status the fake answered, a refusal's included. Skipped the same way
 *  `setPendingCredentialRequests` is. */
export async function fakeBrokerDecisions(): Promise<FakeDecision[]> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  const response = await fetch(fixtureUrl("/__fixture/decisions"));
  if (!response.ok) {
    throw new Error(`fake broker /__fixture/decisions: ${response.status}`);
  }
  return (await response.json()) as FakeDecision[];
}

/** Clears the fake broker between rows, so a request one row seeded never reaches the next. A run
 *  whose server reads no fake broker started none, and has nothing to clear. */
export async function resetFakeBroker(): Promise<void> {
  if (!usesFakeBroker) return;
  await fixtureRequest("/__fixture/reset", {});
}
