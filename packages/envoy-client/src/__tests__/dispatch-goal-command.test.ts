import { afterAll, expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runArchitectCommand } from "../dispatch-architect-commands";
import type { RouteAnswer } from "../dispatch-http";

const keys = mkdtempSync(join(tmpdir(), "goal-command-"));
const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
writeFileSync(join(keys, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
afterAll(() => rmSync(keys, { recursive: true, force: true }));

const SPEC = "## Summary\n\nDeliver the widget.\n\n:::requirement{#r1}\n**R1.** It turns.\n:::\n";
const DOCUMENTS: Readonly<Record<string, unknown>> = {
  "/api/v1/issues/ACME-1": { primary_artifact_id: "spec" },
  "/api/v1/artifacts/spec": { slug: "spec" },
  "/api/v1/artifacts/spec/reviews": [
    { version: 2, state: "approved", actor: { kind: "user", id: "owner" } },
  ],
  "/api/v1/artifacts/spec/versions/2?blocks=true": {
    number: 2,
    markdown: SPEC,
    blocks: [{ id: "r1", type: "requirement", from: SPEC.indexOf(":::"), to: SPEC.length }],
  },
  "/api/v1/issues/ACME-1/artifacts/goal-check-md/text": {
    version: 1,
    markdown: "## Outcome\n\nOn the way.",
  },
};
const OPEN = {
  issues: {
    "ACME-1": {
      tree: "ACME-1",
      goal: {},
      tasks: Array.from({ length: 300 }, (_, at) => ({
        id: `task-${String(at).padStart(3, "0")}`,
        state: "running",
      })),
    },
    "ACME-2": { tree: "ACME-1" },
  },
};
const refusal = (status: number, body: Record<string, string>, headers = {}) =>
  Response.json(body, { status, headers });
const challenge = (nonce: string) =>
  refusal(401, { code: "USE_DPOP_NONCE", error: "sign it again" }, { "DPoP-Nonce": nonce });
const unknownKey = () => refusal(403, { code: "AGENT_KEY_UNKNOWN", error: "no agent holds it" });

async function goal(
  answers: readonly (() => Response)[],
  { argv = [], env = {} }: { argv?: string[]; env?: Record<string, string | undefined> } = {}
) {
  const sent: { method: string; url: string; proof: Record<string, unknown> }[] = [];
  const read: string[] = [];
  let at = 0;
  let out = "";
  let err = "";
  const code = await runArchitectCommand(
    "goal",
    ["goal", ...argv],
    {
      LEGION_DAEMON_URL: "http://daemon.test",
      LEGION_ISSUE: "ACME-1",
      AGENT_SECRETS_KEY_DIR: keys,
      ...env,
    },
    {
      stdout: (text) => {
        out += text;
      },
      stderr: (text) => {
        err += text;
      },
      documentId: async () => "",
      dispatch: async () => ({
        readRoute: async (path): Promise<RouteAnswer> => {
          read.push(path);
          if (!(path in DOCUMENTS)) throw new Error(`Dispatch has no ${path}`);
          return { status: 200, payload: DOCUMENTS[path] };
        },
      }),
      now: () => at,
      sleep: async (ms) => {
        at += ms;
      },
      fetchImpl: async (url, init) => {
        const claims = new Headers(init?.headers).get("DPoP")?.split(".")[1] ?? "";
        sent.push({
          method: init?.method ?? "GET",
          url: String(url),
          proof: JSON.parse(Buffer.from(claims, "base64url").toString()),
        });
        const answer = answers[Math.min(sent.length, answers.length) - 1];
        if (answer === undefined) throw new Error("no answer is left");
        return answer();
      },
    }
  );
  return { code, out, err, sent, read, at };
}

test("a root architect gets its goal context, and signs for the daemon's path with the daemon's nonce", async () => {
  const ran = await goal([() => challenge("n-1"), () => Response.json(OPEN)]);
  expect(ran).toMatchObject({ code: 0, err: "" });
  expect(ran.out).toStartWith("Legion runtime: goal context\n");
  for (const part of [
    "Spec: dispatch://ACME-1/artifact/spec@v2",
    "Deliver the widget.",
    "- r1: R1. It turns.",
    "- ACME-1/task-000: running; worker not working; never moved",
    "On the way.",
  ]) {
    expect(ran.out).toContain(part);
  }
  expect([...ran.out].length).toBeLessThanOrEqual(8_001);
  expect(ran.sent.map(({ method, url }) => `${method} ${url}`)).toEqual(
    Array(2).fill("GET http://daemon.test/legion/v1/state?view=goal")
  );
  expect(ran.sent.map(({ proof }) => [proof["htm"], proof["htu"], proof["nonce"]])).toEqual([
    ["GET", "http://daemon.test/legion/v1/state", undefined],
    ["GET", "http://daemon.test/legion/v1/state", "n-1"],
  ]);
});

test("the command that the goal context names prints the lines that it left out", async () => {
  const { out } = await goal([() => Response.json(OPEN)]);
  const [, count, command] =
    /(\d+) task lines left out: run `dispatch goal ([^`]+)`/.exec(out) ?? [];
  const argv = [...(command ?? "").matchAll(/"([^"]*)"|(\S+)/g)].map((word) => word[1] ?? word[2]);
  const rest = await goal([() => Response.json(OPEN)], { argv: argv as string[] });
  expect(rest).toMatchObject({ code: 0, err: "" });
  const lines = rest.out.trimEnd().split("\n");
  expect(lines).toHaveLength(Number(count));
  expect(lines.at(-1)).toStartWith("- ACME-1/task-299: running");
  expect(out).not.toContain(lines[0] ?? "");
});

test("an issue with no open goal prints nothing, and Dispatch is not read", async () => {
  for (const [state, issue] of [
    [{ issues: {} }, "ACME-1"],
    [OPEN, "ACME-2"],
  ] as const) {
    const ran = await goal([() => Response.json(state)], { env: { LEGION_ISSUE: issue } });
    expect(ran).toMatchObject({ code: 0, out: "", err: "", read: [] });
  }
});

test("plans and tasks that the daemon cannot read are named in the goal context with their cause", async () => {
  const ran = await goal([
    () => refusal(502, { error: "goal task state unavailable", reason: "Dispatch answered 500" }),
  ]);
  expect(ran.code).toBe(0);
  expect(ran.out).toContain(
    "Could not be read: goal task state unavailable: Dispatch answered 500"
  );
  expect(ran.out).toContain("Deliver the widget.");
});

test("a daemon that does not know the new process yet, or does not answer, is asked again for less than 20 seconds", async () => {
  const unreachable = () => {
    throw new Error("Unable to connect");
  };
  const known = await goal([
    unknownKey,
    () => refusal(403, { code: "AGENT_NOT_REGISTERED", error: "no session yet" }),
    () => refusal(503, { error: "state changed while reading" }),
    unreachable,
    () => Response.json(OPEN),
  ]);
  expect(known).toMatchObject({ code: 0, err: "", at: 4_000 });
  for (const [answer, says] of [
    [unknownKey, "no agent holds it (AGENT_KEY_UNKNOWN)"],
    [unreachable, "the Legion daemon gave no answer: Unable to connect"],
  ] as const) {
    const ran = await goal([answer]);
    expect(ran).toMatchObject({ code: 1, out: "", err: `dispatch goal: ${says}\n` });
    expect(ran.at).toBeLessThan(20_000);
    expect(ran.sent.length).toBeGreaterThan(10);
  }
});

test("another role's refusal, a wrong flag and a missing issue end the command at once", async () => {
  const refused = await goal([
    () => refusal(403, { code: "ARCHITECT_REQUIRED", error: "this agent is the tester" }),
  ]);
  expect(refused).toMatchObject({ code: 1, out: "", at: 0 });
  expect(refused.err).toContain("this agent is the tester (ARCHITECT_REQUIRED)");
  expect(refused.sent).toHaveLength(1);
  for (const [argv, says] of [
    [["--part", "plans"], "--part is tasks, headlines or unlinked"],
    [["--after", "r1"], "--after needs --part"],
  ] as const) {
    const wrong = await goal([() => Response.json(OPEN)], { argv: [...argv] });
    expect(wrong).toMatchObject({ code: 2, out: "", sent: [] });
    expect(wrong.err).toContain(says);
  }
  const nowhere = await goal([() => Response.json(OPEN)], { env: { LEGION_ISSUE: undefined } });
  expect(nowhere).toMatchObject({ code: 1, out: "", sent: [] });
  expect(nowhere.err).toContain("LEGION_ISSUE is not set");
});

test("a Dispatch that refuses a read ends the command with the reason", async () => {
  const other = { issues: { "ACME-9": { tree: "ACME-9", goal: {} } } };
  const ran = await goal([() => Response.json(other)], { env: { LEGION_ISSUE: "ACME-9" } });
  expect(ran).toMatchObject({ code: 1, out: "" });
  expect(ran.err).toContain("dispatch goal: Dispatch has no /api/v1/issues/ACME-9");
});
