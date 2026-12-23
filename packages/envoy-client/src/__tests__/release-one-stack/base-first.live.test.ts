import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import { startDispatchStack } from "../../../test/dispatch-stack";
import {
  currentAnswers,
  framesOf,
  newestText,
  shellStep,
  startClaudeSession,
  startOmpSession,
  startRecordingProxy,
  timesIn,
} from "../../../test/release-one-stack";
import {
  ANSWERS_ROUTE,
  BASE_ANSWER_LIMIT_MS,
  BASE_FIRST_LIMIT_MS,
  CreatedPost,
  createStackHarness,
  DISPATCH_RELEASE_ONE_WEB_DIST,
  type Gate,
  LEGION_TEST_CLAUDE,
  LEGION_TEST_OMP,
  PERSON,
  running,
  STEP_18_ROW,
  STOPPED,
  StopAnswer,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("base-first");
describe.skipIf(!stackEnabled)("release 1 beside the base on a local stack", () => {
  const {
    answersOf,
    baseBinary,
    baseDirectory,
    cleanup,
    deliveredTo,
    dispatchServer,
    expectNotListed,
    issueAt,
    personAt,
    phase,
    promptedTurn,
    rolloutDirectory,
    sessionStackAt,
    stand,
    startBaseFirst,
    takingTurn,
    turnsOf,
    withHeldTurn,
  } = harness;
  let { envoy, frames, identity, plugin } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ envoy, frames, identity, plugin } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  test("c-one-frame-family: S3 (Claude Code) answers a direct message a base process sent as a message frame at the head's message reply route", async () => {
    const listener = running(envoy, "the Envoy stack");
    const head = await phase("S3 declared Dispatch binary", dispatchServer);
    const base = await phase("S3 base Dispatch stack", () =>
      startDispatchStack({
        work: baseDirectory,
        binary: baseBinary(),
        ...(DISPATCH_RELEASE_ONE_WEB_DIST === undefined || DISPATCH_RELEASE_ONE_WEB_DIST === ""
          ? {}
          : { webDist: DISPATCH_RELEASE_ONE_WEB_DIST }),
        env: {
          ENVOY_URL: listener.envoyUrl,
          ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
          DISPATCH_SIGNING_KEY: fixtureSecret("sig"),
        },
      })
    );
    try {
      await phase("S3 base publisher hold", () =>
        until("the base to take the outbox's publisher hold", () =>
          readFileSync(base.log, "utf8").includes("dispatch outbox: took the publisher hold")
        )
      );
      const headProcess = await phase("S3 head Dispatch process", () =>
        base.startProcess({ binary: head })
      );
      const headProxy = await phase("S3 head recording proxy", () =>
        startRecordingProxy(() => headProcess.url)
      );
      try {
        const s3 = await phase("Claude Code S3", () =>
          startClaudeSession(
            running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
            plugin,
            "S3",
            randomUUID(),
            sessionStackAt(headProxy.url, base.token),
            cleanup
          )
        );
        const sent = await fetch(`${base.url}/api/v1/agents/${s3.sid}/messages`, {
          method: "POST",
          headers: { "Content-Type": "application/json", "X-Dispatch-User": PERSON },
          body: JSON.stringify({
            body: `Which region is primary ${randomUUID()}`,
            delivery: "btw",
          }),
        });
        const text = await sent.text();
        expect(sent.status, text).toBe(201);
        const message = z.object({ id: z.string() }).parse(JSON.parse(text)).id;

        restartRowGuard(BASE_ANSWER_LIMIT_MS);
        const answer = await until(
          `S3's answer to ${message} at the head's message reply route (no answer came within ${BASE_ANSWER_LIMIT_MS} ms)`,
          () =>
            headProxy.requests.find(
              (request) =>
                request.method === "POST" &&
                (request.path === `/api/v1/messages/${message}/reply` ||
                  request.path === `/api/v2/messages/${message}/replies`) &&
                request.status < 300
            )
        );
        console.log(`S3 answered at ${answer.status} ${answer.method} ${answer.path}`);
        const reply = await until("the answer stored as the attempt's reply", async () => {
          const rows = await base.readDatabase(
            (db) => db<{ reply_id: string | null }[]>`
              select reply_id::text from comment_deliveries
              where comment_id = ${message} and target = ${`session:${s3.sid}`} and attempt = 1`
          );
          return rows[0]?.reply_id ?? undefined;
        });
        const author = await base.readDatabase(
          (db) => db<{ author: { kind: string; id: string } }[]>`
            select author from comments where id = ${reply}`
        );
        expect(author[0]?.author).toMatchObject({ kind: "session", id: s3.sid });
      } finally {
        await headProxy.stop();
      }
    } finally {
      await base.stop();
    }
  });

  test(
    STEP_18_ROW,
    async () => {
      useRowGuard(BASE_FIRST_LIMIT_MS);
      const ompBinary = running(LEGION_TEST_OMP, "LEGION_TEST_OMP");
      const listener = running(envoy, "the Envoy stack");
      const head = await phase("S5 declared Dispatch binary", dispatchServer);
      const local: Cleanup = [];
      const held = new Map<string, Gate<"forward" | "drop">>();
      const reached = new Set<string>();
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
          startRecordingProxy(({ method, path: route }) =>
            method === "GET" && ANSWERS_ROUTE.test(route) ? base.url : release1Process.url
          )
        );
        local.push(() => s5Proxy.stop());
        const s5 = await phase("Oh My Pi S5", () =>
          startOmpSession(ompBinary, "S5", sessionStackAt(s5Proxy.url, base.token), local)
        );

        interface RolloutPost {
          readonly name: string;
          readonly id: string;
          readonly body: string;
        }
        const rolloutPosts = async (round: string): Promise<RolloutPost[]> => {
          const twinBody = `A base note on the rollout ${round} ${randomUUID()}`;
          const twin = CreatedPost.parse(
            await atBase("POST", `/api/v1/issues/${rolloutIssue}/messages`, {
              body: twinBody,
              target: `session:${s5.sid}`,
              delivery: "steer",
            })
          );
          const mentionBody = `A release-1 note on the rollout ${round} ${randomUUID()}`;
          const mention = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
              body: mentionBody,
              mentions: [{ target: `session:${s5.sid}` }],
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
        const takeMark = stand().turns.length;
        // The turn's first request takes a step once the posts reached S5, so S5 asks the model
        // again while their deliveries wait for the turn to end.
        const taken = await withHeldTurn(s5, [shellStep("omp", "true")], () =>
          rolloutPosts("taken")
        );
        for (const post of taken) await takingTurn("S5", takeMark, post.body);
        const turns = turnsOf("S5", takeMark);
        for (const post of taken) {
          const takes = turns.findIndex((turn) => newestText(turn).includes(post.body));
          expectNotListed(
            turns.slice(0, takes + 1),
            post.body,
            `${post.name}, while its delivery is untaken and beside the turn that takes it`
          );
        }
        const issuePost = taken[1]?.body ?? "";
        expect(
          turns.findIndex((turn) => newestText(turn).includes(issuePost)),
          "S5's requests before the release-1 issue post's card, the first of which S5 sent before the posts"
        ).toBeGreaterThan(1);

        await s5.settled();
        const stopMark = stand().turns.length;
        const withdrawn = await withHeldTurn(s5, STOPPED, async (turnId) => {
          const posts = await rolloutPosts("withdrawn");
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
        for (const post of [
          ...taken,
          { name: "the fourth post", id: fourth.id, body: fourthBody },
        ]) {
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
        for (const step of local.splice(0).reverse()) await step();
      }
    },
    BASE_FIRST_LIMIT_MS
  );
});
