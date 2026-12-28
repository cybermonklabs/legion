import { execFile } from "node:child_process";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { expect } from "@playwright/test";

import { databaseUrl } from "./psql";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));

const builtServer = fileURLToPath(new URL("../../envoy/dispatch-e2e", import.meta.url));

function serverBinary(): string {
  const given = process.env.DISPATCH_E2E_SERVER_BIN;
  if (given) return resolve(dispatchPackage, given);
  if (process.env.PLAYWRIGHT_BASE_URL) {
    throw new Error(
      "the stored-order judge runs the build of the server whose history it reads, and a " +
        "deployed run (PLAYWRIGHT_BASE_URL) names it in DISPATCH_E2E_SERVER_BIN"
    );
  }
  return builtServer;
}

interface StoredOrderRun {
  readonly code: number;
  readonly output: string;
}

function runStoredOrder(): Promise<StoredOrderRun> {
  const finished = Promise.withResolvers<StoredOrderRun>();
  execFile(
    serverBinary(),
    ["stored-order"],
    { env: { DATABASE_URL: databaseUrl(), PATH: process.env.PATH ?? "" } },
    (error, stdout, stderr) => {
      if (error !== null && typeof error.code !== "number") {
        finished.reject(error);
        return;
      }
      finished.resolve({ code: error === null ? 0 : Number(error.code), output: stdout + stderr });
    }
  );
  return finished.promise;
}

export async function expectStoredOrder(): Promise<void> {
  const { code, output } = await runStoredOrder();
  expect(code, `envoy-dispatch stored-order over the row's database:\n${output}`).toBe(0);
}
