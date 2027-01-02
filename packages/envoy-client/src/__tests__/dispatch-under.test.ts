import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("dispatch-under");

const TOKEN = fixtureSecret("dsp");
const ASK = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";
const COMMENT = "0f050a24-7f30-47f7-953c-8dd0597615c8";
const MESSAGE = "652aec73-6214-46c0-a230-3b21a0466990";
const REQUIREMENT = "3c9e8f1a-2b4d-4e6f-8a0b-1c2d3e4f5a6b";
const ADVICE = { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] };

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: Record<string, unknown> | undefined;
}

const requests: Recorded[] = [];
let stateDir = "";
let olderServer = false;

beforeEach(() => {
  requests.length = 0;
  olderServer = false;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

function keyed(answer: Response, request: Request): Response {
  const key = request.headers.get("Idempotency-Key");
  if (key !== null) answer.headers.set("Idempotency-Key", key);
  return answer;
}

function placedUnder(body: Record<string, unknown> | undefined): unknown {
  return (
    body?.["under"] ?? (typeof body?.["responds_to"] === "string" ? "dispatch://DSP-1" : undefined)
  );
}

function commentAnswer(under: unknown): Record<string, unknown> {
  const base = { id: "comment-1", issue_key: "DSP-1", advice: ADVICE };
  if (olderServer) return base;
  if (under === `dispatch://DSP-1/ask/${ASK}`) {
    return { ...base, ask_id: ASK, ask_waiting_on: "human" };
  }
  if (under === `dispatch://DSP-1/comment/${COMMENT}`) return { ...base, reply_to: COMMENT };
  if (under === `dispatch://DSP-1/message/${MESSAGE}`) return { ...base, reply_to: MESSAGE };
  return typeof under === "string" ? { ...base, under } : base;
}

const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const { pathname, searchParams } = new URL(request.url);
  const text = await request.text();
  const body = text === "" ? undefined : (JSON.parse(text) as Record<string, unknown>);
  if (searchParams.has("dry_run")) {
    return Response.json({ id: body?.["comparison"], outcome: "passed" });
  }
  requests.push({ method: request.method, path: pathname, body });
  if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/comments") {
    const marked = body?.["note"] === true && !olderServer ? { note: true } : {};
    return keyed(
      Response.json({ ...commentAnswer(placedUnder(body)), ...marked }, { status: 201 }),
      request
    );
  }
  if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/asks") {
    return keyed(
      Response.json(
        {
          id: "ask-a",
          issue_key: "DSP-1",
          question: body?.["question"],
          urgency: "med",
          advice: ADVICE,
          ...(typeof placedUnder(body) === "string" && !olderServer
            ? { under: placedUnder(body) }
            : {}),
        },
        { status: 201 }
      ),
      request
    );
  }
  return Response.json({ error: "not found", code: "NOT_FOUND" }, { status: 404 });
}) as typeof fetch;

async function run(
  argv: readonly string[]
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout, stderr };
}

function posted(): Recorded[] {
  return requests.filter((request) => request.method === "POST");
}

