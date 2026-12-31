import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { slugReadOf, textReadOf } from "../../test/document-reads";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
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

function problem(status: number, code: string, error: string): Response {
  return new Response(
    JSON.stringify({ type: "about:blank", title: code, status, detail: error, code, error }),
    { status, headers: { "Content-Type": "application/problem+json" } }
  );
}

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

function page(items: readonly unknown[]): Response {
  return Response.json({ items, limit: 200, offset: 0, total: items.length });
}

async function dispatchAnswer(request: Request): Promise<Response> {
  const { pathname } = new URL(request.url);
  switch (`${request.method} ${pathname}`) {
    case "GET /api/v2/projects/DSP/artifacts":
      return page(slugReadOf(request) === "projects/DSP/runbook-md" ? [RUNBOOK] : []);
    case "GET /api/v2/issues/DSP-1/artifacts":
    case "GET /api/v2/artifacts/runbook-3/asks":
    case "GET /api/v2/artifacts/runbook-3/comments":
      return page([]);
    case "GET /api/v2/artifacts/runbook-3/versions":
      return page([VERSION]);
    case "GET /api/v2/artifacts/runbook-3/versions/2":
      return Response.json({ ...VERSION, markdown: "# Runbook\n" });
    case "GET /api/v2/artifacts/runbook-3":
      return Response.json({
        ...RUNBOOK,
        blocks: [{ id: "p-1", type: "paragraph" }],
        ...(textReadOf(request) === undefined
          ? {}
          : { markdown: "# Runbook\n", version: 2, token: "sha256:live", delete_count: 1 }),
      });
    case "GET /api/v2/artifacts/runbook-3/reviews":
      return reviewsPage(request, [review(2)]);
    case "POST /api/v2/markdown-round-trips":
      return Response.json({ markdown: (await request.json()).markdown });
    case "POST /api/v2/markdown-file-round-trips": {
      const { file } = await request.json();
      return Response.json({ markdown: Buffer.from(file, "base64").toString("utf8") });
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
        routeAnswer("POST /api/v2/artifacts/{id}/asks", {
          id: "ask-1",
          artifact_id: RUNBOOK.id,
          issue_key: null,
          question: (await request.json()).question,
          urgency: "med",
        }),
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
    case "POST /api/v2/artifacts/runbook-3/edits":
      return Response.json(
        routeAnswer("POST /api/v2/artifacts/{id}/edits", {
          applied: 1,
          changed: true,
          lost_ops: [],
          token: "sha256:edited",
          written: "",
          version: { ...VERSION, number: 3 },
        })
      );
  }
  return problem(404, "NOT_FOUND", `no route for ${request.method} ${pathname}`);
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
      ["POST /api/v2/markdown-file-round-trips", "POST /api/v2/projects/DSP/artifacts"],
      "Uploaded notes.md as version 1, a document (kind doc; artifact slug notes-md; dispatch://DSP/artifact/notes-md)\n",
    ],
    [
      "ask",
      ["ask", ...RUNBOOK_FLAGS, "--question", "The runbook is ready. How should we publish it?"],
      ["POST /api/v2/artifacts/runbook-3/asks"],
      [
        "Asked ask-1 on DSP/runbook-md (urgency med): The runbook is ready. How should we publish it?",
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'runbook ready should'",
        "Before asking a person, run skill://dispatch-decision-support.",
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
    expect(routes("GET /api/v2/artifacts/runbook-3/reviews")).toEqual([
      "GET /api/v2/artifacts/runbook-3/reviews?limit=200&offset=0",
      "GET /api/v2/artifacts/runbook-3/reviews?limit=200&offset=199",
    ]);
  });

  test("doc-edit reads the blocks that a delete takes away", async () => {
    const { code, stdout } = await run([
      "doc-edit",
      ...RUNBOOK_FLAGS,
      "--ops-json",
      JSON.stringify([{ op: "delete", block: "p-1" }]),
    ]);

    expect(stdout).toBe(
      "Applied 1 ops (version 3)\nDocument token: sha256:edited\nDelete count: 1\n"
    );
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

    const { code, stdout } = await run([
      "doc-edit",
      ...RUNBOOK_FLAGS,
      "--ops-json",
      JSON.stringify([{ op: "delete", block: "p-1" }]),
    ]);

    expect(stdout).toContain("NOT_DOCUMENT: artifact is not a document");
    expect(code).toBe(1);
    expect(routes("POST ")).toEqual([]);
  });
});

