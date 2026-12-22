// `dispatch result` names the request of the work its Legion claim does now when its caller gives
// no --request-id, by asking the Legion daemon (resultRequest, INFRA-979 row 75): the flag always
// wins, and outside a Legion pane, on a refusal, an error, or an answer that is not a request id it
// names none, as before.

import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { resultRequest } from "../dispatch-commands/result-commands";

const step = "step/0ff864dd-db8d-5414-a33b-b9edaf2d05bd";
const servers: { stop(): void }[] = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop();
});

/** A Legion daemon that answers `GET /legion/v1/claims/request` with status and body, and keeps
 *  the bearer each call presented. */
function daemon(status: number, body: unknown): { url: string; bearers: (string | null)[] } {
  const bearers: (string | null)[] = [];
  const server = Bun.serve({
    port: 0,
    fetch(request) {
      bearers.push(request.headers.get("authorization"));
      if (new URL(request.url).pathname !== "/legion/v1/claims/request")
        return new Response(null, { status: 404 });
      return Response.json(body, { status });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, bearers };
}

test("with no --request-id the daemon's answer for the pane's boot token is the request", async () => {
  const legion = daemon(200, { requestId: step });
  expect(
    await resultRequest({}, { LEGION_DAEMON_URL: legion.url, LEGION_BOOT_TOKEN: "boot-1" }, fetch)
  ).toBe(step);
  expect(legion.bearers).toEqual(["Bearer boot-1"]);
});

test("the boot token is read from LEGION_BOOT_TOKEN_FILE where the pane names one", async () => {
  const legion = daemon(200, { requestId: step });
  const file = join(mkdtempSync(join(tmpdir(), "boot-")), "token");
  writeFileSync(file, "boot-from-file\n", { mode: 0o600 });
  expect(
    await resultRequest({}, { LEGION_DAEMON_URL: legion.url, LEGION_BOOT_TOKEN_FILE: file }, fetch)
  ).toBe(step);
  expect(legion.bearers).toEqual(["Bearer boot-from-file"]);
});

test("--request-id wins, and the daemon is not asked", async () => {
  const legion = daemon(200, { requestId: step });
  const given = "delivery/outbox:57";
  expect(
    await resultRequest(
      { request_id: given },
      { LEGION_DAEMON_URL: legion.url, LEGION_BOOT_TOKEN: "boot-1" },
      fetch
    )
  ).toBe(given);
  expect(legion.bearers).toEqual([]);
});

test("outside a Legion pane no request is named", async () => {
  expect(await resultRequest({}, {}, fetch)).toBeUndefined();
  expect(await resultRequest({}, { LEGION_BOOT_TOKEN: "boot-1" }, fetch)).toBeUndefined();
});

test("an answer that is no request id, names none, or is refused names no request", async () => {
  for (const [status, body] of [
    [200, { requestId: "not a request" }],
    [200, { requestId: "" }],
    [200, {}],
    [401, { requestId: step }],
  ] as const) {
    const legion = daemon(status, body);
    expect(
      await resultRequest({}, { LEGION_DAEMON_URL: legion.url, LEGION_BOOT_TOKEN: "boot-1" }, fetch)
    ).toBeUndefined();
  }
});

test("a daemon that cannot be reached names no request", async () => {
  expect(
    await resultRequest(
      {},
      { LEGION_DAEMON_URL: "http://127.0.0.1:9", LEGION_BOOT_TOKEN: "boot-1" },
      fetch
    )
  ).toBeUndefined();
});
