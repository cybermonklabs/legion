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

const makeDirectory = temporaryDirectories("dispatch-token-expiry-warning");

const TOKEN = fixtureSecret("dsp");

const NOW = Date.parse("2026-12-02T12:00:00Z");

const HEADER = "Dispatch-Token-Expires";

const IN_SIX_DAYS = "2026-12-08T12:00:00.123456Z";

const WARNING_IN_SIX_DAYS =
  "dispatch: warning: this personal token expires at 2026-12-08T12:00:00.123456Z; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.";

const SESSION = "ses-1";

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

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly calls: readonly FakeDispatchCall[];
  readonly stateKept: boolean;
}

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
      if (route === "POST /api/v2/markdown-round-trips") {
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
    const run = await runNaming(argv, IN_SIX_DAYS, { DISPATCH_SESSION_ID: SESSION });
    expect(run.code, run.stdout).toBe(0);
    expect(run.calls.map(({ method, url }) => `${method} ${url.pathname}`)).toEqual([
      "POST /api/v2/markdown-round-trips",
    ]);
    expect(JSON.parse(run.stdout)).toEqual({
      issue: "DSP-1",
      name: "fresh.md",
      content: "# Fresh\n",
    });
    expect(expiryLines(run.stderr)).toEqual([WARNING_IN_SIX_DAYS]);
  });
});
