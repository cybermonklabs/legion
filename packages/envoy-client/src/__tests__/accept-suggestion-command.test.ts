import { expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { bearerCredential } from "../bearer";
import { fitOutput } from "../dispatch-cli";
import type { DispatchToolResult } from "../dispatch-commands/context";
import { commentBody } from "./dispatch-command-surface-responses";
import { executeDispatchTool } from "./whoami-stand-in";

const { id: ID, issue_key: ISSUE } = commentBody();
const ACCEPTED = `Accepted suggestion ${ID} on ${ISSUE}: its replacement is in the document, as a new version, and its thread is resolved.`;

function acceptAnswered(answer: Record<string, unknown>): Promise<DispatchToolResult> {
  return executeDispatchTool({
    tool: "dispatch_accept_suggestion",
    args: { comment: ID },
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config: {
      url: "http://dispatch.test",
      credential: bearerCredential("secret"),
    },
    env: {},
    exec: async (file) => {
      throw new Error(`unexpected command: ${file}`);
    },
    fetchImpl: (async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      expect(new URL(String(url)).pathname).toBe(`/api/v1/comments/${ID}/accept`);
      const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER) ?? "";
      return Response.json(
        { ...commentBody(), ...answer },
        { headers: { [IDEMPOTENCY_KEY_HEADER]: key } }
      );
    }) as typeof fetch,
  });
}

const sentence = "Ana is on leave every Monday in May.";
const exact = { number: 12, exact: true };
const UNSAID =
  "Dispatch's answer does not say how the sentence reads now, or which version is from before. Read the document.";

test.each([
  {
    name: "the sentence and the version that holds the text from before",
    answer: { lost: false, sentence, before_version: exact },
    lines: [`The sentence now reads: "${sentence}"`, "Version 12 holds the text from before."],
  },
  {
    name: "a version that misses the last edit from before",
    answer: { lost: false, sentence, before_version: { number: 12, exact: false } },
    lines: [
      `The sentence now reads: "${sentence}"`,
      "Version 12 is the last one from before the accept. No version holds the exact text from before, because an edit came in at the same moment or a save failed.",
    ],
  },
  {
    name: "a sentence that the accept removed",
    answer: { lost: false, sentence: "", before_version: exact },
    lines: ["The accept removed the whole sentence.", "Version 12 holds the text from before."],
  },
  {
    name: "two paragraphs, in the lines of the document",
    answer: { lost: false, sentence: "Ana rests.\n\nBo reads.", before_version: exact },
    lines: [
      'The sentence now reads: "Ana rests.',
      "",
      'Bo reads."',
      "Version 12 holds the text from before.",
    ],
  },
  {
    name: "a repeat that wrote nothing",
    answer: { lost: false, sentence: null, before_version: null },
    lines: [UNSAID],
  },
  { name: "an older server", answer: { lost: false }, lines: [UNSAID] },
])("accept-suggestion prints $name", async ({ answer, lines }) => {
  expect((await acceptAnswered(answer)).text).toBe([ACCEPTED, ...lines].join("\n"));
});

test("accept-suggestion prints no sentence that the document has lost already", async () => {
  const { text: printed } = await acceptAnswered({ lost: true, sentence, before_version: exact });

  expect(printed).not.toContain(sentence);
  expect(printed.split("\n").slice(1)).toEqual(["Version 12 holds the text from before."]);
});

test("accept-suggestion still names the version where a long sentence is cut", async () => {
  const { text, closing } = await acceptAnswered({
    lost: false,
    sentence: "Ana rests ".repeat(2_600),
    before_version: exact,
  });

  const printed = fitOutput(text, [], [], 25_000, () => "a file", closing);

  expect(printed.length).toBeLessThanOrEqual(25_000);
  expect(printed).toContain("the full result");
  expect(printed.split("\n").at(-1)).toBe("Version 12 holds the text from before.");
});
