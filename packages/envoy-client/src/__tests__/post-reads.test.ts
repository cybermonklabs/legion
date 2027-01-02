import { describe, expect, test } from "bun:test";
import {
  type Comment,
  DISPATCH_AS_OF_HEADER,
  isIdPrefix,
  type Message,
  POST_HISTORY_PAGE_LIMIT,
  type PostHistoryRead,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { bearerCredential } from "../bearer";
import { postHistorySummary } from "../dispatch-commands/render-item";
import { DispatchClient, type DispatchServiceError } from "../dispatch-http";
import { AT, commentBody, messageBody } from "./dispatch-command-surface-responses";

const ROOT = "aaaaaaaa-0000-4000-8000-000000000001";
const REPLY = "bbbbbbbb-0000-4000-8000-000000000002";
const UNDER_REPLY = "cccccccc-0000-4000-8000-000000000003";
const BESIDE = "dddddddd-0000-4000-8000-000000000004";
const MISSING = "eeeeeeee-0000-4000-8000-000000000005";

const post = (id: string, under: string | null) =>
  ({
    ...messageBody(),
    id,
    issue_key: "DSP-1",
    in_reply_to: under,
  }) as unknown as Message;
const root = post(ROOT, null);
const reply = post(REPLY, ROOT);
const underReply = post(UNDER_REPLY, REPLY);
const beside = post(BESIDE, ROOT);

const comment = (id: string, under: string | null) =>
  ({
    ...commentBody(),
    id,
    issue_key: "DSP-1",
    reply_to: under,
  }) as unknown as Comment;

const NOT_FOUND = { code: "NOT_FOUND", status: 404, message: "not found" };

const problem = (status: number, code: string, error: string) =>
  Response.json(
    { type: "about:blank", title: code, status, detail: error, code, error },
    { status, headers: { "Content-Type": "application/problem+json" } }
  );

function dispatch(answerTo: (url: URL) => Response) {
  const requests: string[] = [];
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential(fixtureSecret("dsp")),
    (async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      requests.push(url.pathname + url.search);
      return answerTo(url);
    }) as typeof fetch
  );
  return { client, requests };
}

const thread = (posts = [reply, underReply, beside], first: object = root) =>
  dispatch(() => Response.json({ ...first, replies: posts }));

const refusalOf = async (read: Promise<unknown>) => {
  const refused = (await read.catch((error: unknown) => error)) as DispatchServiceError;
  return { code: refused.code, status: refused.status, message: refused.message };
};

