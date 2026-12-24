import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  bodyReadHold,
  currentAnswers,
  framesOf,
  pauseSessionConsumer,
  shellStep,
  startOmpSession,
  startRecordingProxy,
  timesIn,
} from "../../../test/release-one-stack";
import {
  ANSWERS_ROUTE,
  CreatedPost,
  createStackHarness,
  LEGION_TEST_OMP,
  longBody,
  running,
  STEP_18_ROW,
  STOPPED,
  StopAnswer,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("base-first-rollout");
describe.skipIf(!stackEnabled)("release 1 beside the base on a local stack", () => {
  const {
    answersOf,
    baseBinary,
    deliveredTo,
    dispatchServer,
    expectNotListed,
    expectWithdrawn,
    issueAt,
    personAt,
    phase,
    promptedTurn,
    rolloutDirectory,
    row,
    requestsTrail,
    sessionStackAt,
    stand,
    startBaseFirst,
    takingTurn,
    turnsOf,
    withHeldTurn,
  } = harness;
  let { envoy, frames } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ envoy, frames } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(STEP_18_ROW, async () => {
    const ompBinary = running(LEGION_TEST_OMP, "LEGION_TEST_OMP");
    const listener = running(envoy, "the Envoy stack");
    const head = await phase("S5 declared Dispatch binary", dispatchServer);
    const local: Cleanup = [];
    const reads = bodyReadHold();
    try {
      const base = await phase("S5 base Dispatch stack and publisher hold", () =>
        startBaseFirst(rolloutDirectory, baseBinary(), listener.envoyUrl)
      );
      local.push(() => base.stop());
      const release1Process = await phase("S5 head Dispatch process", () =>
        base.startProcess({
          binary: head,
          env: { ENVOY_URL: listener.envoyUrl },
        })
      );
      const atBase = personAt(base.url);
      const release1 = personAt(release1Process.url);
      const rolloutIssue = await phase("S5 rollout project and issue", () =>
        issueAt(release1, "ROLL", "Roll release 1 out beside the base")
      );
      const s5Proxy = await phase("S5 Dispatch recording proxy", () =>
        startRecordingProxy(
          ({ method, path: route }) =>
            method === "GET" && ANSWERS_ROUTE.test(route) ? base.url : release1Process.url,
          reads.holds
        )
      );
      local.push(() => s5Proxy.stop());
      const s5 = await phase("Oh My Pi S5", () =>
        startOmpSession(ompBinary, "S5", sessionStackAt(s5Proxy.url, base.token), local)
      );

      interface RolloutPost {
        readonly name: string;
        readonly id: string;
        /** The text the checks look for: the whole body, or the head of a long one. */
        readonly body: string;
      }
      // With `held`, the release-1 issue post goes first, with a body longer than its frame
      // carries, and S5's read of the rest waits at the proxy: every card S5 receives after it
      // waits behind it, so S5 has received the three posts and shown none.
      const rolloutPosts = async (round: string, held: boolean): Promise<RolloutPost[]> => {
        const mentionBody = `A release-1 note on the rollout ${round} ${randomUUID()}`;
        if (held) reads.arm();
        const mention = CreatedPost.parse(
          await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
            body: held ? longBody(mentionBody) : mentionBody,
            mentions: [{ target: `session:${s5.sid}` }],
            delivery: "steer",
          })
        );
        if (held) {
          await deliveredTo(s5.sid, mention.id);
          await until("S5's read of the release-1 issue post's whole body", () =>
            reads.held.some((read) => read.endsWith(mention.id))
          );
        }
        const twinBody = `A base note on the rollout ${round} ${randomUUID()}`;
        const twin = CreatedPost.parse(
          await atBase("POST", `/api/v1/issues/${rolloutIssue}/messages`, {
            body: twinBody,
            target: `session:${s5.sid}`,
            delivery: "steer",
          })
        );
        const severalBody = `A note for two sessions on the rollout ${round} ${randomUUID()}`;
        const several = CreatedPost.parse(
          await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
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

      await s5.settled();
      let cardMark = 0;
      // S5's first request waits at the stand-in until the three posts reached S5, so the request
      // after that first one's step is made while all three are received and untaken.
      const taken = await withHeldTurn(s5, [shellStep("omp", "true")], async () => {
        const posts = await rolloutPosts("taken", true);
        cardMark = stand().turns.length;
        return posts;
      });
      try {
        await until("a request of S5 while the posts wait behind the held read", () =>
          turnsOf("S5", cardMark).length > 0 ? true : undefined
        );
      } finally {
        reads.release();
      }
      for (const post of taken) {
        const takes = await takingTurn("S5", cardMark, post.body);
        const sinceCards = turnsOf("S5", cardMark);
        const window = sinceCards.slice(0, sinceCards.indexOf(takes) + 1);
        expect(
          window.length,
          `S5's requests from its receipt of ${post.name} through the one that takes it:\n${requestsTrail(window, Object.fromEntries(taken.map((each) => [each.name, each.body])))}`
        ).toBeGreaterThan(1);
        expectNotListed(
          window,
          post.body,
          `${post.name}, from S5's receipt of it through the request that takes it`
        );
      }

      // Stop withdraws what S5 holds as a person's turn and no card (`withdrawForStop`, pi-envoy
      // extensions/envoy.ts). The cards behind the stopped turn, of release-1 comments and of the
      // base's messages alike, are taken in the next turn as a message's card is today; the direct
      // message S5 accepted as a pending turn is the one the Stop withdraws. The base holds the
      // publisher here, so a release-1 direct post reaches no session yet (a cost release 1 accepts
      // while the base serves) and the person's direct post is the base's direct message.
      const behindStop = async (
        round: string,
        send: () => Promise<RolloutPost[]>,
        withPendingTurn: boolean
      ): Promise<RolloutPost[]> => {
        await s5.settled();
        const stopMark = stand().turns.length;
        const { posts, pending } = await withHeldTurn(s5, STOPPED, async (turnId) => {
          let accepted: RolloutPost | undefined;
          if (withPendingTurn) {
            const body = `Hold the rollout until the canary is green ${randomUUID()}`;
            const { id } = CreatedPost.parse(
              await atBase("POST", `/api/v1/agents/${encodeURIComponent(s5.sid)}/messages`, {
                body,
                delivery: "steer",
              })
            );
            accepted = { name: "the direct message S5 accepted as a pending turn", id, body };
            // A message's take is `POST /api/v1/messages/{id}/deliveries/{attempt}/accept`
            // (`acceptMessageDelivery`, envoy-client src/dispatch-http.ts).
            await until("S5's take of the direct message into its queue", () =>
              s5Proxy.requests.some(
                (request) =>
                  request.method === "POST" &&
                  request.path === `/api/v1/messages/${id}/deliveries/1/accept` &&
                  request.status >= 200 &&
                  request.status < 300
              )
                ? true
                : undefined
            ).catch((error: unknown) => {
              const naming = s5Proxy.requests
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
          const stopped = StopAnswer.parse(
            await release1("POST", `/api/v2/agents/${encodeURIComponent(s5.sid)}/interrupts`, {
              turn_id: turnId,
            })
          );
          expect(
            stopped,
            `the Stop of S5's turn ${round}, which withdraws the direct post S5 accepted as a pending turn and no card`
          ).toEqual({ outcome: "stopped", withdrawn: accepted === undefined ? [] : [accepted.id] });
          return { posts: sent, pending: accepted };
        });
        if (pending !== undefined) await expectWithdrawn(pending.id, base);
        await promptedTurn(s5, `What is left of the rollout ${round}?`);
        const takes = await Promise.all(
          posts.map(async (post) => ({
            post,
            take: await takingTurn("S5", stopMark, post.body),
          }))
        );
        await s5.settled();
        await promptedTurn(s5, `What did people write ${round}?`);
        const later = turnsOf("S5", stopMark);
        const laterTrail = requestsTrail(
          later,
          Object.fromEntries(
            [...posts, ...(pending === undefined ? [] : [pending])].map((post) => [
              post.name,
              post.body,
            ])
          )
        );
        for (const { post, take } of takes) {
          expectNotListed(
            later.slice(0, later.indexOf(take) + 1),
            post.body,
            `${post.name}, whose card waited behind the turn Stop ended ${round}, through the request of the next turn that takes it; S5's requests since the Stop's phase began:\n${laterTrail}`
          );
        }
        if (pending !== undefined) {
          expectNotListed(
            later,
            pending.body,
            `${pending.name}, which the Stop withdrew, at every later request; S5's requests since the Stop's phase began:\n${laterTrail}`
          );
        }
        return posts;
      };
      await behindStop(
        "with release-1 comments",
        () => rolloutPosts("behind the Stop", false),
        true
      );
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
              await atBase("POST", `/api/v1/issues/${rolloutIssue}/messages`, {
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

      // The base lists a post once its outbox published it to S5's topic (the event's
      // `published_destinations`), and S5 receives it only once the listener relays it from S5's
      // consumer. With that consumer paused, the base lists the fourth post while S5 has not
      // received it, so S5 shows it as a mention; once the consumer resumes, S5 takes it as it
      // took the others.
      await s5.settled();
      const fourthBody = `A fourth note on the rollout ${randomUUID()}`;
      let resumeMark = 0;
      const paused = await pauseSessionConsumer(listener.natsUrl, s5.sid);
      const fourth = await (async (): Promise<RolloutPost> => {
        try {
          const { id } = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
              body: fourthBody,
              mentions: [{ target: `session:${s5.sid}` }],
              delivery: "steer",
            })
          );
          await deliveredTo(s5.sid, id);
          await until("the base's listing of the fourth post", async () =>
            (await answersOf(atBase, s5.sid, "command_outcomes=true&targeted_comments=true")).some(
              (item) => item.id === id
            )
              ? true
              : undefined
          );
          const shown = await promptedTurn(s5, "Read what people wrote.");
          const list = currentAnswers(shown);
          expect(
            timesIn(list, fourthBody),
            `the post whose delivery S5 has not received, shown as a mention; S5's list:\n${list}`
          ).toBeGreaterThan(0);
          await s5.settled();
          resumeMark = stand().turns.length;
          return { name: "the fourth post", id, body: fourthBody };
        } finally {
          await paused.resume();
        }
      })();
      const takesFourth = await takingTurn("S5", resumeMark, fourthBody);
      expectNotListed(
        [takesFourth],
        fourthBody,
        "the fourth post, beside the turn that takes it once its delivery arrived"
      );

      const listed = await answersOf(
        atBase,
        s5.sid,
        "command_outcomes=true&targeted_comments=true"
      );
      for (const post of [...taken, fourth]) {
        expect(
          listed
            .filter((item) => item.id === post.id && item.kind === "comment")
            .map((item) => item.targeted === true),
          `the base's listing of ${post.name}, which carries no targeted mark`
        ).toEqual([false]);
      }
      expect(
        s5Proxy.requests.filter(
          (request) =>
            request.method === "GET" && ANSWERS_ROUTE.test(request.path) && request.status === 200
        ).length,
        "S5's answers reads the base answered"
      ).toBeGreaterThan(0);
    } finally {
      reads.release();
      for (const step of local.splice(0).reverse()) await step();
    }
  });
});
