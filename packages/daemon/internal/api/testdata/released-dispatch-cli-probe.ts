// Runs the RELEASED v35.2.2 `dispatch` command itself and records every HTTP request it makes,
// so that what the retained session's own command sends is measured rather than assumed.
// The module path is the extracted release, chosen at run time, never this checkout's source.

const tree = process.env.RELEASED_TREE;
const argvRaw = process.env.PROBE_ARGV;
if (tree === undefined || argvRaw === undefined) {
  console.error("RELEASED_TREE and PROBE_ARGV are required");
  process.exit(2);
}
const argv = JSON.parse(argvRaw) as string[];
const issueKey = process.env.PROBE_ISSUE ?? "BRK-2";
const issueStatus = process.env.PROBE_STATUS ?? "backlog";

const cli = await import(`${tree}/packages/envoy-client/src/dispatch-cli.ts`);

const sent: { method: string; path: string; body: unknown }[] = [];

const storedIssue = {
  key: issueKey,
  project: issueKey.split("-")[0],
  number: Number(issueKey.split("-")[1] ?? 2),
  title: "A child that has not started",
  status: issueStatus,
  priority: null,
  resolved_priority: null,
  priority_from: null,
  rank: "W",
  labels: ["legion"],
  parent: "BRK-1",
  blocked_by: [],
  needs: [],
  advances: [],
  advances_revision: 0,
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  external_links: [],
  route: null,
  repo: null,
  resolved_repo: null,
  due_date: null,
  created_by: { kind: "user", id: "alice", proven: true },
  created_at: "2026-12-26T00:00:00Z",
  updated_at: "2026-12-26T00:00:00Z",
  closed_at: null,
  primary_artifact_id: null,
  verification_artifact_id: null,
  plan_artifact_id: null,
  decisions_artifact_id: null,
  rank_revision: 0,
  last_seq: 4,
};

const recording: typeof fetch = Object.assign(
  async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = new URL(String(input));
    const method = init?.method ?? "GET";
    let body: unknown = null;
    if (typeof init?.body === "string") {
      try {
        body = JSON.parse(init.body);
      } catch {
        body = init.body;
      }
    }
    const headers = new Headers(init?.headers ?? {});
    sent.push({ method, path: url.pathname + url.search, body });
    const answer = method === "GET" ? storedIssue : { ...storedIssue, status: "todo", last_seq: 5 };
    const out = new Headers({ "Content-Type": "application/json" });
    // Dispatch names a keyed write's key back on its answer, and the released command reads an
    // answer that does not as a gateway page rather than Dispatch's own.
    const key = headers.get("Idempotency-Key");
    if (key !== null) out.set("Idempotency-Key", key);
    return new Response(JSON.stringify(answer), { status: 200, headers: out });
  },
  { preconnect: fetch.preconnect }
);

let out = "";
let err = "";
const code = await cli.runDispatchCli(
  argv,
  {
    HOME: process.env.PROBE_HOME,
    DISPATCH_URL: "http://dispatch.example.invalid",
    DISPATCH_TOKEN: "a-token-the-recording-fetch-never-checks",
    // What the released worker image sets in an architect pod's shell.
    DISPATCH_HOST: process.env.PROBE_DISPATCH_HOST ?? "omp",
    DISPATCH_SESSION_ID: process.env.PROBE_SESSION ?? "ses-current-managing-architect",
    LEGION_ISSUE: process.env.PROBE_LEGION_ISSUE,
    LEGION_ROLE: process.env.PROBE_LEGION_ROLE ?? "architect",
    PATH: process.env.PATH,
  },
  {
    stdout: (text: string) => {
      out += text;
    },
    stderr: (text: string) => {
      err += text;
    },
    readText: (path: string) => {
      throw new Error(`the probe reads no file: ${path}`);
    },
    cwd: process.env.PROBE_HOME ?? "/tmp",
    fetchImpl: recording,
  }
);

console.log(JSON.stringify({ code, stdout: out, stderr: err, sent }, null, 2));
export {};