describe("an issue's message", () => {
  test("the first message of a thread comes with every reply", async () => {
    const { client, requests } = thread();

    expect(await client.getMessage("DSP-1", ROOT)).toEqual({
      message: root,
      replies: [reply, underReply, beside],
    });
    expect(requests).toEqual([`/api/v2/messages/${ROOT}`]);
  });

  test.each([
    ["a reply comes with the replies under it alone", REPLY, reply, [underReply]],
    ["a reply that nobody answered comes with none", BESIDE, beside, []],
    ["the first characters of an id name the message", REPLY.slice(0, 13), reply, [underReply]],
    ["an id in capitals names the message", UNDER_REPLY.toUpperCase(), underReply, []],
    ["an id without hyphens names the message", REPLY.replaceAll("-", ""), reply, [underReply]],
  ])("%s", async (_, id, message, replies) => {
    expect(await thread().client.getMessage("DSP-1", id)).toEqual({ message, replies });
  });

  const NO_SUCH_START = { ...NOT_FOUND, message: 'no message whose id starts with "eeeeeeee"' };
  const NO_ID = {
    code: "MESSAGE_ID_INPUT",
    status: 404,
    message: "message id must be a whole uuid or a unique prefix of 8 characters or more",
  };

  test.each([
    ["a whole id", MISSING, NOT_FOUND],
    ["the start of an id", "eeeeeeee", NO_SUCH_START],
    ["a text that is no id", "eeeee", NO_ID],
  ])(
    "%s that names no message is refused in the words the commands print",
    async (_, id, refused) => {
      const { client } = dispatch(() =>
        problem(
          404,
          "MESSAGE_NOT_FOUND",
          isIdPrefix(id) ? `no message whose id starts with "${id}"` : `no message has the id ${id}`
        )
      );

      expect(await refusalOf(client.getMessage("DSP-1", id))).toEqual(refused);
      expect(await refusalOf(client.getMessageThread(id, "session-1"))).toEqual(refused);
      expect(await refusalOf(client.messageHistory(id, "session-1"))).toEqual(refused);
    }
  );

  test("the short words for no message print as they did, under an issue and alone", async () => {
    const { client } = dispatch(() => problem(404, "MESSAGE_NOT_FOUND", "message not found"));

    expect(await refusalOf(client.getMessage("DSP-1", MISSING))).toEqual(NOT_FOUND);
    expect(await refusalOf(client.getMessage("DSP-1", "eeeee"))).toEqual(NO_ID);
    expect(await refusalOf(client.getMessageThread(MISSING, "session-1"))).toEqual({
      ...NOT_FOUND,
      message: "message not found",
    });
  });

  test("a message of another issue, and a direct one, are not found under the issue's key", async () => {
    const direct = dispatch(() =>
      problem(
        400,
        "SESSION_REQUIRED",
        "a direct conversation is read as a session in it: name yours in ?session="
      )
    );

    for (const id of [ROOT, REPLY]) {
      expect(await refusalOf(thread().client.getMessage("DSP-2", id))).toEqual(NOT_FOUND);
      expect(await refusalOf(thread().client.getMessage("DSP-2", id.slice(0, 8)))).toEqual({
        ...NOT_FOUND,
        message: `no message whose id starts with "${id.slice(0, 8)}"`,
      });
    }
    expect(await refusalOf(direct.client.getMessage("DSP-1", ROOT))).toEqual(NOT_FOUND);
    expect(await refusalOf(direct.client.getMessage("DSP-1", ROOT.slice(0, 8)))).toEqual({
      ...NOT_FOUND,
      message: 'no message whose id starts with "aaaaaaaa"',
    });
  });

  test("another refusal passes as Dispatch gave it", async () => {
    const { client } = dispatch(() => problem(403, "THREAD_FORBIDDEN", "not in this conversation"));

    expect(await refusalOf(client.getMessage("DSP-1", ROOT))).toEqual({
      code: "THREAD_FORBIDDEN",
      status: 403,
      message: "not in this conversation",
    });
  });
});

test("a direct conversation is read with its session", async () => {
  const { client, requests } = thread([]);

  expect(await client.getMessageThread(ROOT, "session-1")).toEqual({ message: root, replies: [] });
  expect(requests).toEqual([`/api/v2/messages/${ROOT}?session=session-1`]);
});

describe("a comment", () => {
  test("a comment comes with the replies under it, and with none of what the answer adds to them", async () => {
    const { client, requests } = dispatch(() =>
      Response.json({
        ...comment(ROOT, null),
        replies: [comment(REPLY, ROOT)],
        suggestion_decision: { actor: { kind: "user", id: "sami" }, at: AT },
      })
    );

    expect(await client.getComment(ROOT, {}, undefined, "session-1")).toEqual({
      comment: comment(ROOT, null),
      replies: [comment(REPLY, ROOT)],
    });
    expect(requests).toEqual([`/api/v2/comments/${ROOT}?session=session-1`]);
  });


  test("a comment that is not there is refused as it always was", async () => {
    const missing = (words: string) =>
      dispatch(() => problem(404, "COMMENT_NOT_FOUND", words)).client;
    const whole = missing(`no comment has the id ${MISSING}`);
    const start = missing('no comment whose id starts with "eeeeeeee"');

    expect(await refusalOf(whole.getComment(MISSING))).toEqual(NOT_FOUND);
    expect(await refusalOf(start.getComment(MISSING.slice(0, 8)))).toEqual({
      ...NOT_FOUND,
      message: 'no comment whose id starts with "eeeeeeee"',
    });
  });
});

test.each([
  [
    "/api/v2/issues/DSP-1/messages",
    (client: DispatchClient) => client.issueMessages("DSP-1"),
    (id: string) => ({ ...post(id, null), replies: [] }),
  ],
  [
    "/api/v2/issues/DSP-1/comments",
    (client: DispatchClient) => client.getComments("DSP-1"),
    (id: string) => comment(id, null),
  ],
  [
    "/api/v2/artifacts/art-1/comments",
    (client: DispatchClient) => client.getArtifactComments("art-1"),
    (id: string) => comment(id, null),
  ],
] as const)("the posts of %s are read to the last page", async (path, readAll, rowOf) => {
  const roots = Array.from({ length: 450 }, (_, index) => rowOf(`${index}`.padStart(8, "0")));
  const { client, requests } = dispatch(({ searchParams }) => {
    const [limit, offset] = [Number(searchParams.get("limit")), Number(searchParams.get("offset"))];
    return Response.json({
      items: roots.slice(offset, offset + limit),
      total: roots.length,
      limit,
      offset,
    });
  });

  const ids = (await readAll(client)).map((row) => ("message" in row ? row.message : row).id);
  expect(ids).toEqual(roots.map(({ id }) => id));
  expect(requests).toEqual([
    `${path}?limit=200&offset=0`,
    `${path}?limit=200&offset=199`,
    `${path}?limit=200&offset=398`,
  ]);
});

