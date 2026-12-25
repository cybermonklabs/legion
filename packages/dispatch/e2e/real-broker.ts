import { execFile } from "node:child_process";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { harnessPorts } from "./harness-ports";

const execFileAsync = promisify(execFile);

export const realBrokerOrigin = () => `http://127.0.0.1:${harnessPorts().realBroker.port}`;
export const devIssuerOrigin = () => `http://127.0.0.1:${harnessPorts().devIssuer.port}`;

export const aliceBrokerLogin = "alice@example.com";
export const bobBrokerLogin = "bob@example.com";
export const aliceSecret = "ALICE_DEPLOY_KEY";

function requestseedPath(): string {
  const given = process.env.DISPATCH_E2E_BROKER_BIN_DIR ?? "";
  if (given !== "") return resolve(given, "requestseed");
  return join(
    fileURLToPath(new URL("../../envoy/out/dispatch-e2e-broker", import.meta.url)),
    "requestseed"
  );
}

export interface SeededRequest {
  readonly request_id: string;
  readonly record_id: string;
  readonly approve_url: string;
}

export interface SeededRequestState {
  readonly request_id: string;
  readonly state: string;
  readonly grant_id: string | null;
}

async function requestSeed(
  command: "ask" | "state" | "withdraw",
  options: readonly string[]
): Promise<string> {
  const { stdout } = await execFileAsync(requestseedPath(), [
    command,
    "--broker",
    realBrokerOrigin(),
    ...options,
  ]);
  return stdout;
}

function printedRequests(printed: string): readonly unknown[] {
  const parsed: unknown = JSON.parse(printed);
  if (parsed && typeof parsed === "object" && "requests" in parsed) {
    const { requests } = parsed;
    if (Array.isArray(requests)) return requests;
  }
  throw new Error(`requestseed printed no requests: ${printed}`);
}

function field(row: unknown, name: string): string | null {
  const value: unknown =
    row && typeof row === "object" ? Object.getOwnPropertyDescriptor(row, name)?.value : undefined;
  if (typeof value === "string" || value === null) return value;
  throw new Error(
    `requestseed printed a request whose ${name} is not a string: ${JSON.stringify(row)}`
  );
}

function stringField(row: unknown, name: string): string {
  const value = field(row, name);
  if (value === null) throw new Error(`requestseed printed a request with no ${name}`);
  return value;
}

export async function seedPendingRequests(
  state: string,
  secret: string,
  count = 1
): Promise<readonly SeededRequest[]> {
  const options = ["--issuer", devIssuerOrigin(), "--state", state, "--secret", secret];
  const printed = await requestSeed("ask", [...options, "--count", String(count)]);
  return printedRequests(printed).map((row) => ({
    approve_url: stringField(row, "approve_url"),
    record_id: stringField(row, "record_id"),
    request_id: stringField(row, "request_id"),
  }));
}

export async function seededRequestStates(state: string): Promise<readonly SeededRequestState[]> {
  const printed = await requestSeed("state", ["--state", state]);
  return printedRequests(printed).map((row) => ({
    grant_id: field(row, "grant_id"),
    request_id: stringField(row, "request_id"),
    state: stringField(row, "state"),
  }));
}

export async function withdrawSeededRequests(state: string): Promise<void> {
  await requestSeed("withdraw", ["--state", state]);
}

export async function queueSignIn(email: string): Promise<void> {
  const response = await fetch(`${devIssuerOrigin()}/_dev/sign-in-as`, {
    body: JSON.stringify({
      email,
      email_verified: true,
      hd: email.slice(email.indexOf("@") + 1),
      sub: email,
    }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
  if (response.status !== 204) {
    throw new Error(`dev issuer /_dev/sign-in-as ${email}: ${response.status}`);
  }
}
