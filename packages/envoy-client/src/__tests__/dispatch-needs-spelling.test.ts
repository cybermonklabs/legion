import { afterAll, beforeEach, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-needs-spelling");
const token = fixtureSecret("dsp");
const requests: { method: string; path: string; body: Record<string, unknown> }[] = [];
const base = {
  key: "DSP-1",
  title: "A waiting issue",
  status: "triage",
  labels: [],
  parent: null,
  blocked_by: [],
  repo: null,
  due_date: null,
  external_links: [],
};
let olderReads = false;
let olderWrites = false;

function serverAnswer(answer: Record<string, unknown>, older: boolean) {
  if (!older) return answer;
  // Omit needs after routeAnswer has filled current-server defaults so the test exercises a real
  // earlier server shape rather than a stub that still echoes needs.
  const legacy = { ...answer };
  delete legacy.needs;
  return legacy;
}

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const body = (text === "" ? {} : JSON.parse(text)) as Record<string, unknown>;
    requests.push({ method: request.method, path: pathname, body });
    const answer: Record<string, unknown> = {
      ...base,
      needs: body.blocked_by ?? base.blocked_by,
      ...(body.project === undefined ? {} : { project: body.project }),
      ...(body.title === undefined ? {} : { title: body.title }),
      ...(body.blocked_by === undefined ? {} : { blocked_by: body.blocked_by }),
    };
    if (request.method === "POST" && pathname === "/api/v1/issues") {
      return Response.json(
        serverAnswer(routeAnswer("POST /api/v1/issues", answer, 201), olderWrites),
        {
          status: 201,
        }
      );
    }
    if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json(serverAnswer({ ...base, needs: [], artifacts: [] }, olderReads));
    }
    if (request.method === "PATCH" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json(
        serverAnswer(routeAnswer("PATCH /api/v1/issues/{key}", answer), olderWrites)
      );
    }
    if (pathname === "/api/v1/projects/DSP/architecture-sources") return Response.json([]);
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});
afterAll(() => server.stop(true));

let stateDirectory = "";
beforeEach(() => {
  stateDirectory = makeDirectory();
  requests.length = 0;
  olderReads = false;
  olderWrites = false;
  resetAdviceMemory();
});

async function run(argv: readonly string[]) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDirectory,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: token,
      DISPATCH_STATE_DIR: stateDirectory,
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
      cwd: stateDirectory,
    }
  );
  return { code, stdout, stderr };
}

const commands = [
  ["issue", "--project", "DSP", "--title", "A waiting issue", "--force"],
  ["issue-update", "--issue", "DSP-1"],
] as const;

for (const command of commands) {
  test(`${command[0]} sends equal needs and blocked_by lists`, async () => {
    const result = await run([...command, "--blocked-by", "DSP-2", "--blocked-by", "OTHER-3"]);
    expect(result.code, result.stderr + result.stdout).toBe(0);
    const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
    expect(writes).toHaveLength(1);
    expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
    expect(writes[0]?.body.blocked_by).toEqual(writes[0]?.body.needs);
    if (command[0] === "issue-update") expect(result.stdout).toContain("blocked by DSP-2, OTHER-3");
  });

  test(`${command[0]} still sends equal dependency lists and reads blocked_by from an earlier server`, async () => {
    olderReads = olderWrites = true;
    const result = await run([...command, "--blocked-by", "DSP-2", "--blocked-by", "OTHER-3"]);
    expect(result.code, result.stderr + result.stdout).toBe(0);
    const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
    expect(writes).toHaveLength(1);
    expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
    expect(writes[0]?.body.blocked_by).toEqual(writes[0]?.body.needs);
    if (command[0] === "issue-update") expect(result.stdout).toContain("blocked by DSP-2, OTHER-3");
    // The key is the answer's alone: the create's request names none, so the line shows the
    // command read an answer that carries blocked_by and no needs.
    if (command[0] === "issue") expect(result.stdout).toContain("DSP-1: A waiting issue");
  });
}

test("issue-update clears both dependency spellings", async () => {
  const result = await run(["issue-update", "--issue", "DSP-1", "--clear-blocked-by"]);
  expect(result.code, result.stderr + result.stdout).toBe(0);
  const body = requests.find(({ method }) => method === "PATCH")?.body;
  expect(body?.needs).toEqual([]);
  expect(body?.blocked_by).toEqual([]);
  expect(result.stdout).toContain("blocked_by cleared");
});

const source = "dispatch://DSP-2/comment/11111111-2222-4333-8444-555555555555";
for (const [label, argv] of [
  ["issue --duplicate-of", [...commands[0], "--duplicate-of", "DSP-4"]],
  ["issue --filed-from", [...commands[0], "--filed-from", source]],
  ["issue-update --duplicate-of", [...commands[1], "--duplicate-of", "DSP-4"]],
  ["issue-update --clear-duplicate-of", [...commands[1], "--clear-duplicate-of"]],
  ["issue-update --filed-from", [...commands[1], "--filed-from", source]],
  ["issue-update --clear-filed-from", [...commands[1], "--clear-filed-from"]],
] as const) {
  test(`${label} is refused before any HTTP request`, async () => {
    const result = await run(argv);
    expect(result.code, result.stderr + result.stdout).not.toBe(0);
    expect(requests).toHaveLength(0);
  });
}
