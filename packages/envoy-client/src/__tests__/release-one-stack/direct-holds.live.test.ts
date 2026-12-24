import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { shellStep } from "../../../test/release-one-stack";
import { createStackHarness, STOPPED, StopAnswer, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-holds");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answered,
    attemptsOf,
    deliveredTo,
    directPost,
    expectNoMessageRoute,
    expectNotListed,
    live,
    mentionOf,
    promptedTurn,
    recordedSince,
    row,
    session,
    stand,
    takingTurn,
    turnsOf,
    withHeldTurn,
  } = harness;

  beforeAll(() => harness.start(), 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    "c-direct-post: S's model list holds a post out until S takes it or Stop withdraws it, lists none beside the turn that takes it, and drops the withdrawn ones",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const queuedTake = async (id: string): Promise<void> => {
        await until(
          "S's take of the direct post into its queue",
          async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
        );
      };

      await s.settled();
      const takeMark = stand().turns.length;
      const takenBody = `Check the canary too ${randomUUID()}`;
      const mentionBody = `The canary runbook moved ${randomUUID()}`;
      // The turn's first request takes a step once both posts reached S, so S asks the model again
      // while the issue post's card waits for the turn to end.
      await withHeldTurn(s, [shellStep("omp", "true")], async () => {
        const taken = await directPost(s.sid, { body: takenBody });
        await queuedTake(taken.id);
        const mention = await mentionOf(`session:${s.sid}`, mentionBody);
        await deliveredTo(s.sid, mention.id);
      });
      const takesPost = await takingTurn("S", takeMark, takenBody);
      const takesCard = await takingTurn("S", takeMark, mentionBody);
      const turns = turnsOf("S", takeMark);
      expectNotListed(
        turns.slice(0, turns.indexOf(takesPost) + 1),
        takenBody,
        "the direct post that arrived while S ran a turn, before and beside the turn that takes it"
      );
      expectNotListed(
        turns.slice(0, turns.indexOf(takesCard) + 1),
        mentionBody,
        "the issue post whose attempt reached S, while its card waited and beside the turn the card starts"
      );
      expect(
        turns.indexOf(takesCard),
        "S's requests before the issue post's card, the first of which S sent before the posts"
      ).toBeGreaterThan(1);

      await s.settled();
      const stopMark = stand().turns.length;
      const withdrawnBody = `Withdraw this queued post ${randomUUID()}`;
      const droppedBody = `The canary owner changed ${randomUUID()}`;
      await withHeldTurn(s, STOPPED, async (turnId) => {
        const withdrawn = await directPost(s.sid, { body: withdrawnBody });
        answered.add(withdrawn.id);
        await queuedTake(withdrawn.id);
        const dropped = await mentionOf(`session:${s.sid}`, droppedBody);
        await deliveredTo(s.sid, dropped.id);
        const stopped = StopAnswer.parse(
          await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
            turn_id: turnId,
          })
        );
        expect(stopped, "the Stop, which withdraws the queued direct post and no card").toEqual({
          outcome: "stopped",
          withdrawn: [withdrawn.id],
        });
      });
      await promptedTurn(s, "What is left of the rollout?");
      const later = turnsOf("S", stopMark);
      expectNotListed(
        later,
        withdrawnBody,
        "the direct post Stop withdrew, at every later request"
      );
      expectNotListed(
        later,
        droppedBody,
        "the issue post whose card waited behind the turn Stop ended, at every later request"
      );
      expectNoMessageRoute(mark, "S's model list");
    }
  );
});