describe("dispatch comment --note", () => {
  const typed = ["comment", "--issue", "DSP-1", "--note", "--body", "The release is out."];
  const lost =
    "This Dispatch server predates note, so the comment has no mark: unless it names a person, it stands under Agents in the issue's Conversation, not under All. To reach a person, name them with dispatch comment --mention-person <login>.";

  test("the comment carries note, and only a server that does not know it gets the line that says where the comment stands", async () => {
    for (const older of [false, true]) {
      requests.length = 0;
      olderServer = older;
      const { code, stdout } = await run(typed);
      expect(code, stdout).toBe(0);
      expect(stdout).toStartWith("Posted comment comment-1");
      expect(stdout.split("\n").filter((line) => line === lost)).toHaveLength(older ? 1 : 0);
      expect(
        posted().map(({ path, body }) => ({ path, note: body?.["note"], body: body?.["body"] }))
      ).toEqual([
        { path: "/api/v2/issues/DSP-1/comments", note: true, body: "The release is out." },
      ]);
    }
  });

  test("a comment without it sends no note and gets no such line from an older server", async () => {
    olderServer = true;
    const { code, stdout } = await run(typed.filter((word) => word !== "--note"));
    expect(code, stdout).toBe(0);
    expect(stdout).not.toContain("under Agents");
    expect(posted().map(({ body }) => Object.hasOwn(body ?? {}, "note"))).toEqual([false]);
  });

  test.each([
    ["a person's name", ["--mention-person", "bob@example.com"]],
    ["a role's name", ["--mention-role", "reviewer"]],
    ["an answer to a comment", ["--reply-to", COMMENT]],
    ["an answer to an ask", ["--reply-to-ask", ASK]],
    ["a quoted passage", ["--artifact", "spec", "--quote", "A passage."]],
  ])("with %s it is refused before anything is sent", async (_name, beside) => {
    const { code, stdout } = await run([...typed, ...beside]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain("note marks a comment that is for everyone on the issue");
    expect(requests).toEqual([]);
  });
});

describe("dispatch comment --under", () => {
  test("under the issue, the comment carries under and the confirmation names it", async () => {
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      "dispatch://DSP-1",
      "--body",
      "Top of the tree.",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith("Posted comment comment-1 under dispatch://DSP-1");
    expect(posted()).toEqual([
      {
        method: "POST",
        path: "/api/v2/issues/DSP-1/comments",
        body: expect.objectContaining({ body: "Top of the tree.", under: "dispatch://DSP-1" }),
      },
    ]);
  });

  test("under an ask, the comment carries under and Dispatch makes it the ask's reply", async () => {
    const under = `dispatch://DSP-1/ask/${ASK}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      under,
      "--body",
      "On it.",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith(
      `Replied on ask ${ASK} (comment comment-1; ask now waiting on human)`
    );
    const [comment] = posted();
    expect(comment?.path).toBe("/api/v2/issues/DSP-1/comments");
    expect(comment?.body).toMatchObject({ body: "On it.", under });
    expect(comment?.body).not.toHaveProperty("ask_id");
  });

  test("under a comment, the comment carries under", async () => {
    const under = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      under,
      "--body",
      "Agreed.",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith("Posted comment comment-1");
    expect(posted().map((request) => [request.path, request.body?.["under"]])).toEqual([
      ["/api/v2/issues/DSP-1/comments", under],
    ]);
  });

  test("under a message, the comment goes to the issue's comments and is printed as a comment", async () => {
    const under = `dispatch://DSP-1/message/${MESSAGE}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      under,
      "--body",
      "Seen.",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith("Posted comment comment-1");
    expect(posted()).toEqual([
      {
        method: "POST",
        path: "/api/v2/issues/DSP-1/comments",
        body: expect.objectContaining({ body: "Seen.", under }),
      },
    ]);
  });

  test("under names the issue when no selector does", async () => {
    const { code, stdout } = await run([
      "comment",
      "--under",
      `dispatch://DSP-1/comment/${COMMENT}`,
      "--body",
      "Agreed.",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted().map((request) => request.path)).toEqual(["/api/v2/issues/DSP-1/comments"]);
  });

  test("under an ask takes turn, as a reply to the ask does", async () => {
    const { code, stdout } = await run([
      "comment",
      "--under",
      `dispatch://DSP-1/ask/${ASK}`,
      "--turn",
      "agent",
      "--body",
      "Still on it.",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted()[0]?.body).toMatchObject({
      under: `dispatch://DSP-1/ask/${ASK}`,
      turn: "agent",
    });
  });

  test("under that names no issue, without --issue, says so", async () => {
    const { code, stdout } = await run(["comment", "--under", "garbage text", "--body", "x"]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain('under "garbage text" names no issue');
    expect(posted()).toEqual([]);
  });

  test("a server older than under is reported, not taken as placed", async () => {
    olderServer = true;
    const { code, stdout, stderr } = await run([
      "comment",
      "--under",
      `dispatch://DSP-1/ask/${ASK}`,
      "--body",
      "Placed?",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(`${stdout}${stderr}`).toContain(
      `Dispatch posted comment comment-1 without its place under dispatch://DSP-1/ask/${ASK}: this Dispatch server predates under`
    );
  });

  test("under beside reply_to is refused before anything is sent", async () => {
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      "dispatch://DSP-1",
      "--reply-to",
      COMMENT,
      "--body",
      "Seen.",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain("under places the comment in its issue's conversation tree");
    expect(posted()).toEqual([]);
  });

  test("under a node of another issue than --issue or --ref names is refused before anything is sent", async () => {
    const under = `dispatch://DSP-1/message/${MESSAGE}`;
    const byIssue = await run(["comment", "--issue", "DSP-2", "--under", under, "--body", "Seen."]);
    expect(byIssue.code, byIssue.stdout).toBe(2);
    expect(byIssue.stdout).toContain(
      `issue DSP-2 and under ${under} name two issues; --under ${under} alone writes on DSP-1`
    );
    const byRef = await run([
      "comment",
      "--ref",
      "dispatch://DSP-2",
      "--under",
      under,
      "--body",
      "Seen.",
    ]);
    expect(byRef.code, byRef.stdout).toBe(2);
    expect(byRef.stdout).toContain(
      `ref dispatch://DSP-2 and under ${under} name two issues; --under ${under} alone writes on DSP-1`
    );
    expect(posted()).toEqual([]);
  });

  test("under a requirement, the comment carries under", async () => {
    const under = `dispatch://requirement/${REQUIREMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      under,
      "--body",
      "Why only the saved rows?",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith(`Posted comment comment-1 under ${under}`);
    expect(posted().map((request) => [request.path, request.body?.["under"]])).toEqual([
      ["/api/v2/issues/DSP-1/comments", under],
    ]);
  });

  test("after places the comment right below a node under the same node", async () => {
    const after = `dispatch://DSP-1/ask/${ASK}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--under",
      "dispatch://DSP-1",
      "--after",
      after,
      "--body",
      "Second at the top.",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted()).toEqual([
      {
        method: "POST",
        path: "/api/v2/issues/DSP-1/comments",
        body: expect.objectContaining({ under: "dispatch://DSP-1", after }),
      },
    ]);
  });

  test("after without under is refused before anything is sent", async () => {
    const alone = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--after",
      `dispatch://DSP-1/ask/${ASK}`,
      "--body",
      "Where?",
    ]);
    expect(alone.code, alone.stdout).toBe(2);
    expect(alone.stdout).toContain("after goes with under");
    expect(posted()).toEqual([]);
  });

  test("responds_to alone names the issue, and Dispatch places the comment beside that row", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--responds-to",
      respondsTo,
      "--body",
      "Then the saved file is the state.",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith("Posted comment comment-1 under dispatch://DSP-1");
    expect(posted().map((request) => request.path)).toEqual(["/api/v2/issues/DSP-1/comments"]);
    expect(posted()[0]?.body).toMatchObject({ responds_to: respondsTo });
    expect(posted()[0]?.body).not.toHaveProperty("under");
  });

  test("under and responds_to go together", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--under",
      "dispatch://DSP-1",
      "--responds-to",
      respondsTo,
      "--body",
      "Then the saved file is the state.",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted()[0]?.body).toMatchObject({ under: "dispatch://DSP-1", responds_to: respondsTo });
  });

  test("responds_to beside reply_to is refused before anything is sent", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const beside = await run([
      "comment",
      "--issue",
      "DSP-1",
      "--responds-to",
      respondsTo,
      "--reply-to",
      COMMENT,
      "--body",
      "Seen.",
    ]);
    expect(beside.code, beside.stdout).toBe(2);
    expect(beside.stdout).toContain(
      "responds_to places the comment beside an earlier ask or comment"
    );
    expect(posted()).toEqual([]);
  });

  test("turn with responds_to alone is refused, and the refusal says to add under", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--responds-to",
      respondsTo,
      "--turn",
      "agent",
      "--body",
      "Still on it.",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(
      "With responds_to, add under with the address of the ask that the row responds_to names stands under."
    );
    expect(posted()).toEqual([]);
  });

  test("responds_to of another issue than --issue names is refused before anything is sent", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "comment",
      "--issue",
      "DSP-2",
      "--responds-to",
      respondsTo,
      "--body",
      "Seen.",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(
      `issue DSP-2 and responds_to ${respondsTo} name two issues; --responds-to ${respondsTo} alone writes on DSP-1`
    );
    expect(posted()).toEqual([]);
  });

  test("a server older than responds_to is reported, not taken as placed", async () => {
    olderServer = true;
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout, stderr } = await run([
      "comment",
      "--responds-to",
      respondsTo,
      "--body",
      "Placed?",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(`${stdout}${stderr}`).toContain(
      `Dispatch posted comment comment-1 without its place beside ${respondsTo}: this Dispatch server predates responds_to`
    );
  });

  test("its help names each flag in one sentence", async () => {
    const { code, stdout } = await run(["comment", "--help"]);
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("--under");
    expect(stdout).toContain(
      "Pass the dispatch:// address of the issue, or of an ask, comment, message, requirement or check of it, to write under that node of the issue's conversation tree: under an ask, comment or message the comment is a reply."
    );
    expect(stdout).toContain("--after");
    expect(stdout).toContain(
      "With --under, pass the dispatch:// address of the node right above the comment's place among the nodes right under that node, or the --under address itself for the first place."
    );
    expect(stdout).toContain("--responds-to");
    expect(stdout).toContain(
      "Pass the dispatch:// address of the earlier ask or comment of the issue that the comment responds to, one that stands right under the same node: without --under the comment goes under that node too, and without --after right after that row and the rows that respond to it."
    );
  });
});

