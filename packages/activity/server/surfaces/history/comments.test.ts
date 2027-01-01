import { describe, expect, test } from "bun:test";
import { readCommentTexts } from "./comments";

const origin = "https://dispatch.example.test";
const person = { kind: "user", id: "avery.lee@example.test" };
const agent = { kind: "session", id: "session-1" };

/** A comment as `GET /api/v1/issues/{key}/comments` lists it, with the fields the read uses. */
function wire(id: string, at: string, body: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    issue_key: "DEMO-1",
    artifact_id: null,
    author: person,
    body,
    reply_to: null,
    ask_id: null,
    created_at: at,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    ...overrides,
  };
}

/** A Dispatch reader that answers one path and records each path it is asked. */
function reader(answers: Record<string, unknown>) {
  const paths: string[] = [];
  const get = async (path: string) => {
    paths.push(path);
    if (!(path in answers)) throw new Error(`no answer for ${path}`);
    return answers[path];
  };
  return { get, paths };
}

const listPath = "/api/v1/issues/DEMO-1/comments";

async function textsOf(bodies: string[], options: Parameters<typeof readCommentTexts>[2] = {}) {
  const { get } = reader({
    [listPath]: bodies.map((body, index) =>
      wire(`c-${index}`, new Date(Date.UTC(2026, 0, 1, index)).toISOString(), body)
    ),
  });
  const read = await readCommentTexts(get, "DEMO-1", options);
  if ("error" in read) throw new Error(read.error);
  return read.texts;
}

