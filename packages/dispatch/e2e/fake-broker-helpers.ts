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

/** The moment `ms` (milliseconds since the epoch) as the broker writes a time: RFC 3339 with the
 *  fraction's trailing zeros dropped, as Go's `time.RFC3339Nano` writes it. Dispatch writes the
 *  broker's rows again in that form where it decodes them (a credential_requests view's body,
 *  `wire.PendingEntry`), so a row seeded with a JavaScript ISO string whose milliseconds end in 0
 *  would read back shorter there than it was seeded. */
export function brokerMoment(ms: number): string {
  return new Date(ms).toISOString().replace(/\.?0+Z$/, "Z");
}

/** Makes the fake broker's `GET /v1/pending` answer `status` with its error body, as a broker that
 *  cannot list, until a call with null or the reset (`resetFakeBroker`) lists again. Skipped the
 *  same way `setPendingCredentialRequests` is. */
export async function failPendingReads(status: number | null): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/pending-failure", { status });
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
  await seedMachineLogins(logins);
}

/** The write `setMachineLogins` makes, outside a Playwright row: the docs shots
 *  (`docs/site/media/shots.config.ts`) run against the harness's fake broker, always. */
export async function seedMachineLogins(logins: readonly FakeMachineLogin[]): Promise<void> {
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

/** Replaces the sign-ins the fake broker lists wholesale, each the person it belongs to and the
 *  machine they signed in on. Revoking one through Dispatch drops it from this list, so a second
 *  read reports what the broker kept. Skipped the same way `setPendingCredentialRequests` is. */
export async function setSignIns(signIns: readonly FakeSignIn[]): Promise<void> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  await fixtureRequest("/__fixture/signins", signIns);
}

/** Reads the decisions the fake broker received, including ones it refused.
 *  Skipped the same way `setPendingCredentialRequests` is. */
export async function fakeBrokerDecisions(): Promise<readonly FakeDecision[]> {
  test.skip(!usesFakeBroker, "this run's server reads no fake broker (e2e/harness-broker.ts)");
  const response = await fixtureRequest("/__fixture/decisions");
  return response.json();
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

/** Clears the fake broker between rows, so a request one row seeded never reaches the next. A run
 *  whose server reads no fake broker started none, and has nothing to clear. */
export async function resetFakeBroker(): Promise<void> {
  if (!usesFakeBroker) return;
  await fixtureRequest("/__fixture/reset", {});
}