describe("dispatch ask --under", () => {
  test("the ask carries under and the confirmation names it", async () => {
    const under = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "ask",
      "--issue",
      "DSP-1",
      "--under",
      under,
      "--question",
      "Which store should the cache use?",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith(`Asked ask-a on DSP-1 under ${under} (urgency med)`);
    const [ask] = posted();
    expect(ask?.path).toBe("/api/v2/issues/DSP-1/asks");
    expect(ask?.body).toMatchObject({ under });
  });

  test("a server older than under is reported, not taken as placed", async () => {
    olderServer = true;
    const under = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout, stderr } = await run(["ask", "--under", under, "--question", "Which?"]);
    expect(code, stdout).not.toBe(0);
    expect(`${stdout}${stderr}`).toContain(
      `Dispatch opened ask ask-a without its place under ${under}: this Dispatch server predates under`
    );
  });

  test("under a node of another issue than --issue names is refused before anything is sent", async () => {
    const { code, stdout } = await run([
      "ask",
      "--issue",
      "DSP-2",
      "--under",
      "dispatch://DSP-1",
      "--question",
      "Which store should the cache use?",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(
      "issue DSP-2 and under dispatch://DSP-1 name two issues; --under dispatch://DSP-1 alone writes on DSP-1"
    );
    expect(posted()).toEqual([]);
  });

  test("after places the ask right below a node under the same node", async () => {
    const after = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "ask",
      "--issue",
      "DSP-1",
      "--under",
      "dispatch://DSP-1",
      "--after",
      after,
      "--question",
      "Which store should the cache use?",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted()[0]?.body).toMatchObject({ under: "dispatch://DSP-1", after });
  });

  test("after without under is refused before anything is sent", async () => {
    const { code, stdout } = await run([
      "ask",
      "--issue",
      "DSP-1",
      "--after",
      `dispatch://DSP-1/comment/${COMMENT}`,
      "--question",
      "Which?",
    ]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain("after goes with under");
    expect(posted()).toEqual([]);
  });

  test("responds_to alone names the issue, and Dispatch places the ask beside that row", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "ask",
      "--responds-to",
      respondsTo,
      "--question",
      "Which file holds the rows?",
    ]);
    expect(code, stdout).toBe(0);
    expect(stdout).toStartWith("Asked ask-a on DSP-1 under dispatch://DSP-1 (urgency med)");
    expect(posted().map((request) => request.path)).toEqual(["/api/v2/issues/DSP-1/asks"]);
    expect(posted()[0]?.body).toMatchObject({ responds_to: respondsTo });
    expect(posted()[0]?.body).not.toHaveProperty("under");
  });

  test("under and responds_to go together", async () => {
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout } = await run([
      "ask",
      "--under",
      "dispatch://DSP-1",
      "--responds-to",
      respondsTo,
      "--question",
      "Which file holds the rows?",
    ]);
    expect(code, stdout).toBe(0);
    expect(posted()[0]?.body).toMatchObject({ under: "dispatch://DSP-1", responds_to: respondsTo });
  });

  test("a server older than responds_to is reported, not taken as placed", async () => {
    olderServer = true;
    const respondsTo = `dispatch://DSP-1/comment/${COMMENT}`;
    const { code, stdout, stderr } = await run([
      "ask",
      "--responds-to",
      respondsTo,
      "--question",
      "Placed?",
    ]);
    expect(code, stdout).not.toBe(0);
    expect(`${stdout}${stderr}`).toContain(
      `Dispatch opened ask ask-a without its place beside ${respondsTo}: this Dispatch server predates responds_to`
    );
  });

  test("its help names each flag in one sentence", async () => {
    const { code, stdout } = await run(["ask", "--help"]);
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("--under");
    expect(stdout).toContain(
      "Pass the dispatch:// address of the issue, or of an ask, comment, message, requirement or check of it, to write the ask under that node of the issue's conversation tree."
    );
    expect(stdout).toContain(
      "With --under, pass the dispatch:// address of the node right above the ask's place among the nodes right under that node, or the --under address itself for the first place."
    );
    expect(stdout).toContain(
      "Pass the dispatch:// address of the earlier ask or comment of the issue that the ask responds to, one that stands right under the same node: without --under the ask goes under that node too, and without --after right after that row and the rows that respond to it."
    );
  });
});
