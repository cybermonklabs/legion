/** The tagged actual-process driver owns this stack and its canonical 251-record corpus.
 * Both transports reach the same actual Dispatch Client.Pending reader.
 * The Inbox assertion runs the installed `dispatch` command the driver names, not the
 * repository entry.
 * This adapter starts no broker, issuer or Dispatch, and changes no normal harness fixture. */
import { readFileSync, writeFileSync } from "node:fs";
import { isAbsolute } from "node:path";

import type { SeededRequest } from "./real-broker";
import { test as base } from "./test";

interface PendingProcessInput {
  readonly driver: "hotreadsprocess";
  readonly control_url: string;
  readonly dispatch_url: string;
  readonly broker_url: string;
  /** The absolute path of the installed `dispatch` command that the driver built and verified:
   *  the shipped `bin/dispatch` wrapper, `../dist/dispatch.js` bundle and `../package.json`. */
  readonly dispatch_cli: string;
  /** The driver's PATH whose Bun identity it validated before startup.
   *  The CLI child's environment restores it even if Playwright's launcher changes PATH. */
  readonly dispatch_cli_path: string;
  readonly requests: readonly SeededRequest[];
}

function suppliedInput(): PendingProcessInput | undefined {
  const path = process.env.DISPATCH_E2E_PENDING_PROCESS_INPUT;
  if (path === undefined) return undefined;
  if (!isAbsolute(path) || process.env.DISPATCH_E2E_REUSE_SERVERS !== "1") {
    throw new Error("pending process input requires an absolute private file and reused servers");
  }
  const input = JSON.parse(readFileSync(path, "utf8")) as PendingProcessInput;
  const origin = new URL(input.control_url);
  if (
    input.driver !== "hotreadsprocess" ||
    origin.protocol !== "http:" ||
    origin.hostname !== "127.0.0.1" ||
    input.dispatch_url !== process.env.PLAYWRIGHT_BASE_URL ||
    input.broker_url !== process.env.DISPATCH_E2E_AGENT_SECRETS_URL ||
    typeof input.dispatch_cli !== "string" ||
    !isAbsolute(input.dispatch_cli) ||
    typeof input.dispatch_cli_path !== "string" ||
    input.dispatch_cli_path.length === 0 ||
    input.requests.length !== 251 ||
    new Set(input.requests.map((row) => row.record_id)).size !== 251 ||
    !input.requests.every(
      (row) =>
        row.request_id.length > 0 &&
        row.approve_url === `${input.broker_url}/approve/${row.record_id}`
    )
  ) {
    throw new Error("invalid owned pending-process corpus");
  }
  return input;
}

export const pendingProcess = suppliedInput();

// Only this named row takes the override. The default test and all other browser
// rows still run their ordinary automatic database/fake reset. Resetting here
// would destroy the live driver's project visibility and sign-in prerequisites.
export const pendingProcessTest =
  pendingProcess === undefined
    ? base
    : base.extend({
        // biome-ignore lint/correctness/noEmptyPattern: this fixture verifies its external owner.
        freshDatabase: async ({}, use) => {
          const owner = pendingProcess;
          if (owner === undefined) throw new Error("missing actual-process owner");
          const response = await fetch(`${owner.control_url}/__pending/identity`);
          const identity = (await response.json()) as {
            driver: string;
            owns_stack: boolean;
            broker_url: string;
            dispatch_url: string;
          };
          if (
            !response.ok ||
            identity.driver !== "hotreadsprocess" ||
            !identity.owns_stack ||
            identity.broker_url !== owner.broker_url ||
            identity.dispatch_url !== owner.dispatch_url
          ) {
            throw new Error("the pending browser row did not reach its live actual-process driver");
          }
          await use(undefined);
        },
      });

export async function pendingProcessTransport(transport: "fake" | "real"): Promise<void> {
  if (pendingProcess === undefined) throw new Error("no actual-process owner");
  const response = await fetch(`${pendingProcess.control_url}/__pending/transport`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ transport }),
  });
  if (!response.ok) throw new Error(`owned pending transport refused ${transport}`);
}

export interface PendingBrowserAssertion {
  readonly id: string;
  readonly verdict: "PASS" | "FAIL";
}

/** A required terminal event, written even when a measured assertion fails.
 * Missing assertions, a skip or a setup exception cannot be judged as a caught control. */
export function finishPendingProcess(
  assertions: readonly PendingBrowserAssertion[],
  completed: boolean
): void {
  const result = process.env.DISPATCH_E2E_PENDING_PROCESS_RESULT;
  if (pendingProcess === undefined) return;
  if (result === undefined || !isAbsolute(result)) {
    throw new Error("missing pending browser result path");
  }
  writeFileSync(
    result,
    JSON.stringify({
      verdict: !completed
        ? "UNKNOWN"
        : assertions.every((row) => row.verdict === "PASS")
          ? "PASS"
          : "FAIL",
      assertions,
    }),
    { mode: 0o600 }
  );
}
