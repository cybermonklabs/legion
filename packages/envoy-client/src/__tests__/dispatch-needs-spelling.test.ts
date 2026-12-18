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
      return Response.json(routeAnswer("POST /api/v1/issues", answer, 201), { status: 201 });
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

// `dispatch issue` is the one command that sends a dependency list: `issue-update` takes none, and
// `issue blocker add` and `remove` send `needs_add` and `needs_remove` (issue-blocker.test.ts).
const CREATE = ["issue", "--project", "DSP", "--title", "A waiting issue", "--force"];
const LINKS = ["--blocked-by", "DSP-2", "--blocked-by", "OTHER-3"];

test("issue sends needs alone", async () => {
  const result = await run([...CREATE, ...LINKS]);
  expect(result.code, result.stderr + result.stdout).toBe(0);
  const writes = requests.filter(({ method }) => method === "POST" || method === "PATCH");
  expect(writes).toHaveLength(1);
  expect(writes[0]?.body.needs).toEqual(["DSP-2", "OTHER-3"]);
  expect(writes[0]?.body).not.toHaveProperty("blocked_by");
});
