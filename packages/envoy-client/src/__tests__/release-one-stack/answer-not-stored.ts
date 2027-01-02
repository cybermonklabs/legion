import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { type Block, type Cleanup, toolResultsIn } from "../../../../pi-shared/test/omp-harness";
import { commandOf } from "../../../test/direct-reply-stand-in";
import {
  type ModelTurn,
  newInputText,
  type ProxyVerdict,
  type SessionStack,
  startRecordingProxy,
  stringsIn,
} from "../../../test/release-one-stack";
import { running, type StackHarness } from "./stack-harness";

export const ANSWER_NOT_STORED_ROW_BUDGET_MS = 30_000;

const LONGER_THAN_AN_IDLE_CODEX_LEAVES_ITS_QUEUE_MS = 12_000;

export type AnsweredPost = "btw" | "typed";

interface AnsweringSession {
  readonly sid: string;
  prompt(text: string): void | Promise<void>;
  dispatch(args: readonly string[]): Block;
}

type StartSession = (stack: SessionStack, cleanup: Cleanup) => Promise<AnsweringSession>;

interface Answered {
  readonly post: string;
  readonly text: string;
}

const DirectReply = z.object({ body: z.string().optional() });

const RECORDED_POST = "00000000-0000-4000-8000-000000000000";

const { base: olderBuildsAnswers } = z
  .object({
    base: z.array(
      z.object({
        method: z.string(),
        path: z.string(),
        status: z.number(),
        connection: z.string(),
        body: z.unknown(),
      })
    ),
  })
  .parse(
    JSON.parse(
      readFileSync(
        new URL("../../../../contracts/fixtures/no_route_answers.json", import.meta.url),
        "utf8"
      )
    )
  );

const answersRoute = (post: string): string => `/api/v1/comments/${post}/direct-replies`;

function noRouteAnswer(post: string): Response {
  const recorded = running(
    olderBuildsAnswers.find(
      ({ method, path }) => method === "POST" && path === answersRoute(RECORDED_POST)
    ),
    "the recording of an older build's answer to a direct reply"
  );
  return new Response(JSON.stringify(recorded.body).replaceAll(RECORDED_POST, post), {
    status: recorded.status,
    headers: { "Content-Type": "application/json", Connection: recorded.connection },
  });
}

async function sessionWhoseAnswersAreHeld(
  harness: StackHarness,
  label: string,
  command: string,
  start: StartSession
) {
  const { cleanup, directPost, phase, repliesTo, stand, turnsOf } = harness;
  const dispatch = running(harness.stack, "the Dispatch stack");
  const released = Promise.withResolvers<void>();
  const held = new Map<string, string>();
  let verdict: (post: string) => ProxyVerdict = () => "forward";
  const proxy = startRecordingProxy(() => dispatch.url, {
    before: ({ path: route, body }) => {
      const post = /^\/api\/v1\/comments\/([^/]+)\/direct-replies$/.exec(route)?.[1];
      if (post === undefined) return undefined;
      held.set(post, body);
      return released.promise.then(() => verdict(post));
    },
  });
  cleanup.push(() => proxy.stop());
  const session = await phase(`session ${label}`, () =>
    start(harness.sessionStackAt(proxy.url, dispatch.token), cleanup)
  );

  const triesOf = (post: string, text: string): number[] =>
    proxy.requests
      .filter(
        (request) =>
          request.path === answersRoute(post) &&
          DirectReply.parse(JSON.parse(request.body)).body === text
      )
      .map((request) => request.status);

  let ran = 0;
  const nextResult = async (args: readonly string[]): Promise<string> => {
    const results = await until(`the result of ${label}'s dispatch ${args.join(" ")}`, () =>
      turnsOf(label, 0)
        .map((turn) => toolResultsIn(turn.request))
        .find((found) => found.length > ran)
    );
    ran += 1;
    return results[ran - 1]?.text ?? "";
  };
  const runs = async (args: readonly string[]): Promise<string> => {
    const asked = `Run your next command ${randomUUID()}.`;
    stand().answer((turn) =>
      turn.label === label && newInputText(turn).includes(asked)
        ? [session.dispatch(args)]
        : undefined
    );
    await session.prompt(asked);
    return nextResult(args);
  };

  const noticesIn = (turn: ModelTurn, post: string): string[] =>
    stringsIn(turn.request.body["messages"])
      .join("\n")
      .match(
        new RegExp(
          `Dispatch did not store [^\\n]*\\(comment ${post}\\)[\\s\\S]*?\\nTo send it again: dispatch comment [^\\n]*`,
          "g"
        )
      ) ?? [];
  const noticeOf = (post: string): Promise<string> => {
    const held = (): string | undefined => {
      for (const turn of turnsOf(label, 0)) {
        const [notice] = noticesIn(turn, post);
        if (notice !== undefined) return notice;
      }
      return undefined;
    };
    let nextPromptAt = 0;
    return until(`${label} to hold the notice of its answer to ${post}`, async () => {
      if (held() === undefined && Date.now() >= nextPromptAt) {
        await session.prompt(`Read what came in ${randomUUID()}.`);
        nextPromptAt = Date.now() + LONGER_THAN_AN_IDLE_CODEX_LEAVES_ITS_QUEUE_MS;
      }
      return held();
    });
  };

  const askedAside = async (): Promise<Answered> => {
    const question = `Which flag gates the rollout ${randomUUID()}`;
    const answer = `The canary flag gates it ${randomUUID()}.`;
    stand().answer(async (turn) => {
      if (turn.label !== label || !newInputText(turn).includes(question)) return undefined;
      await released.promise;
      return [{ type: "text", text: answer }];
    });
    const { id } = await directPost(session.sid, { body: question, delivery: "btw" });
    await until(`${label}'s side question at the stand-in model`, () =>
      turnsOf(label, 0).some((turn) => newInputText(turn).includes(question))
    );
    return { post: id, text: answer };
  };
  const typedCommand = async (): Promise<Answered> => {
    const { id } = await directPost(session.sid, { body: command });
    const outcome = await until(`${label}'s outcome of ${command}`, () => held.get(id));
    return { post: id, text: DirectReply.required().parse(JSON.parse(outcome)).body };
  };
  return {
    triesOf,
    noticesIn,
    noticeOf,
    runs,
    askedAside,
    typedCommand,
    answersGet(next: (post: string) => ProxyVerdict): void {
      verdict = next;
      released.resolve();
    },
    async expectOneStoredAnswer({ post, text }: Answered, why: string): Promise<void> {
      expect(
        (await repliesTo(post)).filter((reply) => reply.body === text),
        `the answer to ${post} ${why}`
      ).toMatchObject([
        { author: { kind: "session", id: session.sid }, direct_session_id: session.sid },
      ]);
    },
  };
}

