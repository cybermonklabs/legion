import { describe, expect, test } from "bun:test";
import type { Comment } from "@legion/contracts";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { type CommentItem, commentOf } from "../comment-forms";
import { executeDispatchTool } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";

const ID = "3f0c8a52-6d1e-4b7a-9c2d-4e8f1a6b7c90";
const REPLY = "3f0c8a52-6d1e-4b7a-9c2d-4e8f1a6b7c91";
const SESSION = "ses_reader";
const actor = { kind: "session", id: SESSION } as const;
const person = { kind: "user", id: "alice" } as const;
const ANCHOR = { artifact: "art-1", quote: "Which" };

const shared = {
  id: ID,
  issue_key: null,
  artifact_id: null,
  direct_session_id: SESSION,
  author: person,
  body: "Which of the two?",
  anchor: null,
  reply_to: null,
  answers: null,
  ask_id: null,
  turn: null,
  resolved_by: null,
  resolved_at: null,
  created_at: "2027-01-02T08:00:00Z",
  edited_at: null,
  deleted_at: null,
  deleted_by: null,
  broadcast_id: null,
  suggestion: null,
  reply_block: null,
};

const attempt = (number: number) => ({
  attempt: number,
  delivery: "steer" as const,
  envelope_id: `envelope-${number}`,
  duplicate: false,
  state: "sent" as const,
  error: null,
  resolve_error: null,
  reply_id: null,
  created_at: "2027-01-02T08:00:00Z",
});
const accepted = { accepted_at: "2027-01-02T08:00:05Z", accepted_as: "user_turn" as const };
const withdrawn = { withdrawn_at: "2027-01-02T08:01:00Z" };

const flat: Comment = {
  ...shared,
  resolved: false,
  mentions: [{ target: "role:reviewer", delivery: "steer", session_id: "ses_other" }],
  deliveries: [
    { ...attempt(1), comment_id: ID, target: `session:${SESSION}`, session_id: SESSION },
    {
      ...attempt(2),
      ...accepted,
      comment_id: ID,
      target: `session:${SESSION}`,
      session_id: SESSION,
    },
    {
      ...attempt(3),
      ...withdrawn,
      comment_id: ID,
      target: `session:${SESSION}`,
      session_id: SESSION,
    },
    { ...attempt(1), comment_id: ID, target: "role:reviewer", session_id: null },
  ],
};
const item: CommentItem = {
  ...shared,
  state: "open",
  mentions: [{ target: "role:reviewer", delivery: "steer", agent: "ses_other" }],
  deliveries: [
    {
      id: `${ID}:session:${SESSION}`,
      target: `session:${SESSION}`,
      attempts: [
        { ...attempt(1), agent: SESSION },
        { ...attempt(2), agent: SESSION, ...accepted },
        { ...attempt(3), agent: SESSION, ...withdrawn },
      ],
    },
    {
      id: `${ID}:role:reviewer`,
      target: "role:reviewer",
      attempts: [{ ...attempt(1), agent: null }],
    },
  ],
};

const onReply = { id: REPLY, reply_to: ID, answers: ID, mentions: [], deliveries: [] };
const flatReply: Comment = { ...flat, ...onReply };
const itemReply: CommentItem = { ...item, ...onReply, state: null };

const FORMS = [
  {
    form: "resolved and flat tries",
    comment: flat,
    reply: flatReply,
    resolved: { resolved: true },
  },
  {
    form: "a state and tries inside their delivery",
    comment: item,
    reply: itemReply,
    resolved: { state: "resolved" },
  },
] as const;

const run = async (
  tool: string,
  args: Record<string, unknown>,
  answer: (method: string) => Response
) => {
  const { calls, fetchImpl } = fakeDispatchFetch({ handler: ({ method }) => answer(method) });
  const { text } = await executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: SESSION,
    config: { url: "http://dispatch.test", credential: bearerCredential("secret") },
    env: {},
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
  });
  return { calls, text };
};

const answering = (body: unknown) => {
  const dispatch = fakeDispatchFetch({ handler: () => Response.json(body) });
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    keyedLayer(dispatch.fetchImpl) as typeof fetch
  );
  return { client, dispatch };
};

test.each([
  ["open", false],
  ["resolved", true],
  [null, false],
] as const)("a comment whose state is %p has resolved %p", (state, resolved) => {
  expect(commentOf({ ...item, state })).toMatchObject({ resolved });
  expect(commentOf({ ...item, state })).not.toHaveProperty("state");
});