describe("doc-edit passes the caller's precondition and what Dispatch answers for it", () => {
  const remove = [{ op: "delete", block: "p-1" }];
  const editArgv = (...rest: readonly string[]) => [
    "doc-edit",
    "--project",
    "DSP",
    "--artifact",
    "runbook-md",
    "--ops-json",
    JSON.stringify(remove),
    ...rest,
  ];

  test("an answer with no document token says to read the document again", async () => {
    answers.push((request) =>
      request.method === "POST"
        ? Response.json({
            applied: 1,
            changed: true,
            lost_ops: [],
            written: "",
            version: { ...VERSION, number: 3 },
          })
        : undefined
    );

    const { code, stdout } = await run(editArgv());

    expect(stdout).toStartWith("Applied 1 ops (version 3)\n");
    expect(stdout).not.toContain("Document token:");
    expect(stdout).toContain(
      "This edit did not carry the document's token, so read the document again before a delete.\n"
    );
    expect(code).toBe(0);
  });

  test("a refusal of a delete that names no token keeps its code and message, and no token is sent for the caller", async () => {
    const bodies: unknown[] = [];
    answers.push(async (request) => {
      if (request.method !== "POST") return undefined;
      bodies.push(await request.clone().json());
      return problem(428, "EDIT_PRECONDITION_REQUIRED", "a delete names the token that it read");
    });

    const { code, stdout } = await run(editArgv());

    expect(stdout).toContain("EDIT_PRECONDITION_REQUIRED: a delete names the token that it read");
    expect(code).toBe(1);
    expect(bodies).toHaveLength(1);
    expect(bodies[0]).not.toHaveProperty("precondition");
  });

  test("a given precondition is sent unchanged", async () => {
    const bodies: unknown[] = [];
    answers.push(async (request) => {
      if (request.method === "POST") bodies.push(await request.clone().json());
      return undefined;
    });
    const precondition = { document: "sha256:mine" };

    const { code, stdout } = await run(
      editArgv("--precondition-json", JSON.stringify(precondition), "--delete-count", "1")
    );

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Document token: sha256:edited\n");
    expect(bodies).toEqual([expect.objectContaining({ precondition, delete_count: 1 })]);
  });
});

describe("a read of a block of a document", () => {
  const argv = ["read", "--ref", "dispatch://DSP/artifact/runbook-md#b-p-1"];
  const node = {
    kind: "block",
    id: "DSP/runbook-md#p-1",
    block_id: "p-1",
    ref: "dispatch://DSP/artifact/runbook-md#b-p-1",
    changed_version: 2,
    changed_at: AT,
    text: "The page draws the asks.",
  };
  const answerBlocks = (blocks: () => Response, named: readonly object[] = [RUNBOOK]) => {
    answers.push((request) => {
      const { pathname, searchParams } = new URL(request.url);
      if (pathname === "/api/v1/references") return Response.json({ node, edges: [] });
      if (pathname === "/api/v2/projects/DSP/artifacts") {
        return searchParams.has("include")
          ? problem(409, "DOC_SCHEMA", "a document of this list is outside the document schema")
          : page(named);
      }
      return pathname === `/api/v2/artifacts/${RUNBOOK.id}` &&
        searchParams.get("include") === "blocks"
        ? blocks()
        : undefined;
    });
  };

  test("prints the type and the attributes of its own document, whatever another document of that name holds", async () => {
    const check = {
      id: "p-1",
      type: "check",
      from: 0,
      to: 9,
      token: "sha256:p",
      references: { comments: 0, asks: 0 },
      attributes: [{ name: "surface", kind: "enum", value: "cli" }],
    };
    answerBlocks(
      () => Response.json({ ...RUNBOOK, blocks: [check] }),
      [{ ...RUNBOOK, id: "runbook-4", slug: "runbook-md-2", name: "runbook-md" }, RUNBOOK]
    );

    const { code, stdout } = await run(argv);

    expect(stdout).toContain("Block: p-1\nType: check\n");
    expect(stdout).toContain("\nsurface: cli\n");
    expect(code).toBe(0);
  });

  test("fails with the refusal of the read of its blocks", async () => {
    answerBlocks(() => problem(403, "FORBIDDEN", "this token may not read documents"));

    const { code, stdout } = await run(argv);

    expect(stdout).toContain("FORBIDDEN: this token may not read documents");
    expect(code).toBe(1);
  });
});

test("a list at a time before its issue existed is empty, and any other refusal of it is kept", async () => {
  const asked = client();
  answers.push(() => problem(404, "ISSUE_NOT_FOUND", "no issue DSP-1"));
  expect(await asked.listIssueArtifacts("DSP-1", { asOf: AT })).toEqual([]);

  answers = [() => problem(404, "ISSUE_NOT_FOUND", "issue not found")];
  expect(await refusalOf(asked.listIssueArtifacts("DSP-1", { asOf: AT }))).toBe(
    "ISSUE_NOT_FOUND: issue not found"
  );
});

