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
  type ProxyVerdict,
  type SessionStack,
  startRecordingProxy,
  stringsIn,
} from "../../../test/release-one-stack";
import { running, type StackHarness } from "./stack-harness";

export const ANSWER_NOT_STORED_ROW_BUDGET_MS = 30_000;

export type UnstoredPost = "btw" | "typed";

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

async function sessionWhoseAnswersAreHeld(
  harness: StackHarness,
  label: string,
  command: string,
  start: StartSession
) {
  const { cleanup, directPost, phase, repliesTo, stand, turnsOf } = harness;
  const dispatch = running(harness.stack, "the Dispatch stack");
  const older = await phase("the older build beside release 1", () =>
    dispatch.startProcess({ binary: harness.baseBinary() })
  );
  const released = Promise.withResolvers<void>();
  const answersRoute = (post: string): string => `/api/v1/comments/${post}/direct-replies`;
  const held = new Map<string, string>();
  let serving = dispatch.url;
  let asPerson = harness.signedInAt(serving);
  let verdict: () => ProxyVerdict = () => "forward";
  const proxy = startRecordingProxy(() => serving, {
    before: ({ path: route, body }) => {
      if (!route.endsWith("/direct-replies")) return undefined;
      held.set(route, body);
      return released.promise.then(() => verdict());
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
    stringsIn(turn.request.body.messages)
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

  const askedAside = async (): Promise<Answered> => {
    const question = `Which flag gates the rollout ${randomUUID()}`;
    const answer = `The canary flag gates it ${randomUUID()}.`;
    stand().answer(async (turn) => {
      if (turn.label !== label || !newInputText(turn).includes(question)) return undefined;
      await released.promise;
      return [{ type: "text", text: answer }];
    });
    const { id } = await directPost(session.sid, { body: question, delivery: "btw" }, asPerson);
    const seen = () => turnsOf(label, 0).some((turn) => newInputText(turn).includes(question));
    for (const end = Date.now() + 12_000; Date.now() < end && !seen(); ) await Bun.sleep(50);
    console.log(`DIAG asked aside ${id} seen=${seen()}`);
    if (!seen()) {
      const rows = await dispatch.readDatabase(async (db) => ({
        deliveries: await db`select to_jsonb(d) as row from comment_deliveries d where comment_id = ${id}`,
        acceptances: await db`select to_jsonb(d) as row from comment_acceptances d where comment_id = ${id}`,
        events: await db`select type, payload from events order by seq desc limit 12`,
      }));
      console.log(`DIAG post ${id} rows ${JSON.stringify(rows)}`);
      console.log(`DIAG proxy ${JSON.stringify(proxy.requests.slice(-25).map((r) => `${r.status} ${r.method} ${r.path}`))}`);
      console.log(`DIAG turns ${JSON.stringify(turnsOf(label, 0).map((turn) => newInputText(turn).slice(-160)))}`);
      const { home, sessions } = Reflect.get(globalThis, "diagHome");
      const run = Bun.spawnSync(["bash", "-c", `for f in $(find ${home} ${sessions} -name '*.log' -o -name '*.jsonl' | head -12); do echo "== $f"; tail -n 60 "$f" | cut -c1-900; done; echo "== server"; for f in $(ls -t $(dirname ${dispatch.log})/process-*/*.log $(dirname $(dirname ${dispatch.log}))/process-*/*.log 2>/dev/null | head -4); do echo "== $f"; tail -n 40 "$f" | cut -c1-600; done`]);
      console.log(`DIAG logs ${run.stdout.toString()} ${run.stderr.toString()}`);
    }
    await until(`${label}'s side question at the stand-in model`, seen);
    return { post: id, text: answer };
  };
  const typedCommand = async (): Promise<Answered> => {
    const { id } = await directPost(session.sid, { body: command }, asPerson);
    const outcome = await until(`${label}'s outcome of ${command}`, () =>
      held.get(answersRoute(id))
    );
    return { post: id, text: DirectReply.required().parse(JSON.parse(outcome)).body };
  };
  return {
    session,
    triesOf,
    noticesIn,
    noticeOf,
    nextResult,
    runs,
    askedAside,
    typedCommand,
    resultsRead: () => ran,
    async olderServesAlone(): Promise<void> {
      await phase("release 1's stop", () => dispatch.stopFirst());
      serving = older.url;
      released.resolve();
    },
    async releaseOneServesAgain(): Promise<void> {
      const { url } = await phase("release 1 serves again", async () =>
        dispatch.startProcess({ binary: await harness.dispatchServer() })
      );
      serving = url;
      asPerson = harness.signedInAt(url);
    },
    answersGet(next: () => ProxyVerdict): void {
      verdict = next;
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
    `the result of ${label}'s own answer while the older build alone serves`
  ).toContain(NO_ROUTE_ROLLING_RELEASE_MESSAGE);
}

export async function tellsWhatWasNotStored(
  harness: StackHarness,
  label: string,
  command: string,
  start: StartSession,
  posts: readonly UnstoredPost[] = ["btw", "typed"]
): Promise<void> {
  const { repliesTo, stand } = harness;
  const scene = await sessionWhoseAnswersAreHeld(harness, label, command, start);
  const { session, triesOf, noticesIn, noticeOf, nextResult } = scene;
  const lost: Answered[] = [];
  for (const kind of posts) {
    lost.push(await (kind === "btw" ? scene.askedAside() : scene.typedCommand()));
  }
  const first = lost[0];
  if (first === undefined) throw new Error("the row names no post");

  const holdsEachNotice = (turn: ModelTurn): boolean =>
    turn.label === label && lost.every(({ post }) => noticesIn(turn, post).length > 0);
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

  await scene.olderServesAlone();
  await expectOwnAnswerRefused(scene, label, first.post);

  for (const { post, text } of lost) {
    await until(
      `the last try of ${label}'s answer to ${post}`,
      () => triesOf(post, text).length >= ROUTE_TRIES
    );
  }
  triesLeft = false;
  triesOver.resolve();

  const again: (Answered & { readonly args: string[] })[] = [];
  for (const { post, text } of lost) {
    const notice = await noticeOf(post);
    expect(notice).toContain(text);
    expect(triesOf(post, text)).toEqual(Array(ROUTE_TRIES).fill(404));
    expect(await repliesTo(post), `the stored answers to ${post}`).toEqual([]);
    again.push({ post, text, args: commandOf(notice, text) });
  }

  await scene.releaseOneServesAgain();
  servesAgain.resolve({ commands: again.map(({ args }) => args), after: scene.resultsRead() });
  for (const { args, ...answered } of again) {
    const result = await nextResult(args);
    await scene.expectOneStoredAnswer(
      answered,
      `that ${label} sent again, whose command said: ${result}`
    );
  }
}

export async function storesWhatWaited(
  harness: StackHarness,
  label: string,
  command: string,
  start: StartSession
): Promise<void> {
  const { repliesTo, turnsOf } = harness;
  const scene = await sessionWhoseAnswersAreHeld(harness, label, command, start);
  const { triesOf } = scene;
  const aside = await scene.askedAside();
  const waiting = [aside, await scene.typedCommand()];
  const triedWith = (status: number): Promise<unknown> =>
    until(`a try of each answer of ${label} that gets ${status}`, () =>
      waiting.every(({ post, text }) => triesOf(post, text).includes(status))
    );

  scene.answersGet(() => "drop");
  await scene.olderServesAlone();
  await triedWith(503);
  scene.answersGet(() => "forward");
  await expectOwnAnswerRefused(scene, label, aside.post);
  await triedWith(404);
  for (const { post } of waiting) {
    expect(await repliesTo(post), `the stored answers to ${post}`).toEqual([]);
  }

  await scene.releaseOneServesAgain();
  await triedWith(201);
  for (const answered of waiting) {
    await scene.expectOneStoredAnswer(answered, `that ${label}'s plugin kept`);
    expect(triesOf(answered.post, answered.text).at(-1)).toBe(201);
  }

  scene.answersGet(() =>
    Response.json({ code: "REPLY_FORBIDDEN", error: "the thread is closed" }, { status: 403 })
  );
  const refused = await scene.askedAside();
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
