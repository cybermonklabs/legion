import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch answer` against a stub Dispatch: the ask read the command makes first, and
// `POST /api/v1/asks/{id}/answer` answered as `answerAsk`
// (packages/envoy/internal/dispatch/api/ask_transitions.go) answers it: the precondition
// `expected_edited_at` held against the ask's own `edited_at`, refused `409 ASK_EDITED` when the
// two differ, and the answer recorded in the name of the person the token names. The shape is
// `dispatch-review.test.ts`'s: one stub server driven through `runDispatchCli`, with a temporary
// state directory per row.

const makeDirectory = temporaryDirectories("dispatch-answer");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

/** The person the token names, whom Dispatch records every answer under. */
const PERSON = "alice@example.com";

const ASK_ID = "7430fab3-1c2d-4e5f-8a9b-0c1d2e3f4a5b";
const ASK_PATH = `/api/v1/asks/${ASK_ID}`;
const ANSWER_PATH = `${ASK_PATH}/answer`;
const EDITED_AT = "2026-11-28T10:00:00Z";
const ANSWERED_AT = "2026-11-29T07:00:00Z";
/** Dispatch's own words for an answer to a wording the caller did not read (`answerTransition`). */
const ASK_EDITED_WORDS =
  "the question changed after you reviewed it; review the latest version and confirm your answer";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];
/** The Authorization header of each request, in the order of `requests`. */
const authorizations: string[] = [];

/** An open question on DSP-1 with two options, never edited. */
function question(): Record<string, unknown> {
  return {
    id: ASK_ID,
    issue_key: "DSP-1",
    artifact_id: null,
    author: { kind: "session", id: "ses-asker" },
    kind: "question",
    question: "Ship the release on Friday, or hold it for the staging soak?",
    options: [
      { label: "Ship", description: "Release Friday." },
      { label: "Hold", description: "Wait one day for the soak." },
    ],
    multiple: true,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 1,
    created_at: "2026-11-28T09:00:00Z",
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on: "human",
    edited_at: null,
  };
}

/** The ask as Dispatch holds it now. */
let stored: Record<string, unknown> = question();
/** A rewording another writer makes right after the command's read, or null for none. */
let editAfterRead: string | null = null;
let refusal: { path: string; code: string; status: number } | undefined;
let answerFault: "state" | "act" | undefined;
let refuseMetadataAfterWrite = false;

const DOCUMENT = {
  id: "artifact-runbook",
  project: "DSP",
  issue_key: null,
  slug: "runbook-md",
  name: "runbook.md",
  kind: "doc",
  versions: [],
};

// Behind Dispatch's keyed layer: each 2xx to a write names the write's key back.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    const text = await request.text();
    const body: unknown = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, body });
    authorizations.push(request.headers.get("Authorization") ?? "");
    if (refusal?.path === pathname) {
      return Response.json(
        { code: refusal.code, error: "The server refused this call" },
        { status: refusal.status }
      );
    }
    if (
      pathname === "/api/v1/artifacts/artifact-runbook" ||
      pathname === "/api/v1/artifacts/another-document" ||
      pathname === "/api/v1/projects/DSP/artifacts/runbook-md"
    ) {
      if (refuseMetadataAfterWrite && stored.state === "answered") {
        return Response.json(
          { code: "NOT_FOUND", error: "Document no longer readable" },
          { status: 404 }
        );
      }
      return Response.json({
        ...DOCUMENT,
        id: pathname.endsWith("another-document") ? "another-document" : DOCUMENT.id,
      });
    }
    if (pathname === ASK_PATH && request.method === "GET") {
      const read = { ask: { ...stored }, replies: [], edits: [] };
      if (editAfterRead !== null) {
        stored = {
          ...stored,
          question: "Ship the release on Monday, or hold it for the staging soak?",
          edited_at: editAfterRead,
        };
      }
      return Response.json(read);
    }
    if (pathname === ANSWER_PATH && request.method === "POST") {
      const sent = body as {
        readonly selected?: string[] | null;
        readonly text?: string | null;
        readonly expected_edited_at?: string | null;
      };
      if (sent.expected_edited_at !== stored.edited_at) {
        return Response.json({ code: "ASK_EDITED", error: ASK_EDITED_WORDS }, { status: 409 });
      }
      stored = {
        ...stored,
        state: "answered",
        answer: {
          user: PERSON,
          selected: sent.selected ?? [],
          text: sent.text ?? null,
          at: ANSWERED_AT,
          act: { session: "ses-1" },
        },
      };
      const answered = { ...stored };
      if (answerFault === "state") delete answered.state;
      if (answerFault === "act")
        answered.answer = { ...(stored.answer as object), act: "not-an-act" };
      return Response.json(answered);
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  authorizations.length = 0;
  stored = question();
  editAfterRead = null;
  stateDir = makeDirectory();
  refusal = undefined;
  answerFault = undefined;
  refuseMetadataAfterWrite = false;
  resetAdviceMemory();
});

async function run(
  argv: readonly string[],
  extra: Record<string, string | undefined> = {},
  stdin = ""
): Promise<{ code: number; stdout: string; stderr: string }> {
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
      ...extra,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => (path === "-" ? stdin : readFileSync(path, "utf-8")),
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

/** What every answer of this test names as the session that made it: the session, with the
 *  origin every session actor carries (its machine, host and directory). */
const SESSION_ACTOR = expect.objectContaining({ kind: "session", id: "ses-1" });

describe("dispatch answer", () => {
  test("an answer with one option reads the ask, then posts the option, no text and the ask's edited_at (null: never edited), and prints what Dispatch recorded", async () => {
    const { code, stdout, stderr } = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      `GET ${ASK_PATH}`,
      `POST ${ANSWER_PATH}`,
    ]);
    expect(posted()).toEqual([
      {
        path: ANSWER_PATH,
        body: { selected: ["Ship"], text: null, expected_edited_at: null, actor: SESSION_ACTOR },
      },
    ]);
    expect(stdout).toBe(
      `Answered ask ${ASK_ID} on DSP-1 as user ${PERSON}, acting through session ses-1.\nSelected: Ship\n`
    );
  });

  test("an answer with text alone, read from --text-file, sends no option and the edited_at the read gave", async () => {
    stored = { ...question(), edited_at: EDITED_AT };
    const file = `${stateDir}/answer.md`;
    await Bun.write(file, "Hold it: the soak found a leak on Thursday.\n");

    const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--text-file", file]);

    expect(code, stdout).toBe(0);
    expect(posted()).toEqual([
      {
        path: ANSWER_PATH,
        body: {
          selected: [],
          text: "Hold it: the soak found a leak on Thursday.\n",
          expected_edited_at: EDITED_AT,
          actor: SESSION_ACTOR,
        },
      },
    ]);
    expect(stdout).toBe(
      `Answered ask ${ASK_ID} on DSP-1 as user ${PERSON}, acting through session ses-1.\nText: "Hold it: the soak found a leak on Thursday.\\n"\n`
    );
  });

  test("an answer with two options and text from stdin sends both options and the text", async () => {
    const { code, stdout } = await run(
      ["answer", "--ask", ASK_ID, "--option", "Ship", "--option", "Hold", "--text-file", "-"],
      {},
      "Ship the web client, hold the daemon."
    );

    expect(code, stdout).toBe(0);
    expect(posted()).toEqual([
      {
        path: ANSWER_PATH,
        body: {
          selected: ["Ship", "Hold"],
          text: "Ship the web client, hold the daemon.",
          expected_edited_at: null,
          actor: SESSION_ACTOR,
        },
      },
    ]);
    expect(stdout).toBe(
      `Answered ask ${ASK_ID} on DSP-1 as user ${PERSON}, acting through session ses-1.\nSelected: Ship, Hold\nText: "Ship the web client, hold the daemon."\n`
    );
  });

  test("an answer that names neither an option nor text is refused before any request", async () => {
    const { code, stdout } = await run(["answer", "--ask", ASK_ID]);

    expect(code).toBe(2);
    expect(stdout).toStartWith("dispatch answer was not called:");
    expect(stdout).toContain("An answer gives at least one option or a text");
    expect(requests).toEqual([]);
  });

  for (const flags of [["--token-file", "-"], ["--token-file=-"]]) {
    test(`${flags.join(" ")} is a usage error even when a file named dash exists`, async () => {
      writeFileSync(join(stateDir, "-"), TOKEN, { mode: 0o600 });
      const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--option", "Ship", ...flags]);

      expect(code, stdout).toBe(2);
      expect(stdout).toStartWith("dispatch answer was not called:");
      expect(stdout).toContain("--token-file needs the path of a file");
      expect(requests).toEqual([]);
      expect(stored.state).toBe("open");
      expect(stored.answer).toBeNull();
    });
  }

  for (const editedAt of ["", "yesterday", "2026-11-28T10:00Z", "2026-11-31T10:00:00Z"]) {
    for (const operand of ["--edited-at", "--edited-at-file"]) {
      test(`${operand} ${JSON.stringify(editedAt)} is a usage error before any request`, async () => {
        const { code, stdout } = await run(
          [
            "answer",
            "--ask",
            ASK_ID,
            "--option",
            "Ship",
            operand,
            operand.endsWith("-file") ? "-" : editedAt,
          ],
          {},
          editedAt
        );

        expect(code, stdout).toBe(2);
        expect(stdout).toStartWith("dispatch answer was not called:");
        expect(stdout).toContain("--edited-at");
        expect(stdout).toContain("RFC 3339");
        expect(stdout).toContain("literal null");
        expect(requests).toEqual([]);
        expect(stored.state).toBe("open");
        expect(stored.answer).toBeNull();
      });
    }
  }

  for (const reviewed of [EDITED_AT, "null"]) {
    test(`--edited-at ${reviewed} refuses an edit before the command reads the ask, keeping it unanswered`, async () => {
      stored = { ...question(), edited_at: "2026-11-29T06:59:00Z" };
      const result = await run([
        "answer",
        "--ask",
        ASK_ID,
        "--option",
        "Ship",
        "--edited-at",
        reviewed,
      ]);

      expect(result.code, result.stdout).toBe(1);
      expect(result.stdout).toStartWith(`ASK_EDITED: ${ASK_EDITED_WORDS}`);
      expect(result.stdout).toContain(`edited_at ${reviewed}`);
      expect(result.stdout).toContain("nothing was recorded");
      expect(result.stdout).toContain(`dispatch read --ref dispatch://DSP-1/ask/${ASK_ID}`);
      expect(posted()[0]?.body).toMatchObject({
        expected_edited_at: reviewed === "null" ? null : EDITED_AT,
      });
      expect(stored.state).toBe("open");
      expect(stored.answer).toBeNull();
    });
  }

  test("--edited-at still refuses an edit after the command reads the judged revision", async () => {
    stored = { ...question(), edited_at: EDITED_AT };
    editAfterRead = "2026-11-29T06:59:00Z";
    const result = await run([
      "answer",
      "--ask",
      ASK_ID,
      "--option",
      "Ship",
      "--edited-at",
      EDITED_AT,
    ]);

    expect(result.code, result.stdout).toBe(1);
    expect(result.stdout).toStartWith(`ASK_EDITED: ${ASK_EDITED_WORDS}`);
    expect(stored.state).toBe("open");
    expect(stored.answer).toBeNull();
    expect(posted()[0]?.body).toMatchObject({ expected_edited_at: EDITED_AT });
  });

  for (const reviewed of [
    EDITED_AT,
    "null",
    "2026-11-28T10:00:00.123456789Z",
    "2026-11-28T12:00:00+02:00",
  ]) {
    test(`--edited-at ${reviewed} answers an unchanged judged revision`, async () => {
      stored = { ...question(), edited_at: reviewed === "null" ? null : reviewed };
      const result = await run([
        "answer",
        "--ask",
        ASK_ID,
        "--option",
        "Ship",
        "--edited-at",
        reviewed,
      ]);

      expect(result.code, result.stdout).toBe(0);
      expect(stored.state).toBe("answered");
      expect(posted()[0]?.body).toMatchObject({
        expected_edited_at: reviewed === "null" ? null : reviewed,
      });
    });
  }

  test("an ask edited between the read and the write is refused ASK_EDITED, nothing is recorded, and the refusal says to read it again", async () => {
    stored = { ...question(), edited_at: EDITED_AT };
    editAfterRead = "2026-11-29T06:59:00Z";

    const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);

    expect(code).toBe(1);
    // The write named the wording the command read; Dispatch held it against the newer one.
    expect(posted()).toEqual([
      {
        path: ANSWER_PATH,
        body: {
          selected: ["Ship"],
          text: null,
          expected_edited_at: EDITED_AT,
          actor: SESSION_ACTOR,
        },
      },
    ]);
    expect(stored.state).toBe("open");
    expect(stdout).toStartWith(`ASK_EDITED: ${ASK_EDITED_WORDS}`);
    expect(stdout).toContain(
      `ask ${ASK_ID} changed after this command read it at edited_at ${EDITED_AT}, so nothing was recorded`
    );
    expect(stdout).toContain(`dispatch read --ref dispatch://DSP-1/ask/${ASK_ID}`);
  });

  test("an approval request is refused with exit 2 before anything is posted, naming the dispatch review that reviews its document", async () => {
    stored = {
      ...question(),
      kind: "approval",
      question: "Approve spec.md at version 4?",
      options: [{ label: "Approve" }, { label: "Request changes" }],
      multiple: false,
      approval: {
        artifact_id: "artifact-spec",
        name: "spec.md",
        version: 4,
        requested_version: 4,
      },
      approval_artifact: { project: "DSP", slug: "spec-md", name: "spec.md", primary: true },
    };

    const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--option", "Approve"]);

    expect(code).toBe(2);
    expect(stdout).toStartWith("dispatch answer was not called: 1 problem");
    expect(stdout).toContain(
      `ask ${ASK_ID} is an approval request: its answer is a review of spec.md at version 4`
    );
    expect(stdout).toContain(
      "dispatch review --issue DSP-1 --version 4 --verdict <approved|changes_requested>"
    );
    expect(posted()).toEqual([]);
    expect(stored.state).toBe("open");
  });

  test("an approval request on another document of the issue names that document in the review", async () => {
    stored = {
      ...question(),
      kind: "approval",
      question: "Approve design.md at version 2?",
      approval: {
        artifact_id: "artifact-design",
        name: "design.md",
        version: 2,
        requested_version: 2,
      },
      approval_artifact: { project: "DSP", slug: "design-md", name: "design.md", primary: false },
    };

    const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--option", "Approve"]);

    expect(code).toBe(2);
    expect(stdout).toContain(
      "dispatch review --issue DSP-1 --artifact artifact-design --version 2 --verdict <approved|changes_requested>"
    );
    expect(posted()).toEqual([]);
  });

  // A project document's request is reviewed with `--project <KEY> --artifact <slug>`, the
  // document's current slug (`approval_artifact`, hydrated live).
  test("an approval request on a project document names the dispatch review --project that reviews it", async () => {
    stored = {
      ...question(),
      issue_key: null,
      artifact_id: "artifact-runbook",
      kind: "approval",
      question: "Approve runbook.md at version 3?",
      approval: {
        artifact_id: "artifact-runbook",
        name: "runbook.md",
        version: 3,
        requested_version: 3,
      },
      approval_artifact: { project: "DSP", slug: "runbook-md", name: "runbook.md", primary: false },
    };

    const { code, stdout } = await run(["answer", "--ask", ASK_ID, "--option", "Approve"]);

    expect(code).toBe(2);
    expect(stdout).toContain(
      `ask ${ASK_ID} is an approval request: its answer is a review of runbook.md at version 3`
    );
    expect(stdout).toContain(
      "dispatch review --project DSP --artifact runbook-md --version 3 --verdict <approved|changes_requested>"
    );
    expect(stdout).not.toContain("page");
    expect(posted()).toEqual([]);
  });

  // The owner's token, given for one call with `--token-file`, is the bearer of the read and of the
  // write alike, over the broker route DISPATCH_TOKEN_BROKER=1 forces and the bearer the shell
  // holds: C10's answer made inside a session in the owner's name.
  test("--token-file is the bearer of both the read and the write, over the session's own credential", async () => {
    const owner = fixtureSecret("owner");
    const tokenFile = `${stateDir}/owner-token`;
    await Bun.write(tokenFile, `${owner}\n`);
    const projected = `${stateDir}/projected-token`;
    await Bun.write(projected, `${fixtureSecret("proj")}\n`);

    const { code, stdout } = await run(
      ["answer", "--ask", ASK_ID, "--option", "Hold", "--token-file", tokenFile],
      {
        DISPATCH_TOKEN_BROKER: "1",
        AGENT_SECRETS_URL: "http://127.0.0.1:9",
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
      }
    );

    expect(code, stdout).toBe(0);
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      `GET ${ASK_PATH}`,
      `POST ${ANSWER_PATH}`,
    ]);
    expect(authorizations).toEqual([`Bearer ${owner}`, `Bearer ${owner}`]);
    expect(stdout).not.toContain(owner);
  });

  test("an ask named by a prefix or by a reference to a comment is refused before any request", async () => {
    for (const ask of ["7430fab3", `dispatch://DSP-1/comment/${ASK_ID}`]) {
      requests.length = 0;
      const { code, stdout } = await run(["answer", "--ask", ask, "--option", "Ship"]);
      expect(code, ask).toBe(2);
      expect(stdout, ask).toStartWith("dispatch answer was not called:");
      expect(requests, ask).toEqual([]);
    }
  });
  test("blank answer text with an option is sent as null", async () => {
    const result = await run([
      "answer",
      "--ask",
      ASK_ID,
      "--option",
      "Ship",
      "--text",
      " \u2003\n",
    ]);
    expect(result.code, result.stdout).toBe(0);
    expect(posted()[0]?.body).toMatchObject({ selected: ["Ship"], text: null });
  });

  for (const fault of ["state", "act"] as const) {
    test(`a successful write with a malformed ${fault} is reported as landed without its answer`, async () => {
      answerFault = fault;
      const result = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);
      expect(result.code, result.stdout).toBe(0);
      expect(result.stdout).toContain("ANSWER_LOST");
      expect(result.stdout).not.toContain("Answered ask");
      expect(posted()).toHaveLength(1);
    });
  }

  for (const owner of ["issue", "document"] as const) {
    for (const matches of [true, false]) {
      test(`${owner} ask reference ${matches ? "answers its ask" : "refuses another owner's ask before POST"}`, async () => {
        const reference =
          owner === "issue"
            ? `dispatch://${matches ? "DSP-1" : "DSP-2"}/ask/${ASK_ID}`
            : `dispatch://DSP/artifact/runbook-md/ask/${ASK_ID}`;
        if (owner === "document")
          stored = {
            ...question(),
            issue_key: null,
            artifact_id: matches ? DOCUMENT.id : "another-document",
          };
        const result = await run(["answer", "--ask", reference, "--option", "Ship"]);
        expect(result.code, result.stdout).toBe(matches ? 0 : 2);
        expect(posted()).toHaveLength(matches ? 1 : 0);
        expect(stored.state).toBe(matches ? "answered" : "open");
      });
    }
  }

  test("document metadata cannot turn an already recorded answer into a failure", async () => {
    stored = { ...question(), issue_key: null, artifact_id: DOCUMENT.id };
    refuseMetadataAfterWrite = true;
    const result = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toStartWith(`Answered ask ${ASK_ID}`);
    expect(stored.state).toBe("answered");
    expect(posted()).toHaveLength(1);
  });

  for (const code of ["OAUTH_SCOPE_REQUIRED", "INVALID_ANSWER", "ASK_CLOSED", "ASK_RESOLVED"]) {
    test(`an answer preserves the server's ${code} refusal`, async () => {
      refusal = { path: ANSWER_PATH, code, status: code === "OAUTH_SCOPE_REQUIRED" ? 403 : 409 };
      const result = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);
      expect(result.code).toBe(1);
      expect(result.stdout).toStartWith(`${code}:`);
      expect(result.stdout).not.toContain("Answered ask");
      expect(stored.state).toBe("open");
      expect(posted()).toHaveLength(1);
    });
  }

  test("a failed ask read never posts an answer", async () => {
    refusal = { path: ASK_PATH, code: "ASK_NOT_FOUND", status: 404 };
    const result = await run(["answer", "--ask", ASK_ID, "--option", "Ship"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("ASK_NOT_FOUND");
    expect(posted()).toEqual([]);
  });
});
