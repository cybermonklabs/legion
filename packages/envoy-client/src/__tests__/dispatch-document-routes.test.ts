import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { textReadOf, versionPage, versionRead, versionReadOf } from "../../test/document-reads";
import { keyedLayer } from "../../test/keyed-layer";
import { problemAnswer, routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { DISPATCH_WRITE_RETRY, DispatchClient, DispatchServiceError } from "../dispatch-http";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-document-routes");

const TOKEN = fixtureSecret("dsp");
const SESSION = "ses-1";
const AT = "2026-11-01T00:00:00Z";
const actor = { kind: "session", id: SESSION } as const;

const RUNBOOK = {
  id: "runbook-3",
  slug: "runbook-md",
  name: "runbook.md",
  kind: "doc",
  primary: false,
  issue_key: null,
  project: "DSP",
  ref_key: "DSP/runbook-md",
  session_id: null,
  created_by: actor,
  created_at: AT,
};

const VERSION = {
  number: 2,
  authors: [actor],
  created_at: AT,
  named: false,
  summary: null,
};

type Answer = (request: Request) => Response | undefined | Promise<Response | undefined>;

let stateDir = "";
let sent: { readonly route: string; readonly key: string | null }[] = [];
let answers: Answer[] = [];

beforeEach(() => {
  stateDir = makeDirectory();
  sent = [];
  answers = [];
  resetAdviceMemory();
});

function reviewsPage(request: Request, reviews: readonly unknown[]): Response {
  const { searchParams } = new URL(request.url);
  const limit = Number(searchParams.get("limit"));
  const offset = Number(searchParams.get("offset"));
  return Response.json({
    items: reviews.slice(offset, offset + limit),
    limit,
    offset,
    total: reviews.length,
  });
}

function review(version: number) {
  return {
    id: `review-${version}`,
    artifact_id: RUNBOOK.id,
    version,
    state: "approved",
    kind: "person",
    carries_version: null,
    actor: { kind: "user", id: "alice" },
    reason: null,
    ask_id: null,
    created_at: AT,
    content_sha256: null,
    content_sha256_source: null,
  };
}

async function dispatchAnswer(request: Request): Promise<Response> {
  const { pathname, searchParams } = new URL(request.url);
  if (searchParams.has("dry_run")) {
    return Response.json({ id: (await request.json()).comparison, outcome: "passed" });
  }
  switch (`${request.method} ${pathname}`) {
    case "GET /api/v1/projects/DSP/artifacts/runbook-md":
      return Response.json({ ...RUNBOOK, versions: [VERSION] });
    case "GET /api/v2/projects/DSP/artifacts":
      return Response.json({ items: [], limit: 200, offset: 0, total: 0 });
    case "GET /api/v1/issues/DSP-1/artifacts":
    case "GET /api/v1/artifacts/runbook-3/asks":
    case "GET /api/v1/artifacts/runbook-3/comments":
      return Response.json([]);
    case "GET /api/v2/artifacts/runbook-3":
      if (versionReadOf(request) === "runbook-3@2") {
        return Response.json({ ...RUNBOOK, ...versionRead(VERSION, "# Runbook\n") });
      }
      return Response.json({
        ...RUNBOOK,
        ...(textReadOf(request) === undefined
          ? { blocks: [{ id: "p-1", type: "paragraph" }] }
          : { markdown: "# Runbook\n", version: 2, token: "sha256:live" }),
      });
    case "GET /api/v2/artifacts/runbook-3/reviews":
      return reviewsPage(request, [review(2)]);
    case "POST /api/v2/markdown-round-trips": {
      const { file, markdown } = await request.json();
      return Response.json({
        markdown: file === undefined ? markdown : Buffer.from(file, "base64").toString("utf8"),
      });
    }
    case "POST /api/v2/projects/DSP/artifacts":
      return Response.json(
        routeAnswer("POST /api/v2/projects/{key}/artifacts", {
          artifact: { ...RUNBOOK, id: "notes-4", slug: "notes-md", name: "notes.md" },
          version: { ...VERSION, number: 1 },
        }),
        { status: 201 }
      );
    case "POST /api/v2/artifacts/runbook-3/asks":
      return Response.json(
        routeAnswer(
          "POST /api/v2/artifacts/{id}/asks",
          {
            id: "ask-1",
            artifact_id: RUNBOOK.id,
            issue_key: null,
            question: (await request.json()).question,
            urgency: "med",
          },
          201
        ),
        { status: 201 }
      );
    case "POST /api/v2/artifacts/runbook-3/comments":
      return Response.json(
        routeAnswer("POST /api/v2/artifacts/{id}/comments", {
          id: "comment-1",
          artifact_id: RUNBOOK.id,
          issue_key: null,
          ask_id: null,
          reply_to: null,
        }),
        { status: 201 }
      );
    case "POST /api/v2/artifacts/runbook-3/edits": {
      const { precondition } = await request.json();
      return Response.json(
        routeAnswer("POST /api/v2/artifacts/{id}/edits", {
          applied: 1,
          changed: true,
          lost_ops: [],
          ...(precondition?.document === undefined ? {} : { token: "sha256:edited" }),
          written: "",
          version: { ...VERSION, number: 3 },
        })
      );
    }
  }
  return problemAnswer(404, {
    code: "NOT_FOUND",
    error: `no route for ${request.method} ${pathname}`,
  });
}

const stubDispatch = keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const { pathname, search } = new URL(request.url);
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  sent.push({
    route: `${request.method} ${pathname}${search}`,
    key: request.headers.get("Idempotency-Key"),
  });
  for (const answer of answers) {
    const answered = await answer(request);
    if (answered !== undefined) return answered;
  }
  return await dispatchAnswer(request);
}) as typeof fetch;

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
      DISPATCH_URL: "http://dispatch.test",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stdout += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout };
}

