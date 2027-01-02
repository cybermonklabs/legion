import { afterAll, beforeEach, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-who-waits");

const TOKEN = fixtureSecret("dsp");

const ASSIGNEE = "bob@example.com";
const DEFAULT_ASSIGNEE = "dana@example.com";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];

const ISSUE = {
  key: "DSP-1",
  title: "Native workspace",
  status: "in_progress",
  labels: [],
  priority: null,
  assignee: ASSIGNEE,
  route: null,
  parent: null,
  blocked_by: [],
  components: [],
  repo: null,
  resolved_repo: null,
  due_date: null,
  closed_at: null,
  external_links: [],
  primary_artifact_id: "artifact-1",
  artifacts: [
    {
      id: "artifact-1",
      slug: "spec",
      name: "spec.md",
      primary: true,
      approval: { state: "draft", latest_version: 3, carries_version: null },
    },
  ],
  open_asks: [],
};

let approvalRecorded = true;
let approvalSettled = false;
let approvalRecipient = ASSIGNEE;
let oldApprovalServer = false;
let projectRefusal: string | null = null;
let projectDefault: string | undefined = DEFAULT_ASSIGNEE;

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname, search } = new URL(request.url);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const text = await request.text();
    const body: unknown = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, search, body });
    if (pathname === "/api/v2/issues/DSP-1" && request.method === "GET") {
      if (
        oldApprovalServer &&
        new URLSearchParams(search).get("include") === "conversation_nodes"
      ) {
        return Response.json(
          { code: "INVALID_QUERY", error: "Unknown issue include" },
          { status: 400 }
        );
      }
      return Response.json(ISSUE);
    }
    if (pathname === "/api/v2/issues/DSP-1/asks" && request.method === "POST") {
      const sent = body as { question: string };
      return Response.json(
        {
          id: "ask-1",
          issue_key: "DSP-1",
          artifact_id: null,
          kind: "question",
          urgency: "med",
          question: sent.question,
          waiting_on_person: ASSIGNEE,
        },
        { status: 201 }
      );
    }
    if (pathname === "/api/v2/artifacts/artifact-1" && request.method === "GET") {
      return Response.json({ blocks: [{ id: "p-1", type: "paragraph", from: 0, to: 12 }] });
    }
    if (
      pathname === "/api/v2/artifacts/artifact-1/approval-requests" &&
      request.method === "POST"
    ) {
      if (oldApprovalServer && new URLSearchParams(search).has("asked_of")) {
        return Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "Unknown parameter" },
          { status: 400 }
        );
      }
      const sent = body as { summary: string };
      if (approvalSettled) {
        return Response.json({
          ask: null,
          approval: { by: { kind: "user", id: ASSIGNEE }, at: "2026-11-11T09:00:00Z" },
          artifact_id: "artifact-1",
          coverage: null,
          version: 3,
        });
      }
      return Response.json(
        {
          ask: {
            id: "ask-9",
            issue_key: "DSP-1",
            artifact_id: "artifact-1",
            kind: "approval",
            question: `Approve spec.md (version 3)? ${sent.summary}`,
            waiting_on_person: approvalRecipient,
          },
          approval: { by: null, at: null },
          artifact_id: "artifact-1",
          coverage: null,
          version: 3,
        },
        { status: approvalRecorded ? 201 : 200 }
      );
    }
    if (pathname === "/api/v2/projects" && request.method === "POST") {
      if (projectRefusal !== null) {
        return Response.json({ code: "INVALID_PROJECT", error: projectRefusal }, { status: 400 });
      }
      const sent = body as { key: string; name: string; default_assignee?: string };
      return Response.json(
        {
          key: sent.key,
          name: sent.name,
          open_asks: 0,
          default_assignee: sent.default_assignee ?? projectDefault,
          created_at: "2026-11-12T00:00:00Z",
        },
        { status: 201 }
      );
    }
    if (pathname === "/api/v1/asks/open" && request.method === "GET") {
      return Response.json({
        session_id: "ses-1",
        as_of: "2026-11-12T00:00:00Z",
        opened_since: false,
        count: 1,
        waiting_on_human: 1,
        waiting_on_agent: 0,
        asks: [
          {
            id: "ask-7",
            issue_key: "DSP-1",
            ref: "/issues/DSP-1/asks/ask-7",
            kind: "question",
            urgency: "med",
            question: QUESTION,
            created_at: "2026-11-12T00:00:00Z",
            age_seconds: 3600,
            priority: 1,
            owner: { issue: { key: "DSP-1", title: "Native workspace" } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
          },
        ],
      });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  approvalRecorded = true;
  approvalSettled = false;
  approvalRecipient = ASSIGNEE;
  oldApprovalServer = false;
  projectRefusal = null;
  projectDefault = DEFAULT_ASSIGNEE;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{
  code: number;
  stdout: string;
  stderr: string;
}> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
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
    }
  );
  return { code, stdout, stderr };
}

