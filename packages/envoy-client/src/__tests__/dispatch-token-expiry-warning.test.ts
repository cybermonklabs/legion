import { beforeEach, describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor } from "../../test/route-answers";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// The `dispatch` command's warning of a personal token's expiry. Dispatch names the expiry of the
// personal token a request presents on each answer, as `Dispatch-Token-Expires` (RFC 3339, UTC).
// A run whose token expires within 7 days, and has not expired, prints one line on standard
// error, however many requests the run makes; a run whose token expires later, or whose answers
// name a past time, no time or no expiry at all, prints none and runs as it did. The line is a
// warning and never a refusal.
//
// Each row drives the real CLI through `runDispatchCli` with a fake Dispatch as its fetch and a
// clock the row names. Most run `dispatch open-asks` under a host, which asks Dispatch twice:
// whoami, then the session's open asks. Two run with no host, as a program a timer starts runs a
// command (`dispatch-hostless.test.ts`): a read command and a dry run, each of which builds a
// Dispatch client of its own, so each is a path the warning must reach on its own.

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

/** The warning a run whose token expires `IN_SIX_DAYS` prints. */
const WARNING_IN_SIX_DAYS =
  "dispatch: warning: this personal token expires at 2026-12-08T12:00:00.123456Z; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.";

/** The session the runs act as. */
const SESSION = "ses-1";

/** The environment of a run under a host: omp's session `SESSION`. */
const HOSTED = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: SESSION };

const WHOAMI = { kind: "agent", owner: "alice@example.com", service: null, scopes: ["person"] };

const NO_OPEN_ASKS = {
  session_id: SESSION,
  as_of: "2026-12-02T12:00:00Z",
  opened_since: false,
  count: 0,
  waiting_on_human: 0,
  waiting_on_agent: 0,
  asks: [],
};

beforeEach(() => {
  resetAdviceMemory();
});

/** What one `dispatch` run printed and exited with, the requests Dispatch was given, and whether
 *  the run kept any session's state. */
interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly calls: readonly FakeDispatchCall[];
  readonly stateKept: boolean;
}

/**
 * `dispatch <argv>`, presenting the personal token as DISPATCH_TOKEN, with `environment` (a run
 * under a host where it is not given) laid over it, against a Dispatch whose every answer names
 * `expires` as the token's expiry, or names none where it is undefined. Dispatch answers whoami,
 * the session's open asks and a Markdown round trip, which keeps the text it is sent, and every
 * other route its OpenAPI document declares with that route's least answer (`leastAnswerFor`),
 * all behind its keyed layer (`keyedLayer`), so a keyed request's answer names its key back.
 * DISPATCH_STATE_DIR names a directory no run has made, so a run that keeps a session's state
 * makes it.
 */
async function runNaming(
  argv: readonly string[],
  expires: string | undefined,
  environment: Readonly<Record<string, string>> = HOSTED
): Promise<Ran> {
  const headers: Record<string, string> = expires === undefined ? {} : { [HEADER]: expires };
  const dispatch = fakeDispatchFetch({
    handler: (call) => {
      const route = `${call.method} ${call.url.pathname}`;
      if (route === "GET /api/v1/whoami") return Response.json(WHOAMI, { headers });
      if (route === "GET /api/v1/asks/open") return Response.json(NO_OPEN_ASKS, { headers });
      if (route === "POST /api/v1/markdown/round-trip") {
        const { markdown } = JSON.parse(call.body) as { markdown: unknown };
        return Response.json({ markdown }, { headers });
      }
      const least = leastAnswerFor(call.method, call.url.pathname);
      if (least === undefined) {
        return Response.json(
          { code: "NOT_FOUND", error: call.url.pathname },
          { status: 404, headers }
        );
      }
      return Response.json(least.body, { status: least.status, headers });
    },
  });
  const home = makeDirectory();
  const stateDir = join(home, "state");
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: home,
      DISPATCH_URL: "http://dispatch.test",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      ...environment,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => "",
      cwd: home,
      fetchImpl: keyedLayer(dispatch.fetchImpl) as typeof fetch,
      now: () => NOW,
    }
  );
  return { code, stdout, stderr, calls: [...dispatch.calls], stateKept: existsSync(stateDir) };
}

/** Every line of `text` that names a personal token's expiry. */
function expiryLines(text: string): string[] {
  return text.split("\n").filter((line) => line.includes("personal token expires"));
}

describe("the dispatch command warns in a personal token's last 7 days", () => {
  test("a run of two requests whose token expires in 6 days prints the warning once, on standard error", async () => {
    const run = await runNaming(["open-asks"], IN_SIX_DAYS);
    expect(run.code).toBe(0);
    expect(run.calls.length).toBeGreaterThanOrEqual(2);
    expect(expiryLines(run.stderr)).toEqual([WARNING_IN_SIX_DAYS]);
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
    const run = await runNaming(["open-asks"], expires);
    expect(run.code).toBe(0);
    expect(run.calls.length).toBeGreaterThanOrEqual(2);
    expect(expiryLines(run.stderr)).toEqual([]);
    expect(expiryLines(run.stdout)).toEqual([]);
  });

  test("a hostless read command (dispatch search) whose token expires in 6 days prints the warning once, on standard error", async () => {
    const run = await runNaming(["search", "--query", "astrolabe"], IN_SIX_DAYS, {});
    expect(run.code, run.stdout).toBe(0);
    expect(run.calls.length).toBeGreaterThan(0);
    for (const call of run.calls) {
      expect(call.headers.get("Authorization")).toBe(`Bearer ${TOKEN}`);
    }
    expect(expiryLines(run.stderr)).toEqual([WARNING_IN_SIX_DAYS]);
    expect(expiryLines(run.stdout)).toEqual([]);
    // With no host the command keeps no session's state.
    expect(run.stateKept).toBe(false);
  });

  test("a hostless dry run (dispatch artifact --dry-run) whose token expires in 6 days prints the warning once, on standard error, and its JSON alone on standard output", async () => {
    const argv = [
      "artifact",
      "--issue",
      "DSP-1",
      "--name",
      "fresh.md",
      "--content",
      "# Fresh\n",
      "--dry-run",
    ];
    // With no host a write, and so its dry run, acts as the session DISPATCH_SESSION_ID names.
    const run = await runNaming(argv, IN_SIX_DAYS, { DISPATCH_SESSION_ID: SESSION });
    expect(run.code, run.stdout).toBe(0);
    expect(run.calls.map(({ method, url }) => `${method} ${url.pathname}`)).toEqual([
      "POST /api/v1/markdown/round-trip",
    ]);
    expect(JSON.parse(run.stdout)).toEqual({
      issue: "DSP-1",
      name: "fresh.md",
      content: "# Fresh\n",
    });
    expect(expiryLines(run.stderr)).toEqual([WARNING_IN_SIX_DAYS]);
  });
});
