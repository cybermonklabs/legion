import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { shellStep } from "../../../test/release-one-stack";
import { createStackHarness, longBody, STOPPED, StopAnswer, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-holds");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answered,
    expectTaken,
    expectWithdrawn,
    bodyReads,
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
    requestsTrail,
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
      const heldHead = `The canary runbook moved ${randomUUID()}`;
      const cardBody = `The canary dashboard moved ${randomUUID()}`;
      let cardMark = 0;
      let takenId = "";
      // S's first request waits at the stand-in until both issue posts reached S. S's read of the
      // first one's whole body waits at the proxy and the second one's card waits behind it, so S
      // has received the second post and shown it nowhere: the request after that first one's step
      // is made while it is untaken, whatever the timing. The window is checked on the second post
      // because the first one's body is longer than a list holds (`SESSION_ANSWERS_MAX_CHARS`), so
      // no list shows it, held or not.
      await withHeldTurn(s, [shellStep("omp", "true")], async () => {
        const taken = await directPost(s.sid, { body: takenBody });
        takenId = taken.id;
        await queuedTake(taken.id);
        bodyReads.arm();
        const held = await mentionOf(`session:${s.sid}`, longBody(heldHead));
        await deliveredTo(s.sid, held.id);
        await until("S's read of the first issue post's whole body", () =>
          bodyReads.held.some((read) => read.endsWith(held.id))
        );
        const card = await mentionOf(`session:${s.sid}`, cardBody);
        await deliveredTo(s.sid, card.id);
        cardMark = stand().turns.length;
      });
      try {
        await until("a request of S while the issue posts wait behind the held read", () =>
          turnsOf("S", cardMark).length > 0 ? true : undefined
        );
      } finally {
        bodyReads.release();
      }
      const takesPost = await takingTurn("S", takeMark, takenBody);
      await expectTaken(takenId, "S");
      const takesCard = await takingTurn("S", cardMark, cardBody);
      const turns = turnsOf("S", takeMark);
      expectNotListed(
        turns.slice(0, turns.indexOf(takesPost) + 1),
        takenBody,
        "the direct post that arrived while S ran a turn, before and beside the turn that takes it"
      );
      const sinceCard = turnsOf("S", cardMark);
      const window = sinceCard.slice(0, sinceCard.indexOf(takesCard) + 1);
      const windowTrail = requestsTrail(window, {
        "the direct post": takenBody,
        "the issue post": cardBody,
      });
      expect(
        window.length,
        `S's requests from its receipt of the issue post through the one that takes it:\n${windowTrail}`
      ).toBeGreaterThan(1);
      expectNotListed(
        window,
        cardBody,
        `the issue post whose attempt reached S, from S's receipt of it through the request that takes it; those requests:\n${windowTrail}`
      );

      // Stop withdraws what S holds as a person's turn and no card (`withdrawForStop`, pi-envoy
      // extensions/envoy.ts), so the issue post's card behind the stopped turn is taken in the next
      // turn, as a message's card is today.
      await s.settled();
      const stopMark = stand().turns.length;
      const withdrawnBody = `Withdraw this queued post ${randomUUID()}`;
      const behindBody = `The canary owner changed ${randomUUID()}`;
      let withdrawnId = "";
      await withHeldTurn(s, STOPPED, async (turnId) => {
        const withdrawn = await directPost(s.sid, { body: withdrawnBody });
        withdrawnId = withdrawn.id;
        answered.add(withdrawn.id);
        await queuedTake(withdrawn.id);
        const behind = await mentionOf(`session:${s.sid}`, behindBody);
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
      await promptedTurn(s, "What is left of the rollout?");
      const takesBehind = await takingTurn("S", stopMark, behindBody);
      await s.settled();
      await promptedTurn(s, "Read what people wrote.");
      const later = turnsOf("S", stopMark);
      const laterTrail = requestsTrail(later, {
        "the withdrawn direct post": withdrawnBody,
        "the issue post behind the Stop": behindBody,
      });
      expectNotListed(
        later,
        withdrawnBody,
        `the direct post Stop withdrew, at every later request; S's requests since the Stop's phase began:\n${laterTrail}`
      );
      expectNotListed(
        later.slice(0, later.indexOf(takesBehind) + 1),
        behindBody,
        `the issue post whose card waited behind the turn Stop ended, through the request of the next turn that takes it; S's requests since the Stop's phase began:\n${laterTrail}`
      );
      expectNoMessageRoute(mark, "S's model list");
    }
  );
});