async function refusalOf(call: Promise<unknown>): Promise<string> {
  try {
    await call;
  } catch (error) {
    return error instanceof DispatchServiceError ? `${error.code}: ${error.message}` : `${error}`;
  }
  return "no refusal";
}

const routes = (prefix: string) =>
  sent.map(({ route }) => route).filter((route) => route.startsWith(prefix));

const client = () =>
  new DispatchClient("http://dispatch.test", bearerCredential(TOKEN), stubDispatch, {
    writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [0], pause: async () => undefined },
  });

describe("a document command sends its call to /api/v2 and prints what it printed before", () => {
  const RUNBOOK_FLAGS = ["--project", "DSP", "--artifact", "runbook-md"];

  test.each([
    [
      "artifact with inline text",
      ["artifact", "--project", "DSP", "--name", "notes.md", "--content", "# Notes\n"],
      ["POST /api/v2/markdown-round-trips", "POST /api/v2/projects/DSP/artifacts"],
      "Uploaded notes.md as version 1, a document (kind doc; artifact slug notes-md; dispatch://DSP/artifact/notes-md)\n",
    ],
    [
      "artifact with a file",
      ["artifact", "--project", "DSP", "--name", "notes.md", "--path", "notes.md"],
      ["POST /api/v2/markdown-round-trips", "POST /api/v2/projects/DSP/artifacts"],
      "Uploaded notes.md as version 1, a document (kind doc; artifact slug notes-md; dispatch://DSP/artifact/notes-md)\n",
    ],
    [
      "ask",
      ["ask", ...RUNBOOK_FLAGS, "--question", "The runbook is ready. How should we publish it?"],
      [
        "POST /api/v2/artifacts/runbook-3/asks?dry_run=true",
        "POST /api/v2/artifacts/runbook-3/asks",
      ],
      [
        "Asked ask-1 on DSP/runbook-md (urgency med): The runbook is ready. How should we publish it?",
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'runbook ready should'",
        "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document.",
        "You follow this ask: its answer and replies reach you directly.",
        "Following ask ask-1 on DSP/runbook-md: its answer and replies reach you directly (dispatch unfollow --ask ask-1 to stop following it).",
        "",
      ].join("\n"),
    ],
    [
      "comment",
      ["comment", ...RUNBOOK_FLAGS, "--body", "Looks good."],
      ["POST /api/v2/artifacts/runbook-3/comments"],
      "Posted comment comment-1\n",
    ],
    [
      "suggest",
      ["suggest", ...RUNBOOK_FLAGS, "--quote", "Runbook", "--replace-with", "Guide"],
      ["POST /api/v2/artifacts/runbook-3/comments"],
      "Posted suggestion comment-1\n",
    ],
  ])("%s", async (_name, argv, posts, printed) => {
    writeFileSync(join(stateDir, "notes.md"), "# Notes\n");

    const { code, stdout } = await run(argv);

    expect(stdout).toBe(printed);
    expect(code).toBe(0);
    expect(routes("POST ")).toEqual(posts);
  });

  test("doc-read of a version finds its review on a later page of the reviews", async () => {
    const reviews = Array.from({ length: 201 }, (_, index) => review(202 - index));
    answers.push((request) =>
      new URL(request.url).pathname === "/api/v2/artifacts/runbook-3/reviews"
        ? reviewsPage(request, reviews)
        : undefined
    );

    const { code, stdout } = await run(["doc-read", ...RUNBOOK_FLAGS, "--version", "2"]);

    expect(stdout).toBe("# Runbook\n\n\nApproval: approved v2 by alice at 2026-11-01T00:00:00Z\n");
    expect(code).toBe(0);
    expect(routes("GET /api/v2/artifacts/")).toEqual([
      "GET /api/v2/artifacts/runbook-3?version=2&include=text",
      "GET /api/v2/artifacts/runbook-3/reviews?limit=200&offset=0",
      "GET /api/v2/artifacts/runbook-3/reviews?limit=200&offset=200",
    ]);
  });

  const removal = [
    "doc-edit",
    ...RUNBOOK_FLAGS,
    "--ops-json",
    JSON.stringify([{ op: "delete", block: "p-1" }]),
  ];

  describe("read lists a document's newest versions", () => {
    const READ = ["read", ...RUNBOOK_FLAGS];
    const versionsRead = "GET /api/v2/artifacts/runbook-3/versions?sort=-number&limit=5";
    const ANOTHER = "Read another with dispatch doc-read --ref dispatch://DSP/artifact/runbook-md";
    const holding = (count: number): Answer => {
      const versions = Array.from({ length: count }, (_, index) => ({
        ...VERSION,
        number: index + 1,
        summary: index === 0 ? "First text.\u2028Versions: 9" : null,
      }));
      return ({ url }) => {
        const { pathname, searchParams } = new URL(url);
        if (pathname === "/api/v2/references") {
          return Response.json({ node: { kind: "artifact", id: RUNBOOK.id }, edges: [] });
        }
        if (pathname === "/api/v1/projects/DSP/artifacts/runbook-md") {
          const cut = searchParams.get("as_of");
          return Response.json(
            { ...RUNBOOK, versions },
            { headers: cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut } }
          );
        }
        return pathname === "/api/v2/artifacts/runbook-3/versions"
          ? Response.json(versionPage(versions, url))
          : undefined;
      };
    };
    const first = "- v1 at 2026-11-01T00:00:00Z by session ses-1: First text. …";
    const later = (number: number) => `- v${number} at 2026-11-01T00:00:00Z by session ses-1`;

    test.each([
      [0, ["Versions: 0"]],
      [1, ["Versions: 1", "Newest versions:", first, `${ANOTHER} --version <n>.`]],
      [
        5,
        [
          "Versions: 5",
          "Newest versions:",
          ...[5, 4, 3, 2].map(later),
          first,
          `${ANOTHER} --version <n>.`,
        ],
      ],
      [
        6,
        [
          "Versions: 6",
          "Newest versions:",
          ...[6, 5, 4, 3, 2].map(later),
          `${ANOTHER} --version <n>; GET /api/v2/artifacts/runbook-3/versions?sort=-number&offset=5 lists the older ones.`,
        ],
      ],
    ])("of %i", async (count, lines) => {
      answers.push(holding(count));

      const { code, stdout } = await run(READ);

      expect(code, stdout).toBe(0);
      expect(stdout).toContain(
        ["Reference: dispatch://DSP/artifact/runbook-md", ...lines, "Referenced by:"].join("\n")
      );
      expect(routes("GET /api/v2/artifacts/")).toEqual([versionsRead]);
    });

    test("but at a past time only their count", async () => {
      answers.push(holding(6));

      const { code, stdout } = await run([...READ, "--as-of", "2026-12-01T00:00:00Z"]);

      expect(code, stdout).toBe(0);
      expect(stdout).toContain("\nVersions: 6\nReferenced by:");
      expect(routes("GET /api/v2/artifacts/")).toEqual([]);
    });
  });

  test("doc-read of a stored file counts the versions as the read of that version does", async () => {
    answers.push((request) => {
      if (versionReadOf(request) === "runbook-3@2") {
        return Response.json({ ...RUNBOOK, ...versionRead(VERSION, undefined, 3) });
      }
      return new URL(request.url).pathname === "/api/v2/artifacts/runbook-3/versions/2"
        ? new Response("First", { headers: { "Content-Type": "text/plain" } })
        : undefined;
    });

    const { code, stdout } = await run(["doc-read", ...RUNBOOK_FLAGS, "--version", "2"]);

    expect(stdout).toBe("File runbook.md: text/plain, version 2 of 3, 5 bytes.\n\nFirst\n");
    expect(code).toBe(0);
  });

  test("doc-edit reads the blocks that a delete takes away", async () => {
    const { code, stdout } = await run([
      ...removal,
      "--precondition-json",
      JSON.stringify({ document: "sha256:read" }),
    ]);

    expect(stdout).toBe("Applied 1 ops (version 3)\nDocument token: sha256:edited\n");
    expect(code).toBe(0);
    expect(routes("GET /api/v2/artifacts/")).toEqual([
      "GET /api/v2/artifacts/runbook-3?include=blocks",
      "GET /api/v2/artifacts/runbook-3?include=text",
    ]);
  });

  test("doc-edit refuses a delete in a stored file, whose answer holds no blocks, and sends no edit", async () => {
    answers.push((request) =>
      new URL(request.url).search === "?include=blocks"
        ? Response.json({ ...RUNBOOK, kind: "file" })
        : undefined
    );

    const { code, stdout } = await run(removal);

    expect(stdout).toContain("NOT_DOCUMENT: artifact is not a document");
    expect(code).toBe(1);
    expect(routes("POST ")).toEqual([]);
  });

  test("doc-edit prints which read gives the token that a 428 asks for, and sends the edit once, with no token of its own", async () => {
    const bodies: unknown[] = [];
    const words =
      'operation 0: a delete of block "p-1" removes all that the block holds, so it needs the token of a read. Nothing was written. Read the document with dispatch doc-read.';
    answers.push(async (request) => {
      if (request.method !== "POST") return undefined;
      bodies.push(await request.clone().json());
      return problemAnswer(428, { code: "PRECONDITION_REQUIRED", error: words });
    });

    const { code, stdout } = await run(removal);

    expect(stdout).toContain(`PRECONDITION_REQUIRED: ${words}`);
    expect(code).toBe(1);
    expect(bodies).toEqual([expect.not.objectContaining({ precondition: expect.anything() })]);
  });
});