test("a blank --on of lenses is refused in the words of the one address that the command takes", async () => {
  const { code, stdout } = await run(["lenses", "--on", " "]);

  expect(stdout).toContain(
    "INVALID_QUERY: on is required: the dispatch:// address of the node whose lenses are read"
  );
  expect(code).toBe(1);
  expect(sent).toEqual([]);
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
  const edit = (dispatch: DispatchClient) => dispatch.docEdit("runbook-3", { ops: [], actor });
  const requestApproval = (dispatch: DispatchClient) =>
    dispatch.requestApproval("runbook-3", { summary: "The runbook is ready.", actor });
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
    ...Object.entries({ "an edit": edit, "an approval request": requestApproval }).flatMap(
      ([name, call]) => [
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
      ]
    ),
    [
      "an upload to an issue the caller cannot see, whose words are the same",
      uploads["an issue's upload"],
      [404, "ISSUE_NOT_FOUND", "issue not found"],
      "ISSUE_NOT_FOUND: issue not found",
    ],
    [
      "a lens",
      (dispatch) =>
        dispatch.invokeLens("DSP-1", { kind: "pre-mortem", on: "dispatch://DSP-1/spec", actor }),
      [404, "ISSUE_NOT_FOUND", "no issue DSP-1"],
      'NOT_FOUND: no node "dispatch://DSP-1/spec" under DSP-1',
    ],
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
      "an ask": (dispatch: DispatchClient) =>
        dispatch.artifactAsk("runbook-3", { question: "Is the runbook ready?", actor }),
      "an edit": edit,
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
      "an edit whose first operation its document cannot store",
      edit,
      [413, "REQUEST_TOO_LARGE", "operation 0: document too large to store: 300 KiB of text"],
      "CAP_EXCEEDED: operation 0: document too large to store: 300 KiB of text",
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
      request.method === "GET" ? undefined : problem(status, code, error)
    );

    expect(await refusalOf(call(client()))).toBe(printed);
  });

  const UNCONFIGURED = [503, "FILE_STORE_UNCONFIGURED", "no file store is configured"] as const;
  const STORE_UNAVAILABLE = "FILE_STORE_UNAVAILABLE: no file store is configured";
  const NO_VERSION = [404, "VERSION_NOT_FOUND", "the document has no such version"] as const;
  const versionReads = {
    "a version's text": (dispatch: DispatchClient, version: number) =>
      dispatch.docRead("runbook-3", version),
    "a version's bytes": (dispatch: DispatchClient, version: number) =>
      dispatch.fileVersion("runbook-3", version),
  };
  const refusedReads: (readonly [
    string,
    (dispatch: DispatchClient) => Promise<unknown>,
    readonly [number, string, string],
    string,
  ])[] = [
    ...Object.entries(versionReads).flatMap(([name, call]) => [
      [
        `${name} in a store that is not set`,
        (dispatch: DispatchClient) => call(dispatch, 2),
        UNCONFIGURED,
        STORE_UNAVAILABLE,
      ] as const,
      [
        `${name} in a store that failed`,
        (dispatch: DispatchClient) => call(dispatch, 2),
        [502, "FILE_STORE_UNAVAILABLE", "the file store failed"],
        "FILE_STORE_UNAVAILABLE: the file store failed",
      ] as const,
      [
        `${name} that the document lacks`,
        (dispatch: DispatchClient) => call(dispatch, 9),
        NO_VERSION,
        "NOT_FOUND: not found",
      ] as const,
      [
        `${name} past the last number a version can have`,
        (dispatch: DispatchClient) => call(dispatch, 2 ** 31),
        NO_VERSION,
        "INVALID_VERSION: version number must be from 1 to 2147483647",
      ] as const,
    ]),
    [
      "the text at a past time in a store that is not set",
      (dispatch) => dispatch.docRead("runbook-3", undefined, { asOf: AT }),
      UNCONFIGURED,
      STORE_UNAVAILABLE,
    ],
    [
      "the text of a document that is gone",
      (dispatch) => dispatch.docRead("runbook-3"),
      [404, "ARTIFACT_NOT_FOUND", "artifact not found"],
      "ARTIFACT_TEXT_NOT_FOUND: This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.",
    ],
    [
      "the spec form of version 0",
      (dispatch) => dispatch.specForm("runbook-3", 0),
      [400, "INVALID_QUERY", "version is from 1 to 2147483647"],
      "INVALID_QUERY: version must be a whole number of 1 or more",
    ],
  ];

  test.each(refusedReads)("%s", async (_name, call, [status, code, error], printed) => {
    answers.push(() => problem(status, code, error));

    expect(await refusalOf(call(client()))).toBe(printed);
  });

  test("so is the refusal of a retry after an answer that was lost, which keeps its path and its key", async () => {
    answers.push((request) => {
      if (request.method === "GET") return undefined;
      return routes("PATCH ").length === 1
        ? new Response("<html>502</html>", {
            status: 502,
            headers: { "Content-Type": "text/html" },
          })
        : problem(409, "RUN_REPORT_CONFLICT", "the plan moved");
    });

    expect(await refusalOf(rename(client()))).toBe(
      "DispatchWriteUnsettledError: STATE_STALE: the plan moved (the last of 2 attempts), and an earlier attempt of the write may have reached Dispatch, so it may or may not have taken effect. Dispatch finishes an attempt it received whatever this command does, so read the write back before you send it again: a new command sends it under a new key."
    );
    expect(routes("PATCH ")).toEqual(Array(2).fill("PATCH /api/v2/artifacts/runbook-3"));
    expect(new Set(sent.map(({ key }) => key)).size).toBe(1);
  });
});
