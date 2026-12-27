import { describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor, routeAnswer } from "../../test/route-answers";
import { forgetBrokerClients } from "../broker-credential";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { brokerStandIns } from "./broker-stand-ins";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const { tempDir, stubBroker } = brokerStandIns("dispatch-pod-children");

const DISPATCH_URL = "http://dispatch.test";
const LISTENER_URL = "http://listener.test";
const SESSION = WHOAMI_NO_CUT.session;
const UPLOAD = "POST /api/v1/issues/{key}/artifacts";
const TOKEN = JSON.stringify({ document: `sha256:${"a".repeat(64)}` });
const TOKEN_COMMAND = "printf listener-token";

const NOTES = {
  id: "doc-notes",
  issue_key: "DSP-1",
  project: "DSP",
  session_id: null,
  ref_key: "DSP-1",
  slug: "notes-md",
  name: "notes.md",
  kind: "doc",
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-12-01T00:00:00Z",
  versions: [
    {
      number: 1,
      named: false,
      summary: null,
      authors: [{ kind: "session", id: "ses-0" }],
      created_at: "2026-12-01T00:00:00Z",
      size: 8,
      mime: "text/markdown",
    },
  ],
};

const ANSWERS: Readonly<Record<string, (call: FakeDispatchCall) => Response>> = {
  "GET /api/v1/whoami": () => Response.json(WHOAMI_NO_CUT),
  "GET /api/v1/issues/DSP-1": () =>
    Response.json(
      routeAnswer("GET /api/v1/issues/{key}", {
        key: "DSP-1",
        title: "Book a verification run",
        artifacts: [NOTES],
      })
    ),
  "GET /api/v1/issues/DSP-1/artifacts": () => Response.json([NOTES]),
  "POST /api/v1/markdown/round-trip": (call) => {
    const sent: unknown = JSON.parse(call.body);
    const markdown =
      typeof sent === "object" && sent !== null && "markdown" in sent ? sent.markdown : undefined;
    return Response.json({ markdown });
  },
  "POST /api/v1/issues/DSP-1/artifacts": () =>
    Response.json(routeAnswer(UPLOAD, { artifact: NOTES, version: NOTES.versions[0] }, 201), {
      status: 201,
    }),
  "POST /api/v1/artifacts/doc-notes/edits": () =>
    Response.json(
      routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1, version: { number: 2 } })
    ),
};

function answer(call: FakeDispatchCall): Response {
  const route = `${call.method} ${call.url.pathname}`;
  const given = ANSWERS[route];
  if (given !== undefined) return given(call);
  const least = leastAnswerFor(call.method, call.url.pathname);
  return least === undefined
    ? Response.json({ code: "NOT_FOUND", error: route }, { status: 404 })
    : Response.json(least.body, { status: least.status });
}

function podEnvironment(home: string): Record<string, string> {
  const agent = join(home, ".omp", "profiles", "legion", "agent");
  mkdirSync(agent, { recursive: true });
  const projected = join(home, "projected-token");
  writeFileSync(projected, `${fixtureSecret("proj")}\n`);
  const listenerToken = join(home, "listener-token");
  writeFileSync(listenerToken, `${fixtureSecret("envoy")}\n`);
  return {
    HOME: home,
    OMP_PROFILE: "legion",
    PI_CODING_AGENT_DIR: agent,
    ENVOY_CONFIG_FILE: join(agent, "envoy.json"),
    ENVOY_URL: LISTENER_URL,
    ENVOY_TOKEN_FILE: listenerToken,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: SESSION,
    DISPATCH_URL,
    DISPATCH_STATE_DIR: join(home, "state"),
    DISPATCH_TOKEN_BROKER: "1",
    AGENT_SECRETS_URL: stubBroker(3600).url,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
    LEGION_ISSUE: "DSP-1",
  };
}

function deadlineAt(): string {
  return String(Date.now() + 60_000);
}

function bookingCalls(): readonly (readonly string[])[] {
  return [
    [
      "artifact",
      "--issue",
      "DSP-1",
      "--name",
      "notes.md",
      "--content",
      "# Notes\n\nBooked.\n",
      "--force",
      "--precondition-json",
      TOKEN,
      "--deadline-at",
      deadlineAt(),
    ],
    [
      "doc-edit",
      "--issue",
      "DSP-1",
      "--artifact",
      "notes-md",
      "--ops-json",
      JSON.stringify([{ op: "insert", after: "end", markdown: "Booked again." }]),
      "--precondition-json",
      TOKEN,
      "--deadline-at",
      deadlineAt(),
    ],
    [
      "comment",
      "--issue",
      "DSP-1",
      "--body",
      "Over to you.",
      "--idempotency-key",
      "recovery.DSP-1.tell-once",
      "--deadline-at",
      deadlineAt(),
    ],
    ["read", "--issue", "DSP-1", "--deadline-at", deadlineAt()],
  ];
}

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly calls: readonly FakeDispatchCall[];
}

