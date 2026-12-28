import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  type CommentCard,
  commentCards,
  listenerGet,
  newInputText,
} from "../../../test/release-one-stack";
import { issueTopic } from "../../dispatch-owner";
import {
  ASK_OPTIONS,
  ASK_QUESTION,
  CreatedPost,
  createStackHarness,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

/** What each row is owed of the lane's time: the create waits out Dispatch's one second for the
 *  send the row holds, and the row then waits on four of F's cards. */
const DELIVERY_ID_ROW_BUDGET_MS = 6_000;

const Interests = z.array(z.object({ session_id: z.string(), topics: z.array(z.string()) }));

const harness = createStackHarness("delivery-id");
describe.skipIf(!stackEnabled)("release 1 comments that reach a session again", () => {
  const {
    attemptsOf,
    expectNoMessageRoute,
    heldSends,
    live,
    recordedSince,
    row,
    session,
    stand,
    turnsOf,
    waitingSends,
  } = harness;
  let { issue, sessionStack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ issue, sessionStack } = harness);
    await followIssue();
  });
  afterAll(() => harness.stop(), 5_000);

  async function followIssue(): Promise<void> {
    const f = session("F");
    const { topic } = issueTopic(issue);
    const asked = `Follow ${issue}.`;
    stand().answer((turn) =>
      turn.label === "F" && !turn.afterTool && newInputText(turn).includes(asked)
        ? [
            {
              type: "tool_use",
              name: "envoy_subscribe",
              input: { i: "Following the issue", topics: [topic] },
            },
          ]
        : undefined
    );
    f.send({ type: "prompt", message: asked });
    const listening = running(sessionStack, "the session stack");
    await until(`F to follow ${issue}`, async () => {
      const answer = await listenerGet(listening, "/v1/interests/");
      return (
        answer.ok &&
        Interests.parse(await answer.json()).some(
          (interest) => interest.session_id === f.sid && interest.topics.includes(topic)
        )
      );
    });
    await f.settled();
  }

  /** The most cards of comment `id` that a request of F holds. */
  const cardsOfF = (id: string): CommentCard[] =>
    turnsOf("F", 0)
      .map((turn) => commentCards(turn, id))
      .reduce((most, cards) => (cards.length > most.length ? cards : most), []);

  /** Asserts what F's cards of one comment show, which `write` stores with a mention of F: its two
   *  copies, the mention's of which reaches F after an edit, the edit, and a Retry. */
  async function showsWhichCopyIsWhich(
    write: (input: Record<string, unknown>) => Promise<Post>
  ): Promise<void> {
    const mark = recordedSince(0).length;
    const target = `session:${session("F").sid}`;
    const first = `The first words ${randomUUID()}`;
    const second = `The second words ${randomUUID()}`;
    const send = Promise.withResolvers<void>();
    heldSends.set(first, send);
    let id = "";
    let edited = "";
    try {
      ({ id } = await write({ body: first, mentions: [{ target }], delivery: "steer" }));
      await until("the mention's send to wait at the listener's proxy", () =>
        waitingSends.has(first)
      );
      ({ edited_at: edited } = await live.asPerson<{ edited_at: string }>(
        "PATCH",
        `/api/v1/comments/${id}`,
        { body: second }
      ));
    } finally {
      send.resolve();
      heldSends.delete(first);
    }
    await until("the mention's first attempt to be sent", async () =>
      (await attemptsOf(id)).some((attempt) => attempt.state === "sent")
    );
    await live.asPerson("POST", `/api/v1/comments/${id}/deliveries`, { target, delivery: "steer" });

    const copy = { type: "comment.created", attempt: undefined, editedAt: undefined, body: first };
    const editTime = Date.parse(edited);
    const wanted = [
      copy,
      { ...copy, attempt: 1 },
      { type: "comment.edited", attempt: undefined, editedAt: editTime, body: second },
      { type: "comment.created", attempt: 2, editedAt: editTime, body: second },
    ];
    const cards = await until(`F's cards of ${id}`, () => {
      const shown = cardsOfF(id);
      return shown.length >= wanted.length ? shown : undefined;
    }).catch((error: unknown) => {
      throw new Error(
        `${error instanceof Error ? error.message : String(error)}\nthe cards F holds: ${JSON.stringify(cardsOfF(id))}`,
        { cause: error }
      );
    });

    const shown = cards.map((card) => ({
      ...card,
      editedAt: card.editedAt === undefined ? undefined : Date.parse(card.editedAt),
    }));
    for (const card of wanted) expect(shown).toContainEqual(card);
    expect(
      shown.filter((card) => card.body === first),
      "the cards of the first text, the ordinary copy and the mention's"
    ).toHaveLength(2);
    expectNoMessageRoute(mark, "the comment that reached F again");
  }

  row(
    "c-delivery-id: F, which follows the issue and is mentioned in a comment, gets it twice under one id, an edit with its time, a late copy of the first text with none, and a Retry with a higher attempt",
    () =>
      showsWhichCopyIsWhich((input) =>
        live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, input)
      ),
    DELIVERY_ID_ROW_BUDGET_MS
  );

  row(
    "c-delivery-id: F, mentioned in a person's reply on F's ask, gets the reply twice under one id, an edit with its time, a late copy of the first text with none, and a Retry with a higher attempt",
    async () => {
      const { id: ask } = CreatedPost.parse(
        await live.asMachine("POST", `/api/v1/issues/${issue}/asks`, {
          question: ASK_QUESTION,
          options: ASK_OPTIONS,
          actor: { kind: "session", id: session("F").sid },
        })
      );
      await showsWhichCopyIsWhich((input) =>
        live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, { ...input, ask_id: ask })
      );
    },
    DELIVERY_ID_ROW_BUDGET_MS
  );
});
