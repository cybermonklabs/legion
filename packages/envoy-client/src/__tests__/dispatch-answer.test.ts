import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { askSummary } from "../dispatch-commands/render-item";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch answer` against a stub Dispatch: the ask read it makes first, and
// `POST /api/v1/asks/{id}/answer` answered as `answerAsk`
// (packages/envoy/internal/dispatch/api/ask_transitions.go) answers it, so each row pins what goes
// on the wire, what the command prints of Dispatch's answer, and that each refusal records
// nothing. The shape is `dispatch-review.test.ts`'s: one stub server driven through
// `runDispatchCli`, with a temporary state directory per row.

const makeDirectory = temporaryDirectories("dispatch-answer");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

/** The person the token names, whom Dispatch records every answer under. */
const PERSON = "alice@example.com";

const ASK_ID = "01234567-0000-4000-8000-000000000001";
const EDITED = "2026-12-01T10:00:00.123456Z";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];

/** The ask the stub serves: an open single-select question on DSP-1, with what a row sets. */
let ask: Record<string, unknown> = {};
/** The refusal the answer route answers next, or null for a recorded answer. */
let refusal: { readonly status: number; readonly code: string; readonly error: string } | null =
  null;

function question(fields: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: ASK_ID,
    issue_key: "DSP-1",
    artifact_id: null,
    author: { kind: "session", id: "ses-asker" },
    kind: "question",
    question: "Ship on Friday or hold until Monday?",
    options: [{ label: "Ship" }, { label: "Hold" }],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    edited_at: null,
    created_at: "2026-12-01T09:00:00Z",
    updated_at: "2026-12-01T09:00:00Z",
    ...fields,
  };
}

// Behind Dispatch's keyed layer: each 2xx to a write names the write's key back.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    const text = await request.text();
    const body: unknown = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, body });
    if (pathname === `/api/v1/asks/${ASK_ID}` && request.method === "GET") {
      return Response.json({ ask, replies: [], edits: [], answers: [], followers: [] });
    }
    if (pathname === `/api/v1/asks/${ASK_ID}/answer` && request.method === "POST") {
      if (refusal !== null) {
        return Response.json(
          { code: refusal.code, error: refusal.error },
          { status: refusal.status }
        );
      }
      // The answer as Dispatch records it: in the name of the person the token names, with the
      // session the body's actor names as its act.
      const sent = body as { selected: string[]; text: string | null };
      return Response.json({
        ...ask,
        state: "answered",
        answer: {
          user: PERSON,
          selected: sent.selected,
          text: sent.text,
          at: "2026-12-03T04:00:00Z",
          act: { session: "ses-1" },
        },
      });
    }
    if (pathname === "/api/v1/artifacts/artifact-notes" && request.method === "GET") {
      return Response.json({
        id: "artifact-notes",
        issue_key: null,
        project: "DSP",
        slug: "notes-md",
        name: "notes.md",
        kind: "doc",
      });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  ask = question();
  refusal = null;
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

/** The answers this run posted, each as its path and the body it carried. */
function posted(): { readonly path: string; readonly body: unknown }[] {
  return requests
    .filter((recorded) => recorded.method === "POST")
    .map(({ path, body }) => ({ path, body }));
}

const ANSWER = ["answer", "--ask", ASK_ID, "--option", "Ship", "--edited-at", "null"];

describe("dispatch answer", () => {
  test("an answer reads the ask, sends the options, the text, the edited_at given and the session actor, and prints what Dispatch recorded", async () => {
    ask = question({ edited_at: EDITED });
    const { code, stdout, stderr } = await run([
      "answer",
      "--ask",
      `dispatch://DSP-1/ask/${ASK_ID}`,
      "--option",
      "Hold",
      "--text",
      "Hold until the Monday freeze lifts.",
      "--edited-at",
      EDITED,
    ]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      `GET /api/v1/asks/${ASK_ID}`,
      `POST /api/v1/asks/${ASK_ID}/answer`,
    ]);
    // The body names the calling session, not the person the credential decides.
    expect(posted()).toEqual([
      {
        path: `/api/v1/asks/${ASK_ID}/answer`,
        body: {
          selected: ["Hold"],
          text: "Hold until the Monday freeze lifts.",
          expected_edited_at: EDITED,
          actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
        },
      },
    ]);
    expect(stdout.split("\n")).toEqual([
      `Answered ask ${ASK_ID} on DSP-1 as user ${PERSON}, acting through session ses-1.`,
      "Selected: Hold",
      'Text: "Hold until the Monday freeze lifts."',
      "",
    ]);
  });

  // The command's own read never stands in for the caller's: the edited_at it read is not sent.
  test("--edited-at null sends null, a text alone sends no option, and the read's edited_at is never sent in its place", async () => {
    ask = question({ edited_at: EDITED });
    const { code } = await run([
      "answer",
      "--ask",
      ASK_ID,
      "--text",
      "Ask the release manager.",
      "--edited-at",
      "null",
    ]);

    expect(code).toBe(0);
    expect(posted().map(({ body }) => body)).toEqual([
      {
        selected: [],
        text: "Ask the release manager.",
        expected_edited_at: null,
        actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
      },
    ]);
  });

  test("a 409 ASK_EDITED records nothing and names the read that shows the new wording", async () => {
    refusal = {
      status: 409,
      code: "ASK_EDITED",
      error:
        "the question changed after you reviewed it; review the latest version and confirm your answer",
    };

    const { code, stdout } = await run(ANSWER);

    expect(code).toBe(1);
    expect(stdout).toStartWith(
      "ASK_EDITED: the question changed after you reviewed it; review the latest version and confirm your answer"
    );
    expect(stdout).toContain(
      `ask ${ASK_ID} changed after you read it at edited_at null (never edited), so nothing was recorded`
    );
    expect(stdout).toContain(
      `read it again with dispatch read --ref dispatch://DSP-1/ask/${ASK_ID} and answer what it asks now`
    );
    // Dispatch's own refusal is final: the answer was sent once, and not again.
    expect(posted()).toHaveLength(1);
  });

  // An ask on a project document with no anchor: the read the refusal names is built from the
  // document the command reads, never left out.
  test("a 409 ASK_EDITED on a project document's ask names the read of it on that document", async () => {
    ask = question({ issue_key: null, artifact_id: "artifact-notes" });
    refusal = { status: 409, code: "ASK_EDITED", error: "the question changed" };

    const { code, stdout } = await run(ANSWER);

    expect(code).toBe(1);
    expect(stdout).toContain(
      `read it again with dispatch read --ref dispatch://DSP/artifact/notes-md/ask/${ASK_ID} and answer what it asks now`
    );
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      `GET /api/v1/asks/${ASK_ID}`,
      "GET /api/v1/artifacts/artifact-notes",
      `POST /api/v1/asks/${ASK_ID}/answer`,
    ]);
  });

  test.each([
    [
      403,
      "OAUTH_SCOPE_REQUIRED",
      "this request's credential does not hold the person scope, which this route requires",
    ],
    [400, "INVALID_ANSWER", "selected answers must be ask option labels"],
    [409, "ASK_CLOSED", "ask is already answered"],
    [409, "ASK_RESOLVED", "ask is already resolved"],
    [409, "ISSUE_CLOSED", "issue is closed"],
  ])(
    "a %i %s is printed with Dispatch's code and words, and exits 1",
    async (status, code, error) => {
      refusal = { status, code, error };

      const result = await run(ANSWER);

      expect(result.code).toBe(1);
      expect(result.stdout).toBe(`${code}: ${error}\n`);
      expect(posted()).toHaveLength(1);
    }
  );

  test("an approval request is refused after the read and before any write, naming the document's page and no command", async () => {
    ask = question({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
      approval: {
        artifact_id: "artifact-spec",
        name: "spec.md",
        version: 4,
        requested_version: 4,
      },
      approval_artifact: { project: "DSP", slug: "spec-md", name: "spec.md", primary: true },
    });

    const { code, stdout } = await run([
      "answer",
      "--ask",
      ASK_ID,
      "--option",
      "Approve",
      "--edited-at",
      "null",
    ]);

    expect(code).toBe(2);
    expect(stdout).toContain(
      `ask ${ASK_ID} is an approval request: its answer is a review of spec.md at version 4, which dispatch answer does not record.`
    );
    expect(stdout).toContain(
      "The person reviews that version on the document's page in Dispatch, which answers the request."
    );
    // AskGate does not review dispatch review, so the refusal hands the agent no such command.
    expect(stdout).not.toContain("dispatch review");
    expect(posted()).toEqual([]);
  });

  test("a reference that names another issue than the ask's is refused before any write", async () => {
    const { code, stdout } = await run([
      "answer",
      "--ask",
      `dispatch://DSP-2/ask/${ASK_ID}`,
      "--option",
      "Ship",
      "--edited-at",
      "null",
    ]);

    expect(code).toBe(2);
    expect(stdout).toContain(`names ask ${ASK_ID} on DSP-2, but it is on DSP-1`);
    expect(posted()).toEqual([]);
  });

  test.each([
    ["an id prefix", ["answer", "--ask", "01234567", "--option", "Ship", "--edited-at", "null"]],
    ["no --edited-at", ["answer", "--ask", ASK_ID, "--option", "Ship"]],
    ["neither an option nor a text", ["answer", "--ask", ASK_ID, "--edited-at", "null"]],
    ["a blank text alone", ["answer", "--ask", ASK_ID, "--text", "  ", "--edited-at", "null"]],
  ])("%s is refused before any request, with exit 2", async (_, argv) => {
    const { code } = await run(argv);

    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });
});

describe("dispatch read of an ask", () => {
  // `dispatch answer --edited-at` takes the time this line prints, or null where it prints none.
  test("prints the Edited: line an edited ask carries, and none for an ask nobody edited", () => {
    const read = (edited_at: string | null) =>
      askSummary(
        { ask: question({ edited_at }), replies: [], answers: [] } as never,
        `dispatch://DSP-1/ask/${ASK_ID}`,
        [],
        "no references",
        "no references"
      ).split("\n");

    expect(read(EDITED)).toContain(`Edited: ${EDITED}`);
    expect(read(null).filter((line) => line.startsWith("Edited:"))).toEqual([]);
  });
});
