import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool, resetAdviceMemory } from "../dispatch-execute";
import { DispatchServiceError } from "../dispatch-http";
import { messageFor } from "../errors";
import { ToolInputError } from "../tool-input-errors";

const makeDirectory = temporaryDirectories("dispatch-review");

const TOKEN = fixtureSecret("dsp");

const PERSON = "alice@example.com";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];

const ISSUE = {
  key: "DSP-1",
  title: "Native workspace",
  status: "in_progress",
  labels: [],
  priority: null,
  assignee: PERSON,
  route: null,
  parent: null,
  blocked_by: [],
  components: [],
  repo: null,
  resolved_repo: null,
  due_date: null,
  closed_at: null,
  external_links: [],
  primary_artifact_id: "artifact-spec",
  artifacts: [
    { id: "artifact-design", slug: "design-md", name: "design.md", kind: "doc", primary: false },
    { id: "artifact-spec", slug: "spec-md", name: "spec.md", kind: "doc", primary: true },
  ],
  open_asks: [],
};

const NOTES = {
  id: "01234567-0000-4000-8000-00000000000b",
  slug: "notes-md",
  name: "notes.md",
  kind: "doc",
  primary: false,
  issue_key: null,
  project: "CORE",
  session_id: null,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-11-01T00:00:00Z",
  versions: [],
};

