import { beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// The `dispatch` command's warning of a personal token's expiry (spec v6, R7, part 2). Dispatch
// names the expiry of the personal token a request presents on each answer, as
// `Dispatch-Token-Expires` (RFC 3339, UTC). A run whose token expires within 7 days, and has not
// expired, prints one line on standard error, in the spec's words, however many requests the run
// makes; a run whose token expires later, or whose answers name a past time, no time or no
// expiry at all, prints none and runs as it did. The line is a warning and never a refusal.
//
// Each row drives the real CLI through `runDispatchCli` with a fake Dispatch as its fetch and a
// clock the row names, and runs `dispatch open-asks`, which asks Dispatch twice: whoami, then the
// session's open asks.

const makeDirectory = temporaryDirectories("dispatch-token-expiry-warning");

/** The personal token each run presents. */
const TOKEN = fixtureSecret("dsp");

/** The time on the run's clock. */
const NOW = Date.parse("2026-12-02T12:00:00Z");

/** The header's name as Dispatch writes it, spelled here rather than imported, so a rename of the
 *  client's constant alone fails these rows. */
const HEADER = "Dispatch-Token-Expires";

/** An expiry 6 days ahead of `NOW`, with the microseconds Dispatch writes. */
const IN_SIX_DAYS = "2026-12-08T12:00:00.123456Z";

const WHOAMI = { kind: "agent", owner: "alice@example.com", service: null, scopes: ["person"] };

const NO_OPEN_ASKS = {
  session_id: "ses-1",
  as_of: "2026-12-02T12:00:00Z",
  opened_since: false,
  count: 0,
  waiting_on_human: 0,
  waiting_on_agent: 0,
  asks: [],
};

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory();
  resetAdviceMemory();
});

/** `dispatch open-asks` against a Dispatch whose every answer names `expires` as the token's
 *  expiry, or names none where it is undefined. */
async function openAsksNaming(expires: string | undefined): Promise<{
  code: number;
  stdout: string;
  stderr: string;
  requests: number;
}> {
  const headers: Record<string, string> = expires === undefined ? {} : { [HEADER]: expires };
  const dispatch = fakeDispatchFetch({
    handler: (call) => {
      if (call.url.pathname === "/api/v1/whoami") return Response.json(WHOAMI, { headers });
      if (call.url.pathname === "/api/v1/asks/open")
        return Response.json(NO_OPEN_ASKS, { headers });
      return Response.json(
        { code: "NOT_FOUND", error: call.url.pathname },
        { status: 404, headers }
      );
    },
  });
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    ["open-asks"],
    {
      HOME: stateDir,
      DISPATCH_URL: "http://dispatch.test",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => "",
      cwd: stateDir,
      fetchImpl: dispatch.fetchImpl,
      now: () => NOW,
    }
  );
  return { code, stdout, stderr, requests: dispatch.calls.length };
}

/** Every line of `text` that names a personal token's expiry. */
function expiryLines(text: string): string[] {
  return text.split("\n").filter((line) => line.includes("personal token expires"));
}

describe("the dispatch command warns in a personal token's last 7 days", () => {
  test("a run of two requests whose token expires in 6 days prints the warning once, on standard error", async () => {
    const run = await openAsksNaming(IN_SIX_DAYS);
    expect(run.code).toBe(0);
    expect(run.requests).toBeGreaterThanOrEqual(2);
    expect(expiryLines(run.stderr)).toEqual([
      "dispatch: warning: this personal token expires at 2026-12-08T12:00:00.123456Z; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.",
    ]);
    expect(expiryLines(run.stdout)).toEqual([]);
    expect(cliRefusals(run.stderr)).toEqual([]);
  });

  test.each([
    ["expires in 8 days", "2026-12-10T12:00:00Z"],
    ["expired a day ago", "2026-12-01T12:00:00Z"],
    ["expires now", "2026-12-02T12:00:00Z"],
    ["names no time", "next Tuesday"],
    ["names a date with no time", "2026-12-08"],
    ["names no expiry", undefined],
  ] as const)("a run whose token %s prints no warning and runs as before", async (_, expires) => {
    const run = await openAsksNaming(expires);
    expect(run.code).toBe(0);
    expect(run.requests).toBeGreaterThanOrEqual(2);
    expect(expiryLines(run.stderr)).toEqual([]);
    expect(expiryLines(run.stdout)).toEqual([]);
  });
});