async function run(argv: readonly string[], env: Record<string, string>): Promise<Ran> {
  forgetBrokerClients();
  resetAdviceMemory();
  const dispatch = fakeDispatchFetch({ handler: answer });
  let stdout = "";
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: () => {},
    readText: () => {
      throw new Error("no file is read");
    },
    cwd: env.HOME ?? "/",
    fetchImpl: keyedLayer(dispatch.fetchImpl) as typeof fetch,
  });
  return { code, stdout, calls: dispatch.calls };
}

function argvOf(first: unknown): string[] {
  const argv = typeof first === "object" && first !== null && "cmd" in first ? first.cmd : first;
  return Array.isArray(argv) ? argv.map(String) : [];
}

async function withNoChildren<T>(
  body: () => Promise<T>
): Promise<{ readonly result: T; readonly started: readonly string[][] }> {
  const started: string[][] = [];
  const refuse = (first: unknown): never => {
    started.push(argvOf(first));
    throw new Error("this test starts no process");
  };
  const spawn = spyOn(Bun, "spawn").mockImplementation(refuse as unknown as typeof Bun.spawn);
  const spawnSync = spyOn(Bun, "spawnSync").mockImplementation(
    refuse as unknown as typeof Bun.spawnSync
  );
  try {
    return { result: await body(), started };
  } finally {
    spawn.mockRestore();
    spawnSync.mockRestore();
  }
}

describe("dispatch in a Legion issue pod", () => {
  test("the booking and tell-once calls, and their reads, ask for no child process", async () => {
    const env = podEnvironment(tempDir());
    const calls = bookingCalls();
    const { result, started } = await withNoChildren(async () => {
      const ran: Ran[] = [];
      for (const argv of calls) ran.push(await run(argv, env));
      return ran;
    });
    for (const [index, ran] of result.entries()) {
      expect(ran.code, `${calls[index]?.[0]}: ${ran.stdout}`).toBe(0);
    }
    expect(started).toEqual([]);
    const comment = result[2];
    expect(comment?.calls.some((call) => call.url.origin === LISTENER_URL)).toBe(true);
    const posted = comment?.calls.find(
      (call) => call.method === "POST" && call.url.pathname === "/api/v1/issues/DSP-1/comments"
    );
    expect(posted, comment?.stdout).toBeDefined();
    const origin = JSON.parse(posted?.body ?? "{}").actor?.origin;
    expect(origin).toMatchObject({ host: "omp" });
    expect(origin).not.toHaveProperty("tmux");
  });

  test("TMUX_PANE set has the origin lookup ask for tmux", async () => {
    const env = {
      ...podEnvironment(tempDir()),
      TMUX: "/tmp/tmux-1000/default,4242,0",
      TMUX_PANE: "%7",
    };
    const { started } = await withNoChildren(() => run(bookingCalls()[2] ?? [], env));
    expect(started.map((argv) => basename(argv[0] ?? ""))).toContain("tmux");
  });

  test("a bare-number LEGION_ISSUE and a call that names no owner have the owner lookup ask for jj, then git", async () => {
    const env = { ...podEnvironment(tempDir()), LEGION_ISSUE: "42" };
    const { started } = await withNoChildren(() =>
      run(["comment", "--body", "Over to you.", "--deadline-at", deadlineAt()], env)
    );
    expect(started.map(([program = "", ...args]) => [basename(program), ...args])).toEqual([
      ["jj", "git", "remote", "list"],
      ["git", "remote", "get-url", "origin"],
    ]);
  });

  test("an envoy.json ! token command for the listener is started for the subscription read", async () => {
    const { ENVOY_TOKEN_FILE: _file, ...env } = podEnvironment(tempDir());
    writeFileSync(
      env.ENVOY_CONFIG_FILE ?? "",
      JSON.stringify({ envoy: { token: `!${TOKEN_COMMAND}` } })
    );
    const { started } = await withNoChildren(() => run(bookingCalls()[2] ?? [], env));
    expect(started.some((argv) => argv.includes(TOKEN_COMMAND))).toBe(true);
  });
});