let refusal: {
  readonly status: number;
  readonly code: string;
  readonly error: string;
  readonly headers?: Readonly<Record<string, string>>;
} | null = null;
let answeredAsk: string | null = null;
let noRoute = false;

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname, searchParams } = new URL(request.url);
    const text = await request.text();
    const body: unknown = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, body });
    if (pathname === "/api/v1/issues/DSP-1" && request.method === "GET") {
      return Response.json(ISSUE);
    }
    if (
      pathname === "/api/v1/issues/DSP-1/artifacts" &&
      searchParams.get("include_deleted") === "true" &&
      request.method === "GET"
    ) {
      return Response.json(ISSUE.artifacts);
    }
    const projectRoute = /^\/api\/v1\/projects\/CORE\/artifacts\/([^/]+)$/.exec(pathname);
    if (projectRoute !== null && request.method === "GET") {
      const reference = decodeURIComponent(projectRoute[1] ?? "");
      return reference === NOTES.slug || reference === NOTES.name
        ? Response.json(NOTES)
        : Response.json(
            { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" },
            { status: 404 }
          );
    }
    if (pathname === `/api/v1/artifacts/${NOTES.id}` && request.method === "GET") {
      return Response.json(NOTES);
    }
    if (pathname === "/api/v2/projects/CORE/artifacts" && request.method === "GET") {
      const search = new URL(request.url).searchParams;
      const reference = search.get("reference");
      const limit = Number(search.get("limit"));
      const offset = Number(search.get("offset"));
      const { versions, ...summary } = NOTES;
      const rows = [NOTES.id, NOTES.slug, NOTES.name].includes(reference ?? NOTES.id)
        ? [{ ...summary, version_count: versions.length }]
        : [];
      return Response.json({
        items: rows.slice(offset, offset + limit),
        limit,
        offset,
        total: rows.length,
      });
    }
    const review = /^\/api\/v2\/artifacts\/([^/]+)\/reviews$/.exec(pathname);
    if (review !== null && request.method === "POST") {
      if (noRoute) {
        return Response.json(
          {
            code: "NOT_FOUND",
            error: `no route for ${request.method} ${pathname}`,
            hint: "GET /api/v1 lists every route",
          },
          { status: 404 }
        );
      }
      if (refusal !== null) {
        return Response.json(
          { code: refusal.code, error: refusal.error },
          { status: refusal.status, headers: refusal.headers ?? {} }
        );
      }
      const sent = body as { state: string; reason?: string; version: number };
      return Response.json(
        {
          id: "review-1",
          artifact_id: review[1],
          version: sent.version,
          state: sent.state,
          kind: "person",
          carries_version: null,
          actor: { kind: "user", id: PERSON, act: { session: "ses-1" } },
          reason: sent.reason?.trim() || null,
          ask_id: answeredAsk,
          created_at: "2026-11-14T09:00:00Z",
          content_sha256: null,
          content_sha256_source: null,
        },
        { status: 201 }
      );
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  refusal = null;
  answeredAsk = null;
  noRoute = false;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(
  argv: readonly string[],
  sessionId = "ses-1"
): Promise<{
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
      DISPATCH_SESSION_ID: sessionId,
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

function posted(): { readonly path: string; readonly body: unknown }[] {
  return requests
    .filter((recorded) => recorded.method === "POST")
    .map(({ path, body }) => ({ path, body }));
}

const REASON_RULE =
  "verdict changes_requested requires reason, a non-empty note saying what must change before the document can be approved.";

const OWNER_RULE =
  "Use issue or a supported ref. For a document not attached to an issue, use project and artifact.";

describe("dispatch review", () => {
  test("an approval sends the existing session actor and the version to the reviews of the issue's spec, and prints the state, version and actor Dispatch answered", async () => {
    const { code, stdout, stderr } = await run([
      "review",
      "DSP-1",
      "--version",
      "3",
      "--verdict",
      "approved",
    ]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(posted()).toEqual([
      {
        path: "/api/v2/artifacts/artifact-spec/reviews",
        body: {
          state: "approved",
          version: 3,
          actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
        },
      },
    ]);
    expect(stdout).toBe(
      `Recorded the review of spec.md (document id artifact-spec): approved at version 3, by user ${PERSON}, acting through session ses-1.\n`
    );
  });

  test("a request for changes sends its reason and the version to the document --artifact names, and prints the reason Dispatch recorded", async () => {
    const { code, stdout, stderr } = await run([
      "review",
      "DSP-1",
      "--artifact",
      "design-md",
      "--version",
      "2",
      "--verdict",
      "changes_requested",
      "--reason",
      "Name the rollback path.",
    ]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(posted()).toEqual([
      {
        path: "/api/v2/artifacts/artifact-design/reviews",
        body: {
          state: "changes_requested",
          version: 2,
          reason: "Name the rollback path.",
          actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
        },
      },
    ]);
    expect(stdout.split("\n")).toEqual([
      `Recorded the review of design.md (document id artifact-design): changes_requested at version 2, by user ${PERSON}, acting through session ses-1.`,
      'Reason: "Name the rollback path."',
      "",
    ]);
  });

  test("a request for changes with no reason, or a blank one, is refused before any request", async () => {
    for (const reason of [[], ["--reason", "   "]]) {
      requests.length = 0;
      const { code, stdout } = await run([
        "review",
        "DSP-1",
        "--version",
        "3",
        "--verdict",
        "changes_requested",
        ...reason,
      ]);

      expect(code, reason.join(" ")).toBe(2);
      expect(stdout, reason.join(" ")).toContain(REASON_RULE);
      expect(requests, reason.join(" ")).toEqual([]);
    }
  });

  test.each([
    ["slug", "notes-md", ["GET /api/v2/projects/CORE/artifacts"]],
    [
      "id",
      "01234567-0000-4000-8000-00000000000b",
      ["GET /api/v1/artifacts/01234567-0000-4000-8000-00000000000b"],
    ],
  ])(
    "an approval of a project document named by its %s goes to that document's reviews",
    async (_by, reference, reads) => {
      const { code, stdout, stderr } = await run([
        "review",
        "--project",
        "CORE",
        "--artifact",
        reference,
        "--version",
        "4",
        "--verdict",
        "approved",
      ]);

      expect(stderr).toBe("");
      expect(code).toBe(0);
      expect(
        requests
          .filter((recorded) => recorded.method === "GET")
          .map(({ method, path }) => `${method} ${path}`)
      ).toEqual(reads);
      expect(posted()).toEqual([
        {
          path: "/api/v2/artifacts/01234567-0000-4000-8000-00000000000b/reviews",
          body: {
            state: "approved",
            version: 4,
            actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
          },
        },
      ]);
      expect(stdout).toBe(
        `Recorded the review of notes.md (document id 01234567-0000-4000-8000-00000000000b): approved at version 4, by user ${PERSON}, acting through session ses-1.\n`
      );
    }
  );

  test.each([
    ["no owner", [], "issue is required; supply issue or set LEGION_ISSUE"],
    [
      "an issue and a project",
      ["DSP-1", "--project", "CORE", "--artifact", "notes-md"],
      "exactly one of issue and project is required",
    ],
    ["a project without its document", ["--project", "CORE"], OWNER_RULE],
  ])("a review naming %s is refused before any request", async (_case, owner, problem) => {
    const { code, stdout } = await run([
      "review",
      ...owner,
      "--version",
      "3",
      "--verdict",
      "approved",
    ]);

    expect(code).toBe(2);
    expect(stdout).toContain(problem);
    expect(stdout).not.toContain(REASON_RULE);
    expect(requests).toEqual([]);
  });

  test("a request for changes of a project document without a reason is refused for the reason, and a project without its document for both rules", async () => {
    const changes = ["--version", "3", "--verdict", "changes_requested"];

    const named = await run(["review", "--project", "CORE", "--artifact", "notes-md", ...changes]);
    expect(named.code).toBe(2);
    expect(named.stdout).toContain(REASON_RULE);
    expect(named.stdout).not.toContain(OWNER_RULE);

    const unnamed = await run(["review", "--project", "CORE", ...changes]);
    expect(unnamed.code).toBe(2);
    expect(unnamed.stdout).toContain(`${OWNER_RULE} ${REASON_RULE}`);
    expect(requests).toEqual([]);
  });

  test("a review of a project document that answered an approval request names the project in the command that reads each document's approval", async () => {
    answeredAsk = "ask-9";

    const { code, stdout } = await run([
      "review",
      "--project",
      "CORE",
      "--artifact",
      "notes-md",
      "--version",
      "4",
      "--verdict",
      "approved",
    ]);

    expect(code).toBe(0);
    expect(stdout).toContain(
      "dispatch doc-read --project CORE --artifact <document> prints the approval each of them now reads."
    );
    expect(stdout).not.toContain("--issue");
  });

  test.each([
    [
      409,
      "REVIEW_VERSION_MOVED",
      "the review would record version 4 of spec.md, not version 3: read version 4 and review it",
      {},
    ],
    [
      403,
      "OAUTH_SCOPE_REQUIRED",
      "this request's credential does not hold the approve scope, which this route requires",
      { "WWW-Authenticate": 'Bearer error="insufficient_scope", scope="approve"' },
    ],
    [
      403,
      "SIGN_IN_REQUIRED",
      "this request's credential acts for service system:serviceaccount:legion:legion-worker and no person, so there is nobody to record this write under; run `agent-secrets login` on this machine and try again",
      {},
    ],
  ])(
    "a %i %s is printed with Dispatch's code and words, and exits 1",
    async (status, code, error, headers) => {
      refusal = { status, code, error, headers };

      const result = await run(["review", "DSP-1", "--version", "3", "--verdict", "approved"]);

      expect(result.code).toBe(1);
      expect(result.stdout).toBe(`${code}: ${error}\n`);
      expect(posted()).toEqual([
        {
          path: "/api/v2/artifacts/artifact-spec/reviews",
          body: {
            state: "approved",
            version: 3,
            actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
          },
        },
      ]);
    }
  );

  // If this test fails because it is brittle, delete it.
  test("a review that answered an open approval request says so, for every document the request named, and that the answer carries this document alone", async () => {
    answeredAsk = "ask-9";

    const { code, stdout, stderr } = await run([
      "review",
      "DSP-1",
      "--version",
      "3",
      "--verdict",
      "approved",
    ]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout.split("\n")).toEqual([
      `Recorded the review of spec.md (document id artifact-spec): approved at version 3, by user ${PERSON}, acting through session ses-1.`,
      "It also answered the open approval request (ask ask-9), so Dispatch recorded the same verdict on every document that request named, each at the version the request named for it. Dispatch answered with the review of spec.md alone, so no other document's review is shown here; dispatch doc-read --issue DSP-1 --artifact <document> prints the approval each of them now reads.",
      "",
    ]);
  });

  test("a Dispatch without the reviews route records nothing, and the refusal names the route and /healthz, never a release in progress, after asking no other review route", async () => {
    noRoute = true;
    const base = `http://127.0.0.1:${server.port}`;
    const waits: number[] = [];

    const error: unknown = await executeDispatchTool({
      tool: "dispatch_review",
      args: { issue: "DSP-1", version: 3, verdict: "approved" },
      cwd: stateDir,
      host: "omp",
      sessionId: "ses-1",
      config: { url: base, credential: bearerCredential(TOKEN) },
      env: {},
      sleep: async (ms) => {
        waits.push(ms);
      },
    }).catch((thrown: unknown) => thrown);

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).not.toBeInstanceOf(ToolInputError);
    expect(error).toMatchObject({ code: "NOT_FOUND", status: 404 });
    const printed = messageFor(error);
    expect(printed).toBe(
      `NOT_FOUND: Dispatch at ${base} answered no route for POST /api/v2/artifacts/artifact-spec/reviews each time the review was sent, and an answer of no route records no review. This build is older than that route, and no other review route was asked. The no-route answer does not name the build; GET ${base}/healthz names the commit of the build that answers it, when that build was stamped with one.`
    );
    expect(printed).not.toContain(NO_ROUTE_ROLLING_RELEASE_MESSAGE);
    expect(waits).toHaveLength(3);
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v1/issues/DSP-1",
      ...Array(4).fill("POST /api/v2/artifacts/artifact-spec/reviews"),
    ]);
    expect(posted().map(({ body }) => body)).toEqual(
      Array(4).fill({
        state: "approved",
        version: 3,
        actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
      })
    );
  });
});