async function expectOwnAnswerRefused(
  { runs }: Pick<Awaited<ReturnType<typeof sessionWhoseAnswersAreHeld>>, "runs">,
  label: string,
  post: string
): Promise<void> {
  expect(
    await runs(["comment", "--reply-to", post, "--body", `My own answer ${randomUUID()}.`]),
    `the result of ${label}'s own answer while Dispatch has no route for it`
  ).toContain(NO_ROUTE_ROLLING_RELEASE_MESSAGE);
}

export async function storesWhatWaited(
  harness: StackHarness,
  label: string,
  command: string,
  start: StartSession,
  posts: readonly [AnsweredPost, ...AnsweredPost[]] = ["btw", "typed"]
): Promise<void> {
  const { repliesTo, turnsOf } = harness;
  const scene = await sessionWhoseAnswersAreHeld(harness, label, command, start);
  const { triesOf } = scene;
  const answers = { btw: scene.askedAside, typed: scene.typedCommand };
  const [kind, ...others] = posts;
  const first = await answers[kind]();
  const waiting = [first];
  for (const other of others) waiting.push(await answers[other]());
  const triedWith = (status: number): Promise<unknown> =>
    until(`a try of each answer of ${label} that gets ${status}`, () =>
      waiting.every(({ post, text }) => triesOf(post, text).includes(status))
    );

  scene.answersGet(() => "drop");
  await triedWith(503);
  scene.answersGet(noRouteAnswer);
  await expectOwnAnswerRefused(scene, label, first.post);
  await triedWith(404);
  for (const { post } of waiting) {
    expect(await repliesTo(post), `the stored answers to ${post}`).toEqual([]);
  }

  scene.answersGet(() => "forward");
  await triedWith(201);
  for (const answered of waiting) {
    await scene.expectOneStoredAnswer(answered, `that ${label}'s plugin kept`);
    expect(triesOf(answered.post, answered.text).at(-1)).toBe(201);
  }

  scene.answersGet(() =>
    Response.json({ code: "REPLY_FORBIDDEN", error: "the thread is closed" }, { status: 403 })
  );
  const refused = await answers[kind]();
  const notice = await scene.noticeOf(refused.post);
  scene.answersGet(() => "forward");
  expect(notice).toContain(refused.text);
  expect(triesOf(refused.post, refused.text)).toEqual([403]);
  const args = commandOf(notice, refused.text);
  const result = await scene.runs(args);
  await scene.expectOneStoredAnswer(
    refused,
    `that ${label} sent again, whose command said: ${result}`
  );
  const newest = turnsOf(label, 0).at(-1);
  if (newest === undefined) throw new Error(`${label} asked its model nothing`);
  expect(scene.noticesIn(newest, refused.post)).toHaveLength(1);
}
