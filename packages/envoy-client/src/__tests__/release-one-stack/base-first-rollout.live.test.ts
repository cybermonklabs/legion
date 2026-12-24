import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  bodyReadHold,
  currentAnswers,
  framesOf,
  shellStep,
  startOmpSession,
  startRecordingProxy,
  timesIn,
} from "../../../test/release-one-stack";
import {
  ANSWERS_ROUTE,
  CreatedPost,
  createStackHarness,
  type Gate,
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
    const held = new Map<string, Gate<"forward" | "drop">>();
    const reached = new Set<string>();
    const reads = bodyReadHold();
    try {
      const baseListener = await phase("S5 listener recording proxy", () =>
        startRecordingProxy(() => listener.envoyUrl, {
          before: ({ path: route, body }) => {
            if (route !== "/v1/messages/send") return undefined;
            const found = [...held].find(([marker]) => body.includes(marker));
            if (found === undefined) return undefined;
            reached.add(found[0]);
            return found[1].promise;
          },
        })
      );
      local.push(() => baseListener.stop());
      const base = await phase("S5 base Dispatch stack and publisher hold", () =>
        startBaseFirst(rolloutDirectory, baseBinary(), baseListener.url)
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

      await s5.settled();
      const stopMark = stand().turns.length;
      const withdrawn = await withHeldTurn(s5, STOPPED, async (turnId) => {
        const posts = await rolloutPosts("withdrawn", false);
        const stopped = StopAnswer.parse(
          await release1("POST", `/api/v2/agents/${encodeURIComponent(s5.sid)}/interrupts`, {
            turn_id: turnId,
          })
        );
        expect(stopped.outcome, "the Stop of S5's turn").toBe("stopped");
        return posts;
      });
      await promptedTurn(s5, "What is left of the rollout?");
      const later = turnsOf("S5", stopMark);
      for (const post of withdrawn) {
        expectNotListed(later, post.body, `${post.name}, once a stop withdrew it`);
      }

      const unreceived = randomUUID();
      const gate = Promise.withResolvers<"forward" | "drop">();
      held.set(unreceived, gate);
      const fourthBody = `A fourth note on the rollout ${unreceived}`;
      const fourth = CreatedPost.parse(
        await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
          body: fourthBody,
          mentions: [{ target: `session:${s5.sid}` }],
          delivery: "steer",
        })
      );
      await until("the base's send of the fourth post, held before the listener", () =>
        reached.has(unreceived) ? true : undefined
      );
      const shown = await promptedTurn(s5, "Read what people wrote.");
      const list = currentAnswers(shown);
      expect(
        timesIn(list, fourthBody),
        `the post whose delivery S5 has not received, shown as a mention:\n${list}`
      ).toBeGreaterThan(0);
      expect(
        framesOf(running(frames, "the frame capture"), s5.sid, fourth.id),
        "the frames of the fourth post on S5's subject"
      ).toEqual([]);
      gate.resolve("forward");

      const listed = await answersOf(
        atBase,
        s5.sid,
        "command_outcomes=true&targeted_comments=true"
      );
      for (const post of [...taken, { name: "the fourth post", id: fourth.id, body: fourthBody }]) {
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
      for (const gate of held.values()) gate.resolve("drop");
      reads.release();
      for (const step of local.splice(0).reverse()) await step();
    }
  });
});