describe("a refusal that /api/v2 names with another code is printed with the code of /api/v1", () => {
  const upload = { name: "notes.md", content: "# Notes\n", actor };
  const uploads = {
    "an issue's upload": (dispatch: DispatchClient) => dispatch.artifact("DSP-1", upload),
    "a project's upload": (dispatch: DispatchClient) => dispatch.projectArtifact("DSP", upload),
    "an upload of a file": (dispatch: DispatchClient) =>
      dispatch.projectArtifact("DSP", { name: "notes.md", file: new Blob(["# Notes\n"]), actor }),
  };
  const rename = (dispatch: DispatchClient) =>
    dispatch.renameArtifact("runbook-3", { name: "guide.md", actor });
  const edit = (dispatch: DispatchClient) =>
    dispatch.docEdit("runbook-3", {
      ops: [{ op: "replace", find: "Runbook", with: "Guide" }],
      actor,
    });
  const message = (dispatch: DispatchClient) =>
    dispatch.message("DSP-1", { body: "It shipped.", actor });
  const corrections = {
    "an edit of a message": (dispatch: DispatchClient) =>
      dispatch.editMessage("message-1", { body: "It ships at noon.", actor }),
    "a delete of a message": (dispatch: DispatchClient) =>
      dispatch.deleteMessage("message-1", actor),
  };
  const commentId = "11111111-2222-4333-8444-555555555555";
  const comment = (dispatch: DispatchClient) =>
    dispatch.comment("DSP-1", { body: "It shipped.", actor });
  const accept = (dispatch: DispatchClient) => dispatch.acceptSuggestion(commentId, actor);
  const editComment = (id: string) => (dispatch: DispatchClient) =>
    dispatch.editComment(id, { body: "It ships at noon.", actor });
  const issueComments = {
    "a comment": comment,
    "a suggestion": (dispatch: DispatchClient) =>
      dispatch.suggest("DSP-1", { replace_with: "It ships at noon.", actor }),
  };
  const commentChanges = {
    "a resolve of a comment": (dispatch: DispatchClient) =>
      dispatch.resolveComment(commentId, actor),
    "a reopen of a comment": (dispatch: DispatchClient) => dispatch.reopenComment(commentId, actor),
    "an accept of a suggestion": accept,
    "a reject of a suggestion": (dispatch: DispatchClient) =>
      dispatch.rejectSuggestion(commentId, actor),
    "an edit of a comment": editComment(commentId),
    "a delete of a comment": (dispatch: DispatchClient) => dispatch.deleteComment(commentId, actor),
  };
  const commentWrites = {
    ...commentChanges,
    "a follow of a thread": (dispatch: DispatchClient) =>
      dispatch.followCommentThread(commentId, "session-1", actor),
    "an unfollow of a thread": (dispatch: DispatchClient) =>
      dispatch.unfollowCommentThread(commentId, "session-1", actor),
  };
  const refusals: (readonly [
    string,
    (dispatch: DispatchClient) => Promise<unknown>,
    readonly [number, string, string],
    string,
  ])[] = [
    ...Object.entries(uploads).flatMap(([name, call]) => [
      [
        name,
        call,
        [413, "REQUEST_TOO_LARGE", "upload too large"],
        "CAP_EXCEEDED: upload too large",
      ] as const,
      [
        name,
        call,
        [403, "RUN_REPORT_FORBIDDEN", "another session holds the role"],
        "ROLE_HOLDER_FORBIDDEN: another session holds the role",
      ] as const,
      [
        name,
        call,
        [409, "RUN_REPORT_CONFLICT", "the plan moved"],
        "STATE_STALE: the plan moved",
      ] as const,
    ]),
    [
      "an issue's upload",
      uploads["an issue's upload"],
      [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
      "NOT_FOUND: not found",
    ],
    [
      "a rename",
      rename,
      [403, "RUN_REPORT_FORBIDDEN", "another session holds the role"],
      "ROLE_HOLDER_FORBIDDEN: another session holds the role",
    ],
    [
      "a rename",
      rename,
      [409, "RUN_REPORT_CONFLICT", "the plan moved"],
      "STATE_STALE: the plan moved",
    ],
    [
      "an upload to an issue the caller cannot see, whose words are the same",
      uploads["an issue's upload"],
      [404, "ISSUE_NOT_FOUND", "issue not found"],
      "ISSUE_NOT_FOUND: issue not found",
    ],
    [
      "a message on no issue",
      message,
      [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
      "NOT_FOUND: not found",
    ],
    [
      "a message on no issue in the words that stay",
      message,
      [404, "ISSUE_NOT_FOUND", "issue not found"],
      "ISSUE_NOT_FOUND: issue not found",
    ],
    ...Object.entries(corrections).flatMap(([name, call]) => [
      [
        `${name} that is not there`,
        call,
        [404, "MESSAGE_NOT_FOUND", "no message has the id message-1"],
        "NOT_FOUND: not found",
      ] as const,
      [
        `${name} that is not there, whose words stay`,
        call,
        [404, "MESSAGE_NOT_FOUND", "message not found"],
        "NOT_FOUND: message not found",
      ] as const,
      [
        `${name} that is deleted, whose words are the same`,
        call,
        [409, "POST_DELETED", "this message is deleted"],
        "POST_DELETED: this message is deleted",
      ] as const,
    ]),
    ...Object.entries(issueComments).flatMap(([name, call]) => [
      [
        `${name} on no issue`,
        call,
        [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
        "NOT_FOUND: not found",
      ] as const,
      [
        `${name} on an issue that is not there, whose words stay`,
        call,
        [404, "ISSUE_NOT_FOUND", "issue not found"],
        "ISSUE_NOT_FOUND: issue not found",
      ] as const,
    ]),
    ...Object.entries(commentWrites).flatMap(([name, call]) => [
      [
        `${name} that is not there`,
        call,
        [404, "COMMENT_NOT_FOUND", `no comment has the id ${commentId}`],
        "NOT_FOUND: not found",
      ] as const,
      [
        `${name} that is not there, whose words stay`,
        call,
        [404, "COMMENT_NOT_FOUND", "comment not found"],
        "NOT_FOUND: comment not found",
      ] as const,
    ]),
    [
      "an edit of a comment by a prefix that starts no id",
      editComment("11111111"),
      [404, "COMMENT_NOT_FOUND", 'no comment whose id starts with "11111111"'],
      'NOT_FOUND: no comment whose id starts with "11111111"',
    ],
    [
      "an edit of a comment by a prefix without the hyphens of a uuid",
      editComment("abcdef123"),
      [404, "COMMENT_NOT_FOUND", "no comment has the id abcdef123"],
      "COMMENT_ID_INPUT: comment id must be a whole uuid or a unique prefix of 8 characters or more",
    ],
    [
      "an edit of a deleted comment, whose words are the same",
      editComment(commentId),
      [409, "POST_DELETED", "this comment is deleted"],
      "POST_DELETED: this comment is deleted",
    ],
    ...Object.entries({ ...issueComments, ...commentChanges }).flatMap(([name, call]) => [
      [
        `${name} in a plan whose role another session holds`,
        call,
        [403, "RUN_REPORT_FORBIDDEN", "another session holds the role"],
        "ROLE_HOLDER_FORBIDDEN: another session holds the role",
      ] as const,
      [
        `${name} in a plan that moved`,
        call,
        [409, "RUN_REPORT_CONFLICT", "the plan moved"],
        "STATE_STALE: the plan moved",
      ] as const,
      [
        `${name} that makes the document too large`,
        call,
        [413, "REQUEST_TOO_LARGE", "document too large to store"],
        "CAP_EXCEEDED: document too large to store",
      ] as const,
    ]),
    [
      "a round trip of text",
      (dispatch) => dispatch.markdownRoundTrip("# Notes\n"),
      [413, "REQUEST_TOO_LARGE", "document too large"],
      "CAP_EXCEEDED: document too large",
    ],
    [
      "a round trip of a file",
      (dispatch) => dispatch.fileRoundTrip(new Uint8Array([35])),
      [413, "REQUEST_TOO_LARGE", "document too large"],
      "CAP_EXCEEDED: document too large",
    ],
    ...Object.entries({
      "a comment": (dispatch: DispatchClient) =>
        dispatch.artifactComment("runbook-3", { body: "Looks good.", actor }),
      "a suggestion": (dispatch: DispatchClient) =>
        dispatch.artifactSuggest("runbook-3", { replace_with: "Looks good.", actor }),
    }).map(
      ([name, call]) =>
        [
          `${name} that its document cannot store`,
          call,
          [413, "REQUEST_TOO_LARGE", "document too large to store: 300 KiB of text"],
          "CAP_EXCEEDED: document too large to store: 300 KiB of text",
        ] as const
    ),
    [
      "an edit that makes a document too large to store",
      edit,
      [413, "REQUEST_TOO_LARGE", "operation 0: document too large to store: 11 MiB of text"],
      "CAP_EXCEEDED: operation 0: document too large to store: 11 MiB of text",
    ],
    [
      "an edit past the bound of a request, whose codes are the same",
      edit,
      [413, "REQUEST_TOO_LARGE", "request body too large"],
      "REQUEST_TOO_LARGE: request body too large",
    ],
    [
      "an edit of a plan whose role another session holds",
      edit,
      [403, "RUN_REPORT_FORBIDDEN", "another session holds the role"],
      "ROLE_HOLDER_FORBIDDEN: another session holds the role",
    ],
    [
      "an edit of a plan that moved",
      edit,
      [409, "RUN_REPORT_CONFLICT", "the plan moved"],
      "STATE_STALE: the plan moved",
    ],
    [
      "a comment past the bound of a request, whose codes are the same",
      (dispatch) => dispatch.artifactComment("runbook-3", { body: "Looks good.", actor }),
      [413, "REQUEST_TOO_LARGE", "request body too large"],
      "REQUEST_TOO_LARGE: request body too large",
    ],
  ];

  test.each(refusals)("%s", async (_name, call, [status, code, error], printed) => {
    answers.push((request) =>
      request.method === "GET" ? undefined : problemAnswer(status, { code, error })
    );

    expect(await refusalOf(call(client()))).toBe(printed);
  });

  test.each([
    [
      "a rename",
      rename,
      "PATCH /api/v2/artifacts/runbook-3",
      [409, "RUN_REPORT_CONFLICT", "the plan moved"],
      "STATE_STALE: the plan moved",
    ],
    [
      "a message on no issue",
      message,
      "POST /api/v2/issues/DSP-1/messages",
      [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
      "NOT_FOUND: not found",
    ],
    [
      "an edit of a message that is not there",
      corrections["an edit of a message"],
      "PATCH /api/v2/messages/message-1",
      [404, "MESSAGE_NOT_FOUND", "message not found"],
      "NOT_FOUND: message not found",
    ],
    [
      "a delete of a message that is not there",
      corrections["a delete of a message"],
      "DELETE /api/v2/messages/message-1",
      [404, "MESSAGE_NOT_FOUND", "no message has the id message-1"],
      "NOT_FOUND: not found",
    ],
    [
      "a comment on no issue",
      comment,
      "POST /api/v2/issues/DSP-1/comments",
      [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
      "NOT_FOUND: not found",
    ],
    [
      "an accept of a suggestion that is not there, whose words stay",
      accept,
      `PUT /api/v2/comments/${commentId}/state`,
      [404, "COMMENT_NOT_FOUND", "comment not found"],
      "NOT_FOUND: comment not found",
    ],
    [
      "a delete of a comment that is not there",
      commentWrites["a delete of a comment"],
      `DELETE /api/v2/comments/${commentId}`,
      [404, "COMMENT_NOT_FOUND", `no comment has the id ${commentId}`],
      "NOT_FOUND: not found",
    ],
    [
      "an unfollow of a thread that is not there",
      commentWrites["an unfollow of a thread"],
      `DELETE /api/v2/comments/${commentId}/followers/session-1`,
      [404, "COMMENT_NOT_FOUND", `no comment has the id ${commentId}`],
      "NOT_FOUND: not found",
    ],
  ] as const)(
    "so is the refusal of a retry after an answer that was lost, which keeps its path and its key: %s",
    async (_name, call, route, [status, code, error], printed) => {
      answers.push((request) => {
        if (request.method === "GET") return undefined;
        return routes(route).length === 1
          ? new Response("<html>502</html>", {
              status: 502,
              headers: { "Content-Type": "text/html" },
            })
          : problemAnswer(status, { code, error });
      });

      expect(await refusalOf(call(client()))).toBe(
        `DispatchWriteUnsettledError: ${printed} (the last of 2 attempts), and an earlier attempt of the write may have reached Dispatch, so it may or may not have taken effect. Dispatch finishes an attempt it received whatever this command does, so read the write back before you send it again: a new command sends it under a new key.`
      );
      expect(sent.map((request) => request.route)).toEqual([route, route]);
      expect(new Set(sent.map(({ key }) => key)).size).toBe(1);
    }
  );
});

describe("a refusal of a read is printed with the code and the words of /api/v2", () => {
  test.each([
    "only a document holds texts of The Spec",
    "version must be an integer from 1 to 2147483647",
  ])("the form of The Spec, refused because %s", async (error) => {
    answers.push((request) =>
      new URL(request.url).pathname === "/api/v2/artifacts/runbook-3/spec-form"
        ? problemAnswer(400, { code: "INVALID_INPUT", error })
        : undefined
    );

    expect(await refusalOf(client().specForm("runbook-3"))).toBe(`INVALID_INPUT: ${error}`);
  });

  test.each([
    [
      "of a document that is not there",
      () => problemAnswer(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }),
      "ARTIFACT_NOT_FOUND: artifact not found",
    ],
    [
      "of a document whose bytes this server cannot read",
      () =>
        problemAnswer(503, {
          code: "FILE_STORE_UNCONFIGURED",
          error: "no file store is configured",
        }),
      "FILE_STORE_UNCONFIGURED: no file store is configured",
    ],
    [
      "of a stored file, whose answer holds no text",
      () => Response.json({ ...RUNBOOK, kind: "file" }),
      "NOT_DOCUMENT: artifact is not a document",
    ],
  ])("a live text %s", async (_name, answer, printed) => {
    answers.push((request) => (textReadOf(request) === undefined ? undefined : answer()));

    expect(await refusalOf(client().docRead("runbook-3"))).toBe(printed);
    expect(await refusalOf(client().docReadWithBlocks("runbook-3"))).toBe(printed);
  });

  test.each([
    [
      "that is not there",
      () => problemAnswer(404, { code: "VERSION_NOT_FOUND", error: "runbook.md has no version 9" }),
      "VERSION_NOT_FOUND: runbook.md has no version 9",
    ],
    [
      "whose bytes this server cannot read",
      () =>
        problemAnswer(503, {
          code: "FILE_STORE_UNCONFIGURED",
          error: "no file store is configured",
        }),
      "FILE_STORE_UNCONFIGURED: no file store is configured",
    ],
  ])("a version %s", async (_name, answer, printed) => {
    answers.push((request) => (versionReadOf(request) === "runbook-3@9" ? answer() : undefined));

    expect(await refusalOf(client().docRead("runbook-3", 9))).toBe(printed);
  });

  test("the bytes of a stored file that this server cannot read", async () => {
    answers.push((request) =>
      new URL(request.url).pathname === "/api/v2/artifacts/runbook-3/versions/2"
        ? problemAnswer(503, {
            code: "FILE_STORE_UNCONFIGURED",
            error: "no file store is configured",
          })
        : undefined
    );

    expect(await refusalOf(client().fileVersion("runbook-3", 2))).toBe(
      "FILE_STORE_UNCONFIGURED: no file store is configured"
    );
  });
});
