import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { bringsAsOwnTurn, commentCards, framesOf } from "../../../test/release-one-stack";
import { type Attempt, createStackHarness, running, stackEnabled } from "./stack-harness";

interface AnswersItem {
  readonly id: string;
  readonly text?: string;
  readonly command_outcome?: string;
}

const harness = createStackHarness("direct-lists");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    live,
    attemptsOf,
    directPost,
    expectNoMessageRoute,
    recordedSince,
    row,
    session,
    stand,
    turnsOf,
  } = harness;
  let { frames } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  /** The items of S's answers view, `dispatch answers`'s read, that are posts of `ids`. */
  const answersItems = async (sid: string, ids: readonly string[]): Promise<AnswersItem[]> =>
    (
      (
        await live.asPerson<{ items?: AnswersItem[] | null }>(
          "GET",
          `/api/v1/agents/${encodeURIComponent(sid)}/answers?command_outcomes=true&targeted_comments=true`
        )
      ).items ?? []
    ).filter((item) => ids.includes(item.id));

  row(
    "c-direct-post: S takes a person's direct post as its turn, recorded once, and S's answers view lists it with its body",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      await s.settled();
      const turnBody = `Is the rollout done ${randomUUID()}`;
      const post = await directPost(s.sid, { body: turnBody });
      await answerOfAttempt(post.id, `session:${s.sid}`);
      await expectTaken(post.id, "S");
      expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();
      expect(
        (await answersItems(s.sid, [post.id])).map((item) => item.text),
        "the direct post S took, in S's answers view"
      ).toEqual([turnBody]);
      expectNoMessageRoute(mark, "S's takes");
    }
  );

  row(
    "c-direct-post: a Retry of a post that S took arrives as a card in the mode of the Retry, and not as S's own turn",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const target = `session:${s.sid}`;
      const body = `Drain the canary ${randomUUID()}`;
      const post = await directPost(s.sid, { body });
      await answerOfAttempt(post.id, target);
      await expectTaken(post.id, "S");
      await s.settled();
      const retryMark = stand().turns.length;

      for (const [attempt, delivery] of [
        [2, "steer"],
        [3, "aside"],
      ] as const) {
        expect(
          await live.asPerson<Attempt>("POST", `/api/v1/comments/${post.id}/deliveries`, {
            target,
            delivery,
          })
        ).toMatchObject({ attempt, delivery });
        await until(`S's card of attempt ${attempt}`, () =>
          turnsOf("S", retryMark).some((turn) =>
            commentCards(turn, post.id).some((card) => card.attempt === attempt)
          )
        );
      }

      expect(
        turnsOf("S", retryMark).filter((turn) => bringsAsOwnTurn(turn, post.id, body)).length,
        "S's requests after its take that bring the post as the person's own words"
      ).toBe(0);
      expect(
        framesOf(running(frames, "the frame capture"), s.sid, post.id).map(
          (frame) => frame.delivery?.mode
        )
      ).toEqual(["steer", "steer", "aside"]);
      expect((await attemptsOf(post.id)).map((each) => each.accepted_at !== null)).toEqual([
        true,
        false,
        false,
      ]);
      expectNoMessageRoute(mark, "the Retry of a post that S took");
    }
  );

  row(
    "c-direct-post: a direct post to S that carries a command shows the command's outcome on its item in S's answers view, for a command that ran and one that was refused",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const marker = randomUUID();
      const outcomeOf = (id: string, outcome: string): Promise<true> =>
        until(`the command post ${id} to record ${outcome}`, async () =>
          (await attemptsOf(id))[0]?.command_outcome === outcome ? true : undefined
        );

      await s.settled();
      const ran = await directPost(s.sid, { body: `!echo ran-${marker}` });
      await outcomeOf(ran.id, "ran");
      const refused = await directPost(s.sid, { body: `/model standin/no-such-model-${marker}` });
      await outcomeOf(refused.id, "refused");

      const items = await answersItems(s.sid, [ran.id, refused.id]);
      expect(
        Object.fromEntries(items.map((item) => [item.id, item.command_outcome])),
        `the command posts' items in S's answers view: ${JSON.stringify(items)}`
      ).toEqual({ [ran.id]: "ran", [refused.id]: "refused" });
      expectNoMessageRoute(mark, "the command posts");
    }
  );
});
