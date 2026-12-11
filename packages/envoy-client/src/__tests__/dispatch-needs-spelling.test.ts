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
  needs: [],
  duplicate_of: null,
  filed_from: null,
  repo: null,
  due_date: null,
  external_links: [],
};
const source = "dispatch://DSP-2/comment/11111111-2222-4333-8444-555555555555";
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const body = (text === "" ? {} : JSON.parse(text)) as Record<string, unknown>;
    requests.push({ method: request.method, path: pathname, body });
    if (request.method === "POST" && pathname === "/api/v1/issues") {
      return Response.json(routeAnswer("POST /api/v1/issues", { ...base, ...body }, 201), {
        status: 201,
      });
    }
    if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json({ ...base, artifacts: [] });
    }
    if (request.method === "PATCH" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json(routeAnswer("PATCH /api/v1/issues/{key}", { ...base, ...body }));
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
      stdout: (text) => { stdout += text; },
      stderr: (text) => { stderr += text; },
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
  test(`${command[0]} sends needs and the typed issue relations, never blocked_by`, async () => {
    const result = await run([
      ...command, "--needs", "DSP-2", "--needs", "OTHER-3",
      "--duplicate-of", "DSP-4", "--filed-from", source,
    ]);
    expect(result.code, result.stderr + result.stdout).toBe(0);
    const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
    expect(writes).toHaveLength(1);
    expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
    expect(writes[0]?.body.duplicate_of).toBe("DSP-4");
    expect(writes[0]?.body.filed_from).toBe(source);
    expect(requests.every(({ body }) => !Object.hasOwn(body, "blocked_by"))).toBe(true);
  });

  test(`${command[0]} refuses the retired flag before sending a request`, async () => {
    const result = await run([...command, "--blocked-by", "DSP-2"]);
    expect(result.code).toBe(2);
    expect(result.stderr + result.stdout).toContain("blocked-by");
    expect(requests).toEqual([]);
  });
}

test("issue-update clears dependencies and both single-valued issue relations", async () => {
  const result = await run([
    "issue-update", "--issue", "DSP-1", "--clear-needs", "--clear-duplicate-of", "--clear-filed-from",
  ]);
  expect(result.code, result.stderr + result.stdout).toBe(0);
  const body = requests.find(({ method }) => method === "PATCH")?.body;
  expect(body?.needs).toEqual([]);
  expect(body?.duplicate_of).toBeNull();
  expect(body?.filed_from).toBeNull();
  expect(Object.hasOwn(body ?? {}, "blocked_by")).toBe(false);
});