test("an issue that does not exist, or did not at a past time, is refused and not read as empty", async () => {
  const { client } = dispatch(() => problem(404, "ISSUE_NOT_FOUND", "no issue DSP-9"));

  const refused = { code: "ISSUE_NOT_FOUND", status: 404, message: "no issue DSP-9" };
  for (const read of [{}, { asOf: AT }]) {
    expect(await refusalOf(client.issueMessages("DSP-9", read))).toEqual(refused);
    expect(await refusalOf(client.getComments("DSP-9", read))).toEqual(refused);
  }
});

describe("until Dispatch answers them at /api/v2, these reads stay at /api/v1", () => {
  const first = comment(ROOT, null);
  const past = { asOf: AT };
  const messages = { message: root, replies: [reply] };
  const comments = { comment: first, replies: [comment(REPLY, ROOT)] };
  const earlier = {
    deleted_at: null,
    deleted_by: null,
    entries: [{ body: "First text.", edited_by: { kind: "user", id: "alice" }, edited_at: AT }],
  };

  test.each<[string, (client: DispatchClient) => Promise<unknown>, unknown]>([
    [`issues/DSP-1/messages/${ROOT}`, (c) => c.getMessage("DSP-1", ROOT, past), messages],
    [
      `messages/${ROOT}?session=session-1`,
      (c) => c.getMessageThread(ROOT, "session-1", past),
      messages,
    ],
    ["issues/DSP-1/messages", (c) => c.issueMessages("DSP-1", past), [messages]],
    [
      `messages/${ROOT}/history?session=session-1`,
      (c) => c.messageHistory(ROOT, "session-1", past),
      earlier,
    ],
    [`comments/${ROOT}`, (c) => c.getComment(ROOT, past), comments],
    [`comments/${ROOT}/history`, (c) => c.commentHistory(ROOT, past), earlier],
    ["issues/DSP-1/comments", (c) => c.getComments("DSP-1", past), [first]],
    ["artifacts/artifact-1/comments", (c) => c.getArtifactComments("artifact-1", past), [first]],
  ])("%s at a past time", async (path, read, answer) => {
    const { client, requests } = dispatch(() =>
      Response.json(answer, { headers: { [DISPATCH_AS_OF_HEADER]: AT } })
    );

    expect(await read(client)).toEqual(answer);
    expect(requests).toEqual([
      `/api/v1/${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(AT)}`,
    ]);
  });

  test.each<[string, (client: DispatchClient) => Promise<unknown>, object]>([
    [
      `messages/${ROOT}?session=session-1`,
      (c) => c.getDeliveredMessage(ROOT, "session-1"),
      messages,
    ],
    [
      `comments/${ROOT}?delivery_session=session-1&delivery_target=role%3Areviewer&delivery_attempt=2`,
      (c) =>
        c.getComment(ROOT, {}, { session: "session-1", target: "role:reviewer", attempt: 2 }),
      comments,
    ],
  ])("%s, which says which session a delivery was taken from", async (path, read, answer) => {
    const taken = { ...answer, replaced_session: "session-0" };
    const { client, requests } = dispatch(() => Response.json(taken));

    expect(await read(client)).toEqual(taken);
    expect(requests).toEqual([`/api/v1/${path}`]);
  });

  test("a full page of earlier bodies at a past time names the address that reads the older ones", () => {
    const entries = Array.from({ length: POST_HISTORY_PAGE_LIMIT }, () => earlier.entries[0]);
    const summary = postHistorySummary("Comment", "DSP-1", ROOT, {
      ...earlier,
      entries,
    } as PostHistoryRead);

    expect(summary).toEndWith(
      `GET /api/v1/comments/${ROOT}/history?before=${AT} reads any older rows.`
    );
  });
});
