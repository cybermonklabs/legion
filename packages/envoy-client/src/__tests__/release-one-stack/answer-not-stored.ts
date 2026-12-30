import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { type Block, type Cleanup, toolResultsIn } from "../../../../pi-shared/test/omp-harness";
import { commandOf, ROUTE_TRIES } from "../../../test/direct-reply-stand-in";
import {
  type ModelTurn,
  newInputText,
  type SessionStack,
  startRecordingProxy,
  stringsIn,
} from "../../../test/release-one-stack";
import { running, type StackHarness } from "./stack-harness";

export const ANSWER_NOT_STORED_ROW_BUDGET_MS = 30_000;

export type UnstoredPost = "btw" | "typed";

interface ToldSession {
  readonly sid: string;
  prompt(text: string): void | Promise<void>;
  dispatch(args: readonly string[]): Block;
}

const DirectReply = z.object({ body: z.string().optional() });

export async function tellsWhatWasNotStored(
  harness: StackHarness,
  label: string,
  command: string,
  start: (stack: SessionStack, cleanup: Cleanup) => Promise<ToldSession>,
  posts: readonly UnstoredPost[] = ["btw", "typed"]
): Promise<void> {
  const { cleanup, directPost, phase, repliesTo, stand, turnsOf } = harness;
  const dispatch = running(harness.stack, "the Dispatch stack");
  const older = await phase("the older build beside release 1", () =>
    dispatch.startProcess({ binary: harness.baseBinary() })
  );
  const olderAlone = Promise.withResolvers<void>();
  const answersRoute = (post: string): string => `/api/v1/comments/${post}/direct-replies`;
  const held = new Map<string, string>();
  let serving = dispatch.url;
  const proxy = startRecordingProxy(() => serving, {
    before: ({ path: route, body }) => {
      if (!route.endsWith("/direct-replies")) return undefined;
      held.set(route, body);
      return olderAlone.promise.then(() => "forward" as const);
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

  const noticeIn = (turn: ModelTurn, post: string): string | undefined =>
    new RegExp(
      `Dispatch did not store [^\\n]*\\(comment ${post}\\)[\\s\\S]*?\\nTo send it again: dispatch comment [\\s\\S]*? --reply-to ${post}`
    ).exec(stringsIn(turn.request.body.messages).join("\n"))?.[0];
  const noticeOf = (post: string): Promise<string> => {
    const held = (): string | undefined => {
      for (const turn of turnsOf(label, 0)) {
        const notice = noticeIn(turn, post);
        if (notice !== undefined) return notice;
      }
      return undefined;
    };
    return until(`${label} to hold the notice of its answer to ${post}`, async () => {
      if (held() !== undefined) return held();
      const asked = `Read what came in ${randomUUID()}.`;
      await session.prompt(asked);
      await until(
        `${label}'s turn on "${asked}", or on the notice`,
        () =>
          held() !== undefined ||
          turnsOf(label, 0).some((turn) => newInputText(turn).includes(asked))
      );
      return held();
    });
  };

  const askedAside = async (): Promise<{ post: string; text: string }> => {
    const question = `Which flag gates the rollout ${randomUUID()}`;
    const answer = `The canary flag gates it ${randomUUID()}.`;
    stand().answer(async (turn) => {
      if (turn.label !== label || !newInputText(turn).includes(question)) return undefined;
      await olderAlone.promise;
      return [{ type: "text", text: answer }];
    });
    const { id } = await directPost(session.sid, { body: question, delivery: "btw" });
    await until(`${label}'s side question at the stand-in model`, () =>
      turnsOf(label, 0).some((turn) => newInputText(turn).includes(question))
    );
    return { post: id, text: answer };
  };
  const typedCommand = async (): Promise<{ post: string; text: string }> => {
    const { id } = await directPost(session.sid, { body: command });
    const outcome = await until(`${label}'s outcome of ${command}`, () =>
      held.get(answersRoute(id))
    );
    return { post: id, text: DirectReply.required().parse(JSON.parse(outcome)).body };
  };
  const lost: { post: string; text: string }[] = [];
  for (const kind of posts) lost.push(await (kind === "btw" ? askedAside() : typedCommand()));
  const first = lost[0];
  if (first === undefined) throw new Error("the row names no post");

  const holdsEachNotice = (turn: ModelTurn): boolean =>
    turn.label === label && lost.every(({ post }) => noticeIn(turn, post) !== undefined);
  const servesAgain = Promise.withResolvers<{
    commands: readonly (readonly string[])[];
    after: number;
  }>();
  stand().answer(async (turn) => {
    if (!holdsEachNotice(turn)) return undefined;
    const { commands, after } = await servesAgain.promise;
    const args = commands[toolResultsIn(turn.request).length - after];
    return args === undefined ? undefined : [session.dispatch(args)];
  });
  let triesLeft = true;
  const triesOver = Promise.withResolvers<void>();
  stand().answer(async (turn) => {
    if (!triesLeft || turn.label !== label || toolResultsIn(turn.request).length === 0) {
      return undefined;
    }
    await triesOver.promise;
    return holdsEachNotice(turn) ? undefined : [{ type: "text", text: "Done." }];
  });

  await phase("release 1's stop", () => dispatch.stopFirst());
  serving = older.url;
  olderAlone.resolve();

  expect(
    await runs(["comment", "--reply-to", first.post, "--body", `My own answer ${randomUUID()}.`]),
    `the result of ${label}'s own answer while the older build alone serves`
  ).toContain(NO_ROUTE_ROLLING_RELEASE_MESSAGE);

  for (const { post, text } of lost) {
    await until(
      `the last try of ${label}'s answer to ${post}`,
      () => triesOf(post, text).length >= ROUTE_TRIES
    );
  }
  triesLeft = false;
  triesOver.resolve();

  const again: { post: string; text: string; args: string[] }[] = [];
  for (const { post, text } of lost) {
    const notice = await noticeOf(post);
    const args = commandOf(notice);
    expect(args).toContain(text);
    expect(triesOf(post, text)).toEqual(Array(ROUTE_TRIES).fill(404));
    expect(await repliesTo(post), `the stored answers to ${post}`).toEqual([]);
    again.push({ post, text, args });
  }

  const release1 = await phase("release 1 serves again", async () =>
    dispatch.startProcess({ binary: await harness.dispatchServer() })
  );
  serving = release1.url;
  servesAgain.resolve({ commands: again.map(({ args }) => args), after: ran });
  for (const { post, text, args } of again) {
    const result = await nextResult(args);
    expect(
      (await repliesTo(post)).filter((reply) => reply.body === text),
      `the answer to ${post} that ${label} sent again, whose command said: ${result}`
    ).toMatchObject([
      { author: { kind: "session", id: session.sid }, direct_session_id: session.sid },
    ]);
  }
}