const QUESTION =
  "Release 4.2 ships Friday and its migration drops sessions.legacy_token, which nobody " +
  "reviewed. Ship Friday and risk signing out the 1,240 users on legacy tokens, or hold to " +
  "Monday? Recommendation: hold to Monday, since no user waits on 4.2.";

test("dispatch ask prints the person the question waits on", async () => {
  const { code, stdout, stderr } = await run([
    "ask",
    "--issue",
    "DSP-1",
    "--question",
    QUESTION,
    "--option",
    "Ship Friday: Risk signing out users with legacy tokens.",
    "--option",
    "Hold to Monday: Review the migration before shipping.",
    "--urgency",
    "med",
  ]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toContain(`waiting on ${ASSIGNEE}`);
  expect(stdout.split("\n")[0]).toBe(
    `Asked ask-1 on DSP-1 (urgency med), waiting on ${ASSIGNEE}: ${QUESTION}`
  );
});

// If this test fails because it is brittle, delete it.
test("dispatch request-approval prints the person a new request waits on", async () => {
  const { code, stdout, stderr } = await run([
    "request-approval",
    "--issue",
    "DSP-1",
    "--summary",
    "A live sync replaces the nightly export.",
  ]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toStartWith(
    "Approval requested for spec.md (document id artifact-1) at version 3 (ask ask-9)."
  );
  expect(stdout).toContain(`It waits on ${ASSIGNEE}.`);
});

test("dispatch request-approval sends an optional recipient and reports the server's recipient", async () => {
  const named = "ADA+review@example.test";
  const namedRecipient = "on-duty-reviewer@example.test";
  const omittedRecipient = "document-reviewer@example.test";
  const argv = [
    "request-approval",
    "--issue",
    "DSP-1",
    "--summary",
    "A live sync replaces the nightly export.",
  ];
  const namedArgv = [...argv, "--asked-of", named];
  approvalRecipient = namedRecipient;
  const namedText = await run(namedArgv);
  expect(namedText.code).toBe(0);
  expect(namedText.stdout).toContain(namedRecipient);

  const json = await run([...namedArgv, "--json"]);
  expect(json.code).toBe(0);
  expect(JSON.parse(json.stdout)).toMatchObject({
    ask: { id: "ask-9", waiting_on_person: namedRecipient },
    version: 3,
  });

  approvalRecipient = omittedRecipient;
  const omittedText = await run(argv);
  expect(omittedText.code).toBe(0);
  expect(omittedText.stdout).toContain(omittedRecipient);

  const writes = requests.filter((request) => request.method === "POST");
  expect(writes).toHaveLength(3);
  for (const write of writes) {
    expect(write.path).toBe("/api/v2/artifacts/artifact-1/approval-requests");
    expect(write.body).not.toHaveProperty("asked_of");
  }
  const [namedQuery, jsonQuery, omittedQuery] = writes.map(
    ({ search }) => new URLSearchParams(search)
  );
  expect(namedQuery?.get("asked_of")).toBe(named);
  expect(jsonQuery?.get("asked_of")).toBe(named);
  expect(omittedQuery?.has("asked_of")).toBe(false);
});

test("dispatch request-approval reaches the earlier server's approval route without retrying a named write", async () => {
  oldApprovalServer = true;
  const argv = ["request-approval", "--issue", "DSP-1", "--summary", "Approve the draft."];
  const named = "chosen-reviewer@example.test";
  const rejected = await run([...argv, "--asked-of", named]);
  const refusedWrites = requests.filter(({ method }) => method === "POST");
  expect(refusedWrites).toHaveLength(1);
  expect(refusedWrites[0]?.path).toBe("/api/v2/artifacts/artifact-1/approval-requests");
  expect(new URLSearchParams(refusedWrites[0]?.search).get("asked_of")).toBe(named);
  expect(rejected.code).toBe(1);
  expect(rejected.stdout).toContain("QUERY_KEY_UNKNOWN");

  requests.length = 0;
  const omitted = await run(argv);
  const acceptedWrites = requests.filter(({ method }) => method === "POST");
  expect(acceptedWrites).toHaveLength(1);
  expect(new URLSearchParams(acceptedWrites[0]?.search).has("asked_of")).toBe(false);
  expect(omitted.code).toBe(0);
  expect(omitted.stdout).toContain(ASSIGNEE);
});

test("dispatch request-approval prints the person for a request it hands back", async () => {
  approvalRecorded = false;
  const { code, stdout, stderr } = await run([
    "request-approval",
    "--issue",
    "DSP-1",
    "--summary",
    "A live sync replaces the nightly export.",
  ]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toContain("already waits on the human");
  expect(stdout).toContain(`It waits on ${ASSIGNEE}.`);
});

test("dispatch request-approval prints the person on no line of an already-approved version", async () => {
  approvalSettled = true;
  const { code, stdout, stderr } = await run([
    "request-approval",
    "--issue",
    "DSP-1",
    "--summary",
    "A live sync replaces the nightly export.",
  ]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toContain("is already approved at version 3");
  expect(stdout).not.toContain("It waits on");
});

test("dispatch project prints the person the new project names", async () => {
  const named = await run([
    "project",
    "--key",
    "CORE",
    "--name",
    "Core",
    "--default-assignee",
    ASSIGNEE,
  ]);

  expect(named.stderr).toBe("");
  expect(named.code).toBe(0);
  expect(requests.map((recorded) => `${recorded.method} ${recorded.path}`)).toEqual([
    "POST /api/v2/projects",
  ]);
  expect(requests[0]?.body).toMatchObject({
    key: "CORE",
    name: "Core",
    default_assignee: ASSIGNEE,
  });
  expect(named.stdout).toContain(
    `Its unowned work lands on ${ASSIGNEE}: a question without an explicit recipient on an issue nobody holds reaches them.`
  );

  requests.length = 0;
  const unnamed = await run(["project", "--key", "OPS", "--name", "Operations"]);

  expect(unnamed.stderr).toBe("");
  expect(unnamed.code).toBe(0);
  expect(requests[0]?.body).not.toHaveProperty("default_assignee");
  expect(unnamed.stdout).toContain(`Its unowned work lands on ${DEFAULT_ASSIGNEE}:`);
});

test("dispatch project prints the person nowhere when the create answers without one", async () => {
  projectDefault = undefined;
  const { code, stdout, stderr } = await run(["project", "--key", "OPS", "--name", "Operations"]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toStartWith("Created project OPS (Operations) at 2026-11-12T00:00:00Z: ");
  expect(stdout).not.toContain("undefined");
  expect(stdout).not.toContain("Its unowned work lands on");
});

test("dispatch project prints the person it could not name, as the refusal's own words", async () => {
  projectRefusal =
    "default_assignee is required: this credential acts for no person, so the call must name " +
    "the person a project's unowned work lands on";
  const { code, stdout, stderr } = await run(["project", "--key", "CORE", "--name", "Core"]);

  expect(stderr).toBe("");
  expect(code).toBe(1);
  expect(stdout).toContain(`INVALID_PROJECT: ${projectRefusal}`);
});

test("dispatch open-asks prints the person each row is asked of, and nobody where the server named none", async () => {
  const { code, stdout, stderr } = await run(["open-asks"]);

  expect(stderr).toBe("");
  expect(code).toBe(0);
  expect(stdout).toContain("· asked of nobody ·");
  expect(stdout).not.toContain("asked of undefined");
  expect(stdout).not.toContain("asked of  ·");
});