describe("readCommentTexts", () => {
  test("one read of the issue's comment list gives each comment's time, author, link and words, oldest first", async () => {
    const { get, paths } = reader({
      [listPath]: [
        wire("c-2", "2026-01-02T10:00:00Z", "Second.", { author: agent }),
        wire("c-1", "2026-01-01T09:30:00.5Z", "First."),
      ],
    });
    const read = await readCommentTexts(get, "DEMO-1", { origin });
    expect(paths).toEqual([listPath]);
    expect(read).toEqual({
      texts: [
        {
          id: "c-1",
          issue: "DEMO-1",
          at: Date.parse("2026-01-01T09:30:00.5Z"),
          by: person.id,
          byKind: "user",
          ref: { label: "DEMO-1 comment", href: `${origin}/issues/DEMO-1/comments/c-1` },
          pulls: [],
          cites: [],
          words: "First.",
        },
        {
          id: "c-2",
          issue: "DEMO-1",
          at: Date.parse("2026-01-02T10:00:00Z"),
          by: agent.id,
          byKind: "session",
          ref: { label: "DEMO-1 comment", href: `${origin}/issues/DEMO-1/comments/c-2` },
          pulls: [],
          cites: [],
          words: "Second.",
        },
      ],
    });
  });

  test("without a web origin a comment links as dispatch://", async () => {
    const [text] = await textsOf(["Hello."]);
    expect(text?.ref.href).toBe("dispatch://DEMO-1/comment/c-0");
  });

  test("a deleted comment has no text and is left out", async () => {
    const { get } = reader({
      [listPath]: [
        wire("c-1", "2026-01-01T00:00:00Z", "Kept."),
        wire("c-2", "2026-01-01T01:00:00Z", "", {
          deleted_at: "2026-01-01T02:00:00Z",
          deleted_by: person,
        }),
      ],
    });
    const read = await readCommentTexts(get, "DEMO-1");
    expect("texts" in read && read.texts.map((text) => text.id)).toEqual(["c-1"]);
  });

  describe("the pull requests a body names", () => {
    test("by GitHub URL, in any link form, each once in order of first mention", async () => {
      const [text] = await textsOf([
        "See [the fix](https://github.com/acme/app/pull/12) and https://github.com/acme/app/pull/12#issuecomment-99, then <https://github.com/Acme/tools/pull/7/files>.",
      ]);
      expect(text?.pulls).toEqual(["acme/app#12", "Acme/tools#7"]);
    });

    test("as owner/repo#n", async () => {
      const [text] = await textsOf(["It waits for acme/app#12 and acme/tools#7."]);
      expect(text?.pulls).toEqual(["acme/app#12", "acme/tools#7"]);
    });

    test("as #n or name#n only when the repository is known; other names stay out", async () => {
      const body = "#12 holds every commit of #11; app#13 and tools#4 and other#5 wait.";
      expect((await textsOf([body]))[0]?.pulls).toEqual([]);
      expect(
        (await textsOf([body], { repository: "acme/app", repositories: ["acme/tools"] }))[0]?.pulls
      ).toEqual(["acme/app#12", "acme/app#11", "acme/app#13", "acme/tools#4"]);
    });

    test("not a GitHub issue link, a block anchor, a character reference or a number inside a word", async () => {
      const [text] = await textsOf(
        [
          "https://github.com/acme/app/issues/12 and dispatch://DEMO-1/spec#b-r12 and &#34; and v#2 and step_#3.",
        ],
        { repository: "acme/app" }
      );
      expect(text?.pulls).toEqual([]);
    });
  });

  describe("the Dispatch records a body cites", () => {
    test("dispatch:// links to comments, asks and documents, without versions, anchors or trailing marks", async () => {
      const [text] = await textsOf([
        [
          "Per dispatch://DEMO-2/comment/0b1c2d3e-aaaa-4bbb-8ccc-123456789abc.",
          "and dispatch://DEMO-2/ask/a-9#b-b2:",
          "and [the report](dispatch://DEMO-3/artifact/farm-report-md@v15),",
          "and dispatch://DEMO-3/artifact/verification-md#b-c-x@v46",
          "and dispatch://DEMO-3/spec@v5#b-r-one and dispatch://DEMO-4/spec.",
          "and the project file dispatch://DEMO/artifact/guide-md@v2.",
        ].join(" "),
      ]);
      expect(text?.cites).toEqual([
        "DEMO-2/comment/0b1c2d3e-aaaa-4bbb-8ccc-123456789abc",
        "DEMO-2/ask/a-9",
        "DEMO-3/artifact/farm-report-md",
        "DEMO-3/artifact/verification-md",
        "DEMO-3/artifact/spec",
        "DEMO-4/artifact/spec",
        "DEMO/artifact/guide-md",
      ]);
    });

    test("Dispatch web links of any origin, and an encoded document name", async () => {
      const [text] = await textsOf([
        `${origin}/issues/DEMO-2/comments/c-7 and (${origin}/issues/DEMO-2/asks/a-1). And ${origin}/issues/DEMO-3/artifacts/notes%20v2-md and https://other.example.test/issues/DEMO-5/spec#b-x.`,
      ]);
      expect(text?.cites).toEqual([
        "DEMO-2/comment/c-7",
        "DEMO-2/ask/a-1",
        "DEMO-3/artifact/notes v2-md",
        "DEMO-5/artifact/spec",
      ]);
    });

    test("not a link to a whole issue, an agent, a role, a message or a GitHub page", async () => {
      const [text] = await textsOf([
        "dispatch://DEMO-2 and dispatch://agent/s-1 and dispatch://role/architect and dispatch://DEMO-2/message/m-1 and https://github.com/acme/app/issues/3 and https://dispatch.example.test/issues/DEMO-2.",
      ]);
      expect(text?.cites).toEqual([]);
    });

    test("each record once, in order of first mention", async () => {
      const [text] = await textsOf([
        "dispatch://DEMO-2/comment/c-1, dispatch://DEMO-2/comment/c-1#b-3 and https://dispatch.example.test/issues/DEMO-2/comments/c-1.",
      ]);
      expect(text?.cites).toEqual(["DEMO-2/comment/c-1"]);
    });
  });

  describe("the words: the body's first sentence, markdown stripped, at most 200 characters", () => {
    test("emphasis, code and links keep their text", async () => {
      const [text] = await textsOf([
        "**Production check: pass.** [#12](https://github.com/acme/app/pull/12) merged at `480e2dc4`.",
      ]);
      expect(text?.words).toBe("Production check: pass.");
    });

    test("a sentence runs across a line break, and a number or a version does not end it", async () => {
      const [text] = await textsOf([
        "The release v22.14.1 took 1.5 hours\nand then stopped! The next part.",
      ]);
      expect(text?.words).toBe("The release v22.14.1 took 1.5 hours and then stopped!");
    });

    test("a heading or a first paragraph without a full stop is the first sentence", async () => {
      const [heading, paragraph] = await textsOf([
        "## What blocked the merge\n\n1. The change is too big.",
        "From the architect: [the plan](dispatch://DEMO-1/artifact/plan-md)\n\n- one\n- two",
      ]);
      expect(heading?.words).toBe("What blocked the merge");
      expect(paragraph?.words).toBe("From the architect: the plan");
    });

    test("a quote the comment opens with is not its words", async () => {
      const [text] = await textsOf(["> It waits on #6145.\n\nThis is incomprehensible to me."]);
      expect(text?.words).toBe("This is incomprehensible to me.");
    });

    test("a long sentence is cut at a word, with an ellipsis, to 200 characters", async () => {
      const long = `${"word ".repeat(60)}end.`;
      const [text] = await textsOf([long]);
      expect(text?.words.length).toBeLessThanOrEqual(200);
      expect(text?.words.endsWith("word…")).toBe(true);
    });
  });

  describe("a read that fails gives an error, never an empty list", () => {
    test("Dispatch refuses the read", async () => {
      const read = await readCommentTexts(async () => {
        throw new Error("Dispatch refused /api/v1/issues/DEMO-1/comments: 404 ISSUE_NOT_FOUND");
      }, "DEMO-1");
      expect(read).toEqual({
        error:
          "Dispatch did not return the comments of DEMO-1: Dispatch refused /api/v1/issues/DEMO-1/comments: 404 ISSUE_NOT_FOUND",
      });
    });

    test.each([
      ["not a list", { comments: [] }],
      ["a comment without its time", [{ id: "c-1", author: person, body: "x" }]],
      ["a body that is not text", [wire("c-1", "2026-01-01T00:00:00Z", "x", { body: 3 })]],
      ["a time that is not a time", [wire("c-1", "yesterday", "x")]],
    ])("the reply is malformed: %s", async (_name, answer) => {
      const read = await readCommentTexts(reader({ [listPath]: answer }).get, "DEMO-1");
      expect("error" in read && read.error).toStartWith(
        "Dispatch did not return the comments of DEMO-1:"
      );
    });

    test("an aborted read rejects with the signal's reason and asks nothing", async () => {
      const { get, paths } = reader({ [listPath]: [] });
      const controller = new AbortController();
      controller.abort(new Error("stopped"));
      await expect(readCommentTexts(get, "DEMO-1", { signal: controller.signal })).rejects.toThrow(
        "stopped"
      );
      expect(paths).toEqual([]);
    });
  });
});