test("a comment whose deliveries were not asked for has none, not an empty list", () => {
  const { deliveries: _, ...unasked } = item;

  expect(commentOf(unasked)).not.toHaveProperty("deliveries");
});

describe.each(FORMS)("a comment answered with $form", ({ comment, reply, resolved }) => {
  test("is the same comment from each read", async () => {
    const thread = answering({
      ...comment,
      replies: [reply],
      replaced_session: "ses_before",
    });
    const list = answering({ items: [comment, reply], total: 2 });

    expect(await thread.client.getComment(ID)).toEqual({
      comment: flat,
      replies: [flatReply],
      replaced_session: "ses_before",
    });
    expect(await list.client.getComments("DSP-1")).toEqual([flat, flatReply]);
    expect(await list.client.getArtifactComments("art-1")).toEqual([flat, flatReply]);
  });

  test.each<[string, (client: DispatchClient) => Promise<unknown>]>([
    ["a comment", (client) => client.comment("DSP-1", { body: "Which?", actor })],
    [
      "a suggestion",
      (client) => client.suggest("DSP-1", { replace_with: "Both.", anchor: ANCHOR, actor }),
    ],
    [
      "a comment on a document",
      (client) => client.artifactComment("art-1", { body: "Which?", actor }),
    ],
    [
      "a suggestion on a document",
      (client) => client.artifactSuggest("art-1", { replace_with: "Both.", anchor: ANCHOR, actor }),
    ],
    [
      "a post to a session",
      (client) => client.agentComment(SESSION, { body: "Which?", delivery: "steer" }),
    ],
    ["a resolve", (client) => client.resolveComment(ID, actor)],
    ["a reopen", (client) => client.reopenComment(ID, actor)],
    ["an accepted suggestion", (client) => client.acceptSuggestion(ID, actor)],
    ["a rejected suggestion", (client) => client.rejectSuggestion(ID, actor)],
    ["an edit", (client) => client.editComment(ID, { body: "Which?", actor })],
    ["a delete", (client) => client.deleteComment(ID, actor)],
  ])(
    "is the same comment from %s, with what the write answers beside it",
    async (_write, write) => {
      const beside = {
        words_revision: "2",
        advice: { issue_status: "in_progress", session_writes_since_human: 0 },
        write_recipients: { known: true, items: [], event_ids: [7] },
      };
      const { client } = answering({ ...comment, ...beside });

      expect(await write(client)).toEqual({ ...flat, ...beside });
    }
  );

  test("is answered at the attempt that the session accepted", async () => {
    const { calls } = await run(
      "dispatch_comment",
      { reply_to: ID, body: "The first." },
      (method) =>
        method === "GET"
          ? Response.json({ ...comment, replies: [] })
          : Response.json({ ...reply, author: actor, body: "The first." }, { status: 201 })
    );

    const sent = calls.at(-1);
    expect(sent?.method).toBe("POST");
    expect(JSON.parse(sent?.body ?? "")).toMatchObject({ attempt: 2, body: "The first." });
  });

  test("posted to a session says how its last attempt arrived", async () => {
    const { calls, text } = await run(
      "dispatch_comment",
      { session: SESSION, body: "Which of the two?" },
      () => Response.json(comment, { status: 201 })
    );

    expect(calls.map(({ method, url }) => `${method} ${url.pathname}`)).toEqual([
      `POST /api/v2/agents/${SESSION}/comments`,
    ]);
    expect(text).toStartWith(
      `Posted comment ${ID} to session ${SESSION}; it reached that session as steer.`
    );
  });

  test("whose suggestion was decided before a resolve is named with its decision", async () => {
    const at = "2027-01-02T09:00:00Z";
    const decided = {
      ...comment,
      ...resolved,
      issue_key: "DSP-1",
      resolved_by: person,
      resolved_at: at,
      suggestion: { replace_with: "Both.", accepted: false },
    };
    const { text } = await run("dispatch_resolve_comment", { comment: ID }, (method) =>
      method === "GET"
        ? Response.json({ ...decided, replies: [] })
        : Response.json({ code: "ALREADY_ACTIONED", error: "decided before" }, { status: 409 })
    );

    expect(text).toBe(
      `Comment ${ID} on DSP-1 was already resolved by user alice at ${at}: its suggestion was rejected.\nRecipients: nobody.`
    );
  });
});
