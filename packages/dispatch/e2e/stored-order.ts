/** The stored-order judge a row ends with: `envoy-dispatch stored-order`
 *  (`packages/envoy/cmd/dispatch/README.md`, "stored-order") over the row's own database, which
 *  folds every document's stored updates in version order and fails where they do not give
 *  each stored class and each version's markdown. A row that writes a live document through a
 *  browser ends with it, so a write its settlement stored out of order fails the row that made
 *  it (INFRA-4848's plan, section 6; the check `c-stored-readings`).
 *
 *  It runs the server binary the harness runs (`e2e/run-server.sh`): the build
 *  `DISPATCH_E2E_SERVER_BIN` names, read against `packages/dispatch` as `run-server.sh` reads it
 *  against the directory the harness starts it in, else the one that script builds into
 *  `packages/envoy/dispatch-e2e`. The check holds only for the renderer that wrote the history it
 *  reads, so a deployed run (`PLAYWRIGHT_BASE_URL`), whose server is no build of this harness,
 *  names its server's build in `DISPATCH_E2E_SERVER_BIN` or the judge fails saying so. The
 *  database is the one every SQL of the run writes to (`databaseUrl`, `e2e/psql.ts`), which the
 *  reset empties before each row, so the check reads the documents of this row alone. Its one
 *  input reaches it through the environment, never its arguments: a `DATABASE_URL` can hold a
 *  password, and a process's arguments are in the process list for any user of the machine. */
import { execFile } from "node:child_process";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { expect } from "@playwright/test";

import { databaseUrl } from "./psql";

/** `packages/dispatch`, the directory `e2e/harness-start.ts` starts `run-server.sh` in. */
const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));

/** The binary `run-server.sh` builds when no `DISPATCH_E2E_SERVER_BIN` names one. */
const builtServer = fileURLToPath(new URL("../../envoy/dispatch-e2e", import.meta.url));

/** The server binary of this run, which the judge runs as `stored-order`. */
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

/** What one run of the check ended with: its exit status and what it printed, which names counts,
 *  classes, versions, md5s and lengths and never a document's text. */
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
      // A non-zero exit is the check's verdict and is read below; an error with no exit status
      // is a binary that did not run, which fails the row as itself.
      if (error !== null && typeof error.code !== "number") {
        finished.reject(error);
        return;
      }
      finished.resolve({ code: error === null ? 0 : Number(error.code), output: stdout + stderr });
    }
  );
  return finished.promise;
}

/** Fails the row unless `stored-order` over the row's database exits 0: every document whose
 *  stored history it compared replays to each of its versions, and it compared at least one. */
export async function expectStoredOrder(): Promise<void> {
  const { code, output } = await runStoredOrder();
  expect(code, `envoy-dispatch stored-order over the row's database:\n${output}`).toBe(0);
}
