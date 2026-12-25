import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  BASE_FIRST_ROW_BUDGET_MS,
  CreatedPost,
  createStackHarness,
  STOPPED,
  StopAnswer,
  stackEnabled,
} from "./stack-harness";

interface Reply {
  readonly id: string;
  readonly body: string;
}

const harness = createStackHarness("base-first-rollout-moved");
describe.skipIf(!stackEnabled)("release 1's outbox beside a base process on a local stack", () => {
  const {
    answersOf,
    baseBinary,
    deliveredTo,
    expectNotInjected,
    expectTaken,
    expectWithdrawn,
    holdsPublisher,
    personAt,
    phase,
    promptedTurn,
    row,
    stand,
    startRollout,
    takingTurn,
    withHeldTurn,
  } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-rollout: S's pending post in a moved direct conversation is recorded withdrawn at a stop and never injected, and the next one S takes is recorded taken once",
    async () => {
      const local: Cleanup = [];
      try {
        const rollout = await startRollout(local);
        const { base, release1Process, release1, atBase, proxy, s5 } = rollout;
        const sid = encodeURIComponent(s5.sid);

        // The conversation's root is the person's direct message on the base, which the mirror
        // gives a comment twin, and which S5 takes as its turn.
        await s5.settled();
        const rootMark = stand().turns.length;
        const rootBody = `Watch the canary through the rollout ${randomUUID()}`;
        const { id: root } = CreatedPost.parse(
          await atBase("POST", `/api/v1/agents/${sid}/messages`, {
            body: rootBody,
            delivery: "steer",
          })
        );
        await takingTurn("S5", rootMark, rootBody);

        // A base process that holds the outbox leaves a direct post, a reply in a moved direct
        // conversation among them, to release 1 (the guard's rule), so release 1 takes the hold
        // while another base process serves.
        await s5.settled();
        await phase("the outbox's publisher hold handed to release 1", async () => {
          await base.stopFirst();
          await holdsPublisher(release1Process.log, "release 1");
        });
        const serving = await phase("a base Dispatch process beside release 1's outbox", () =>
          base.startProcess({ binary: baseBinary() })
        );

        const reply = async (body: string): Promise<Reply> => {
          const { id } = CreatedPost.parse(
            await release1("POST", `/api/v1/agents/${sid}/comments`, {
              body,
              delivery: "steer",
              reply_to: root,
            })
          );
          await deliveredTo(s5.sid, id);
          return { id, body };
        };

        await s5.settled();
        const stopMark = stand().turns.length;
        const { pending, stopped } = await withHeldTurn(s5, STOPPED, async (turnId) => {
          const sent = await reply(`Hold the rollout until the canary is green ${randomUUID()}`);
          const take = new RegExp(`^/api/v[12]/comments/${sent.id}/deliveries/1/state$`);
          await until("S5's take of the person's reply into its queue", () =>
            proxy.requests.some(
              (request) =>
                request.method === "PUT" &&
                take.test(request.path) &&
                request.status >= 200 &&
                request.status < 300
            )
              ? true
              : undefined
          );
          const answer = StopAnswer.parse(
            await release1("POST", `/api/v2/agents/${sid}/interrupts`, { turn_id: turnId })
          );
          return { pending: sent, stopped: answer };
        });
        expect(stopped.outcome, "the Stop of S5's turn").toBe("stopped");
        await expectWithdrawn(pending.id, base);
        await promptedTurn(s5, "What is left of the rollout?");
        await s5.settled();
        await promptedTurn(s5, "What did people write?");
        expectNotInjected(
          "S5",
          stopMark,
          pending.body,
          "the person's reply in the moved direct conversation, which S5 accepted as a pending turn and the Stop withdrew"
        );
        expect(stopped.withdrawn ?? [], "the posts the Stop of S5's turn names withdrawn").toEqual([
          pending.id,
        ]);

        await s5.settled();
        const takeMark = stand().turns.length;
        const next = await reply(`Roll the next stage once the canary is green ${randomUUID()}`);
        await takingTurn("S5", takeMark, next.body);
        await expectTaken(next.id, "S5", 1, base);

        const atServing = personAt(serving.url);
        await until("the serving base process's listing of the person's next reply", async () =>
          (await answersOf(atServing, s5.sid, "command_outcomes=true&targeted_comments=true")).some(
            (item) => item.id === next.id
          )
        );
      } finally {
        for (const step of local.splice(0).reverse()) await step();
      }
    },
    BASE_FIRST_ROW_BUDGET_MS
  );
});
