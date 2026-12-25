import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import { bringsAsOwnTurn, framesOf } from "../../../test/release-one-stack";
import {
  BASE_FIRST_ROW_BUDGET_MS,
  CreatedPost,
  createStackHarness,
  running,
  STOPPED,
  StopAnswer,
  stackEnabled,
} from "./stack-harness";

interface RolloutPost {
  readonly name: string;
  readonly id: string;
  readonly body: string;
}

const harness = createStackHarness("base-first-rollout");
describe.skipIf(!stackEnabled)("release 1 beside the base on a local stack", () => {
  const {
    answersOf,
    deliveredTo,
    expectNotInjected,
    expectNotWithdrawn,
    expectWithdrawn,
    promptedTurn,
    row,
    stand,
    startRollout,
    takingTurn,
    turnsOf,
    withHeldTurn,
  } = harness;
  let { frames } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-rollout: S shows each post a base process lists unmarked as a card, and a stop withdraws the person's pending base message and no card",
    async () => {
      const local: Cleanup = [];
      try {
        const { base, release1, atBase, issue, proxy, s5 } = await startRollout(local);
        const sid = encodeURIComponent(s5.sid);

        const rolloutPosts = async (round: string): Promise<RolloutPost[]> => {
          const twinBody = `A base note on the rollout ${round} ${randomUUID()}`;
          const twin = CreatedPost.parse(
            await atBase("POST", `/api/v1/issues/${issue}/messages`, {
              body: twinBody,
              target: `session:${s5.sid}`,
              delivery: "steer",
            })
          );
          const mentionBody = `A release-1 note on the rollout ${round} ${randomUUID()}`;
          const mention = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${issue}/comments`, {
              body: mentionBody,
              mentions: [{ target: `session:${s5.sid}` }],
              delivery: "steer",
            })
          );
          const severalBody = `A note for two sessions on the rollout ${round} ${randomUUID()}`;
          const several = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${issue}/comments`, {
              body: severalBody,
              mentions: [{ target: `session:${s5.sid}` }, { target: `session:${randomUUID()}` }],
              delivery: "steer",
            })
          );
          const posts = [
            { name: "the moved issue post's comment twin", id: twin.id, body: twinBody },
            {
              name: "the release-1 issue post that mentions S5",
              id: mention.id,
              body: mentionBody,
            },
            { name: "the mirrored post with several mentions", id: several.id, body: severalBody },
          ];
          for (const post of posts) await deliveredTo(s5.sid, post.id);
          return posts;
        };
        /** Waits for the request of S5 since request `mark` that shows `post`, and asserts that it
         *  shows it as a card: no request of S5 brings it as the person's own words. */
        const shownAsCard = async (mark: number, post: RolloutPost): Promise<void> => {
          await takingTurn("S5", mark, post.body);
          expect(
            turnsOf("S5", mark).filter((turn) => bringsAsOwnTurn(turn, post.id, post.body)).length,
            `${post.name}, which S5 shows as a card: S5's requests that bring it as the person's own words`
          ).toBe(0);
        };

        await s5.settled();
        const cardMark = stand().turns.length;
        const shown = await rolloutPosts("as cards");
        for (const post of shown) await shownAsCard(cardMark, post);

        // A stop withdraws only what S5 holds as a person's pending turn (`withdrawForStop`,
        // pi-envoy extensions/envoy.ts), never a card. The base holds the outbox here, and it
        // leaves a release-1 direct post to release 1, so the person's post that S5 accepts as a
        // pending turn is the base's direct message.
        const behindStop = async (
          round: string,
          send: () => Promise<RolloutPost[]>,
          withPendingTurn: boolean
        ): Promise<RolloutPost[]> => {
          await s5.settled();
          const stopMark = stand().turns.length;
          const { posts, pending, stopped } = await withHeldTurn(s5, STOPPED, async (turnId) => {
            let accepted: RolloutPost | undefined;
            if (withPendingTurn) {
              const body = `Hold the rollout until the canary is green ${randomUUID()}`;
              const { id } = CreatedPost.parse(
                await atBase("POST", `/api/v1/agents/${sid}/messages`, {
                  body,
                  delivery: "steer",
                })
              );
              accepted = { name: "the direct message S5 accepted as a pending turn", id, body };
              // A message's take is `POST /api/v1/messages/{id}/deliveries/{attempt}/accept`
              // (`acceptMessageDelivery`, envoy-client src/dispatch-http.ts).
              const take = new RegExp(`^/api/v[12]/messages/${id}/deliveries/1/accept$`);
              await until("S5's take of the direct message into its queue", () =>
                proxy.requests.some(
                  (request) =>
                    request.method === "POST" &&
                    take.test(request.path) &&
                    request.status >= 200 &&
                    request.status < 300
                )
                  ? true
                  : undefined
              ).catch((error: unknown) => {
                const naming = proxy.requests
                  .filter((request) => request.path.includes(id))
                  .map((request) => `${request.status} ${request.method} ${request.path}`);
                const seen = framesOf(running(frames, "the frame capture"), s5.sid, id).map(
                  (frame) => `${frame.event?.type ?? "no event"} ${JSON.stringify(frame.delivery)}`
                );
                throw new Error(
                  `${error instanceof Error ? error.message : String(error)}\nS5's requests naming ${id}: ${naming.join(", ") || "none"}\nits frames on S5's subject: ${seen.join(" | ") || "none"}`,
                  { cause: error }
                );
              });
            }
            const sent = await send();
            const answer = StopAnswer.parse(
              await release1("POST", `/api/v2/agents/${sid}/interrupts`, { turn_id: turnId })
            );
            return { posts: sent, pending: accepted, stopped: answer };
          });
          expect(stopped.outcome, `the Stop of S5's turn ${round}`).toBe("stopped");
          if (pending !== undefined) await expectWithdrawn(pending.id, base);
          for (const post of posts) {
            await expectNotWithdrawn(
              post.id,
              s5.sid,
              `${post.name}, whose card waited behind the turn the Stop ended ${round}`,
              base
            );
          }
          await promptedTurn(s5, `What is left of the rollout ${round}?`);
          for (const post of posts) await shownAsCard(stopMark, post);
          await s5.settled();
          await promptedTurn(s5, `What did people write ${round}?`);
          if (pending !== undefined) {
            expectNotInjected(
              "S5",
              stopMark,
              pending.body,
              `${pending.name}, which the Stop withdrew`
            );
          }
          expect(
            stopped.withdrawn ?? [],
            `the posts the Stop of S5's turn ${round} names withdrawn`
          ).toEqual(pending === undefined ? [] : [pending.id]);
          return posts;
        };
        await behindStop("with release-1 comments", () => rolloutPosts("behind the Stop"), true);
        const messages = await behindStop(
          "with base messages",
          async () => {
            const posts: RolloutPost[] = [];
            for (const name of [
              "the first base message to S5",
              "the second base message to S5",
              "the third base message to S5",
            ]) {
              const body = `${name} on the rollout ${randomUUID()}`;
              const { id } = CreatedPost.parse(
                await atBase("POST", `/api/v1/issues/${issue}/messages`, {
                  body,
                  target: `session:${s5.sid}`,
                  delivery: "steer",
                })
              );
              posts.push({ name, id, body });
            }
            for (const post of posts) await deliveredTo(s5.sid, post.id);
            return posts;
          },
          false
        );
        for (const post of messages) {
          expect(
            new Set(
              framesOf(running(frames, "the frame capture"), s5.sid, post.id).map(
                (frame) => frame.event?.type
              )
            ),
            `${post.name}'s frames, which bring it to S5 as a message`
          ).toEqual(new Set(["message.created"]));
        }

        const listed = await answersOf(
          atBase,
          s5.sid,
          "command_outcomes=true&targeted_comments=true"
        );
        for (const post of shown) {
          expect(
            listed
              .filter((item) => item.id === post.id && item.kind === "comment")
              .map((item) => item.targeted === true),
            `the base's listing of ${post.name} in S5's answers, which carries no targeted mark`
          ).toEqual([false]);
        }
      } finally {
        for (const step of local.splice(0).reverse()) await step();
      }
    },
    BASE_FIRST_ROW_BUDGET_MS
  );
});
