import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { bringsAsOwnTurn, shellStep } from "../../../test/release-one-stack";
import { createStackHarness, STOPPED, StopAnswer, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-holds");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answered,
    expectNotInjected,
    expectNotWithdrawn,
    expectTaken,
    expectWithdrawn,
    attemptsOf,
    deliveredTo,
    directPost,
    expectNoMessageRoute,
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
    "c-direct-post: S takes a person's direct post sent during its turn, shows an issue post as a card, and Stop withdraws the queued direct post and no card",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const queuedTake = async (id: string): Promise<void> => {
        await until(
          "S's take of the direct post into its queue",
          async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
        );
      };
      /** Waits for the request of S since request `since` that shows the issue post, and asserts
       *  that it shows it as a card: no request of S brings it as the person's own words. */
      const shownAsCard = async (since: number, id: string, body: string): Promise<void> => {
        await takingTurn("S", since, body);
        expect(
          turnsOf("S", since).filter((turn) => bringsAsOwnTurn(turn, id, body)).length,
          `the issue post ${id}, which S shows as a card: S's requests that bring it as the person's own words`
        ).toBe(0);
      };

      await s.settled();
      const takeMark = stand().turns.length;
      const takenBody = `Check the canary too ${randomUUID()}`;
      const cardBody = `The canary dashboard moved ${randomUUID()}`;
      let takenId = "";
      let cardId = "";
      // S's first request waits at the stand-in until the direct post and the issue post reached
      // S, so both arrive while S runs a turn.
      await withHeldTurn(s, [shellStep("omp", "true")], async () => {
        const taken = await directPost(s.sid, { body: takenBody });
        takenId = taken.id;
        await queuedTake(taken.id);
        const card = await mentionOf(`session:${s.sid}`, cardBody);
        cardId = card.id;
        await deliveredTo(s.sid, card.id);
      });
      await takingTurn("S", takeMark, takenBody);
      await expectTaken(takenId, "S");
      await shownAsCard(takeMark, cardId, cardBody);

      // Stop withdraws what S holds as a person's turn and no card (`withdrawForStop`, pi-envoy
      // extensions/envoy.ts), so the issue post's card behind the stopped turn is shown in the next
      // turn, as a message's card is today.
      await s.settled();
      const stopMark = stand().turns.length;
      const withdrawnBody = `Withdraw this queued post ${randomUUID()}`;
      const behindBody = `The canary owner changed ${randomUUID()}`;
      let withdrawnId = "";
      let behindId = "";
      await withHeldTurn(s, STOPPED, async (turnId) => {
        const withdrawn = await directPost(s.sid, { body: withdrawnBody });
        withdrawnId = withdrawn.id;
        answered.add(withdrawn.id);
        await queuedTake(withdrawn.id);
        const behind = await mentionOf(`session:${s.sid}`, behindBody);
        behindId = behind.id;
        await deliveredTo(s.sid, behind.id);
        const stopped = StopAnswer.parse(
          await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
            turn_id: turnId,
          })
        );
        expect(
          stopped,
          "the Stop, which withdraws the direct post S accepted as a pending turn and no card"
        ).toEqual({ outcome: "stopped", withdrawn: [withdrawn.id] });
      });
      await expectWithdrawn(withdrawnId);
      await expectNotWithdrawn(
        behindId,
        s.sid,
        "the issue post whose card waited behind the turn the Stop ended"
      );
      await promptedTurn(s, "What is left of the rollout?");
      await shownAsCard(stopMark, behindId, behindBody);
      await s.settled();
      await promptedTurn(s, "Read what people wrote.");
      expectNotInjected("S", stopMark, withdrawnBody, "the direct post the Stop withdrew");
      expectNoMessageRoute(mark, "S's takes, cards and Stop");
    }
  );
});
