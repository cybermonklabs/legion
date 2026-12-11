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
let dependencyAnswer: { needs?: string[]; blocked_by?: string[] } | undefined;

function serverAnswer(answer: Record<string, unknown>) {
  if (dependencyAnswer === undefined) return answer;
  // Set the dependency members after routeAnswer fills current-server defaults.
  const shaped = { ...answer };
  delete shaped.needs;
  delete shaped.blocked_by;
  return { ...shaped, ...dependencyAnswer };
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
      needs: body.needs ?? base.blocked_by,
      ...(body.project === undefined ? {} : { project: body.project }),
      ...(body.title === undefined ? {} : { title: body.title }),
      ...(body.needs === undefined ? {} : { blocked_by: body.needs }),
    };
    if (request.method === "POST" && pathname === "/api/v1/issues") {
      return Response.json(serverAnswer(routeAnswer("POST /api/v1/issues", answer, 201)), {
        status: 201,
      });
    }
    if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json(serverAnswer({ ...base, needs: [], artifacts: [] }));
    }
    if (request.method === "PATCH" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json(serverAnswer(routeAnswer("PATCH /api/v1/issues/{key}", answer)));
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
  dependencyAnswer = undefined;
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
  test(`${command[0]} sends needs alone`, async () => {
    const result = await run([...command, "--blocked-by", "DSP-2", "--blocked-by", "OTHER-3"]);
    expect(result.code, result.stderr + result.stdout).toBe(0);
    const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
    expect(writes).toHaveLength(1);
    expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
    expect(writes[0]?.body).not.toHaveProperty("blocked_by");
    if (command[0] === "issue-update") expect(result.stdout).toContain("blocked by DSP-2, OTHER-3");
  });

  for (const { name, members, waits } of [
    {
      name: "needs alone",
      members: { needs: ["DSP-2", "OTHER-3"] },
      waits: ["DSP-2", "OTHER-3"],
    },
    {
      name: "blocked_by alone",
      members: { blocked_by: ["DSP-2", "OTHER-3"] },
      waits: [],
    },
    {
      name: "both naming different issues",
      members: { needs: ["DSP-2", "OTHER-3"], blocked_by: ["DSP-9"] },
      waits: ["DSP-2", "OTHER-3"],
    },
  ]) {
    test(`${command[0]} reads needs without a blocked_by fallback: ${name}`, async () => {
      dependencyAnswer = members;
      const result = await run([...command, "--blocked-by", "DSP-2", "--blocked-by", "OTHER-3"]);
      expect(result.code, result.stderr + result.stdout).toBe(0);
      const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
      expect(writes).toHaveLength(1);
      expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
      expect(writes[0]?.body).not.toHaveProperty("blocked_by");
      if (command[0] === "issue-update") {
        expect(result.stdout).toContain(
          waits.length === 0 ? "blocked_by cleared" : `blocked by ${waits.join(", ")}`
        );
        if (waits.length === 0) expect(result.stdout).not.toContain("blocked by DSP-2, OTHER-3");
      }
      expect(result.stdout).not.toContain("DSP-9");
    });
  }
}

test("issue-update clears needs without sending blocked_by", async () => {
  const result = await run(["issue-update", "--issue", "DSP-1", "--clear-blocked-by"]);
  expect(result.code, result.stderr + result.stdout).toBe(0);
  const body = requests.find(({ method }) => method === "PATCH")?.body;
  expect(body?.needs).toEqual([]);
  expect(body).not.toHaveProperty("blocked_by");
  expect(result.stdout).toContain("blocked_by cleared");
});
