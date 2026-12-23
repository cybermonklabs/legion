import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  currentAnswers,
  framesOf,
  newestText,
  publishForgedPost,
  shellStep,
  startClaudeSession,
  timesIn,
  watchAgentStream,
} from "../../../test/release-one-stack";
import {
  type Attempt,
  answerOf,
  createStackHarness,
  LEGION_TEST_CLAUDE,
  type Post,
  running,
  STOPPED,
  StopAnswer,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("direct");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    answered,
    attemptsOf,
    claude,
    cleanup,
    database,
    deliveredTo,
    directPost,
    expectNoMessageRoute,
    expectNotListed,
    heldSends,
    live,
    mentionOf,
    postOf,
    posted,
    promptedTurn,
    recordedSince,
    repliesTo,
    session,
    stand,
    takingTurn,
    turnsOf,
    withHeldTurn,
    wrote,
  } = harness;
  let { envoy, envoyProxy, frames, issue, model, plugin, sessionStack, stack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ envoy, envoyProxy, frames, issue, model, plugin, sessionStack, stack } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  test("c-direct-post: a session's own post still lands as that session on the cookie stack", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");

    const id = posted(
      await live.runAs(s.sid, "comment", ["--issue", issue, "--body", `From S ${randomUUID()}`])
    );

    expect(await postOf(id)).toMatchObject({
      issue_key: issue,
      author: { kind: "session", id: s.sid },
    });
    expectNoMessageRoute(mark, "S's own post");
  });

  test("c-direct-post: an aside post reaches S as an aside and S takes it", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const body = `Before you go on ${randomUUID()}`;

    const post = await directPost(s.sid, { body, delivery: "aside" });

    expect(post.body).toBe(body);
    await answerOfAttempt(post.id, `session:${s.sid}`);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ delivery: "aside" });
    expect(attempt?.accepted_at).not.toBeNull();
    expect(
      framesOf(running(frames, "the frame capture"), s.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["aside"]);
    expectNoMessageRoute(mark, "the aside post");
  });

  test("c-direct-post: a post to S that names T reaches only S, and S's take succeeds", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const t = session("T");

    const post = await directPost(s.sid, { body: `Ask session:${t.sid} about the deploy too.` });

    await answerOfAttempt(post.id, `session:${s.sid}`);
    const attempts = await attemptsOf(post.id);
    expect(attempts.map((each) => each.target)).toEqual([`session:${s.sid}`]);
    expect(attempts[0]?.accepted_at).not.toBeNull();
    expect(framesOf(running(frames, "the frame capture"), t.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the post that names T");
  });

  test("c-direct-post: T's answers to S's post are refused at every answer route and store nothing", async () => {
    const s = session("S");
    const t = session("T");
    const dispatch = running(stack, "the Dispatch stack");
    const post = await directPost(s.sid, { body: `Which build is live ${randomUUID()}` });
    const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
    const before = await repliesTo(post.id);
    const actor = { kind: "session", id: t.sid };

    for (const [route, input] of [
      [`/api/v1/comments/${post.id}/direct-replies`, { attempt: 1, body: "Mine." }],
      [
        `/api/v1/comments/${post.id}/direct-replies`,
        { attempt: 1, body: "Ran it.", command_outcome: "ran" },
      ],
      [`/api/v1/comments/${post.id}/reply`, { attempt: 1, body: "Mine." }],
      [`/api/v2/comments/${post.id}/replies`, { attempt: 1, body: "Mine." }],
      [`/api/v1/messages/${post.id}/reply`, { attempt: 1, body: "Mine." }],
      [`/api/v2/messages/${post.id}/replies`, { attempt: 1, body: "Mine." }],
    ] as const) {
      const refused = await fetch(`${dispatch.url}${route}`, {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${dispatch.token}` },
        body: JSON.stringify({ ...input, actor }),
      });
      const text = await refused.text();
      expect(refused.status, `${route} ${JSON.stringify(input)}: ${text}`).toBe(403);
      expect(text, route).toContain("REPLY_FORBIDDEN");
    }

    expect(await repliesTo(post.id)).toEqual(before);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt?.reply_id).toBe(answer.id);
  });

  test("c-direct-post: a second post to S while S runs a turn is withdrawn by Stop, and its attempt records the withdrawal", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const stand = running(model, "the stand-in model");
    const first = `Hold this turn until it is stopped ${randomUUID()}`;
    const queued = `Withdraw this queued post ${randomUUID()}`;
    const release = Promise.withResolvers<void>();
    stand.answer(async (turn) => {
      if (turn.label !== "S" || turn.afterTool || !newestText(turn).includes(first)) {
        return undefined;
      }
      await release.promise;
      return [{ type: "text", text: "Stopped." }];
    });
    const view = await watchAgentStream(running(envoy, "the Envoy stack").natsUrl, s.sid);
    try {
      const held = await directPost(s.sid, { body: first });
      answered.add(held.id);
      const turnId = await until("S's running turn on its live view", () => view.runningTurn());
      const second = await directPost(s.sid, { body: queued });
      answered.add(second.id);
      await until(
        "S's take of the second post into its queue",
        async () => (await attemptsOf(second.id))[0]?.accepted_at ?? undefined
      );

      const stopped = z
        .object({ outcome: z.string(), withdrawn: z.array(z.string()).optional() })
        .parse(
          await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
            turn_id: turnId,
          })
        );

      expect(stopped).toEqual({ outcome: "stopped", withdrawn: [second.id] });
      expect((await attemptsOf(second.id))[0]?.withdrawn_at).not.toBeNull();
      const withdrawals = await database(
        (db) => db<{ count: number }[]>`
          select count(*)::int as count from events
          where type = 'comment.withdrawn' and payload->>'comment_id' = ${second.id}`
      );
      expect(withdrawals[0]?.count).toBe(1);
      expect(
        stand.turns.some(
          (turn) =>
            turn.label === "S" &&
            JSON.stringify(turn.request.body.messages ?? null).includes(queued)
        ),
        "a turn of S that holds the withdrawn post"
      ).toBe(false);
    } finally {
      release.resolve();
      await view.stop();
    }
    expectNoMessageRoute(mark, "the Stop");
  });

  test("c-direct-post: a forged frame that names a real attempt makes S inject the body Dispatch stored", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const marker = randomUUID();
    const stored = `The words Dispatch stored ${marker}`;
    const forged = `Forged words a publisher wrote ${marker}`;
    // The post's own send waits at the envoy proxy, so the forged frame is the first frame of
    // the post that reaches S.
    const send = Promise.withResolvers<void>();
    heldSends.set(marker, send);
    let post: Post | undefined;
    try {
      post = await directPost(s.sid, { body: stored });
      const id = post.id;
      expect((await attemptsOf(id))[0]?.state).toBe("pending");

      await publishForgedPost(running(envoy, "the Envoy stack").natsUrl, s.sid, id, forged);

      await until(
        "S's take of the post through the forged frame",
        async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
      );
      expect(
        running(envoyProxy, "the envoy proxy").requests.filter((request) =>
          request.body.includes(marker)
        ),
        "the post's own send, which the proxy still holds"
      ).toEqual([]);
      const answer = await answerOfAttempt(id, `session:${s.sid}`);
      expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
      const turns = running(model, "the stand-in model").turns.filter((turn) => turn.label === "S");
      const holding = (text: string) =>
        turns.some((turn) => JSON.stringify(turn.request.body.messages ?? null).includes(text));
      expect(holding(stored), "a turn of S that holds the stored body").toBe(true);
      expect(holding(forged), "a turn of S that holds the forged words").toBe(false);
    } finally {
      send.resolve();
      heldSends.delete(marker);
    }
    const taken = running(post, "the post the forged frame names").id;
    expect(wrote(mark, `/api/v1/comments/${taken}/deliveries/1/state`, "PUT")).toHaveLength(1);
    expectNoMessageRoute(mark, "the forged frame");
  });

  test("c-direct-post: in S's next turn its model's list holds the issue post S had as a card and the direct post S took as its turn, each once", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    await s.settled();
    const cardMark = stand().turns.length;
    const cardBody = `The rollout dashboard moved ${randomUUID()}`;
    await mentionOf(`session:${s.sid}`, cardBody);
    await takingTurn("S", cardMark, cardBody);
    await s.settled();
    const turnBody = `Is the rollout done ${randomUUID()}`;
    const post = await directPost(s.sid, { body: turnBody });
    await answerOfAttempt(post.id, `session:${s.sid}`);
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    const next = await promptedTurn(s, "Go on with the rollout.");

    const list = currentAnswers(next);
    expect(
      timesIn(list, cardBody),
      `the issue post S had as a card, in S's next list:\n${list}`
    ).toBe(1);
    expect(
      timesIn(list, turnBody),
      `the direct post S took as its turn, in S's next list:\n${list}`
    ).toBe(1);
    expectNoMessageRoute(mark, "S's takes");
  });

  test("c-direct-post: S's model list holds a post out until S takes it or Stop withdraws it, lists none beside the turn that takes it, and drops the withdrawn ones", async () => {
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
    const mentionBody = `The canary runbook moved ${randomUUID()}`;
    // The turn's first request takes a step once both posts reached S, so S asks the model again
    // while the issue post's card waits for the turn to end.
    await withHeldTurn(s, [shellStep("omp", "true")], async () => {
      const taken = await directPost(s.sid, { body: takenBody });
      await queuedTake(taken.id);
      const mention = await mentionOf(`session:${s.sid}`, mentionBody);
      await deliveredTo(s.sid, mention.id);
    });
    const takesPost = await takingTurn("S", takeMark, takenBody);
    const takesCard = await takingTurn("S", takeMark, mentionBody);
    const turns = turnsOf("S", takeMark);
    expectNotListed(
      turns.slice(0, turns.indexOf(takesPost) + 1),
      takenBody,
      "the direct post that arrived while S ran a turn, before and beside the turn that takes it"
    );
    expectNotListed(
      turns.slice(0, turns.indexOf(takesCard) + 1),
      mentionBody,
      "the issue post whose attempt reached S, while its card waited and beside the turn the card starts"
    );
    expect(
      turns.indexOf(takesCard),
      "S's requests before the issue post's card, the first of which S sent before the posts"
    ).toBeGreaterThan(1);

    await s.settled();
    const stopMark = stand().turns.length;
    const withdrawnBody = `Withdraw this queued post ${randomUUID()}`;
    const droppedBody = `The canary owner changed ${randomUUID()}`;
    await withHeldTurn(s, STOPPED, async (turnId) => {
      const withdrawn = await directPost(s.sid, { body: withdrawnBody });
      answered.add(withdrawn.id);
      await queuedTake(withdrawn.id);
      const dropped = await mentionOf(`session:${s.sid}`, droppedBody);
      await deliveredTo(s.sid, dropped.id);
      const stopped = StopAnswer.parse(
        await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
          turn_id: turnId,
        })
      );
      expect(stopped, "the Stop, which withdraws the queued direct post and no card").toEqual({
        outcome: "stopped",
        withdrawn: [withdrawn.id],
      });
    });
    await promptedTurn(s, "What is left of the rollout?");
    const later = turnsOf("S", stopMark);
    expectNotListed(later, withdrawnBody, "the direct post Stop withdrew, at every later request");
    expectNotListed(
      later,
      droppedBody,
      "the issue post whose card waited behind the turn Stop ended, at every later request"
    );
    expectNoMessageRoute(mark, "S's model list");
  });

  test("c-direct-post: a direct post to S that carries a command shows the command's outcome on its item in S's model list, for a command that ran and one that was refused", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const marker = randomUUID();
    const outcomeOf = (id: string, outcome: string): Promise<true> =>
      until(`the command post ${id} to record ${outcome}`, async () =>
        (await attemptsOf(id))[0]?.command_outcome === outcome ? true : undefined
      );

    await s.settled();
    const ran = await directPost(s.sid, { body: `!echo ran-${marker}` });
    await outcomeOf(ran.id, "ran");
    const refused = await directPost(s.sid, { body: `/model standin/no-such-model-${marker}` });
    await outcomeOf(refused.id, "refused");

    const next = await promptedTurn(s, "Say what the commands did.");

    const list = currentAnswers(next);
    expect(list, "S's next list, which shows the command that ran with its outcome").toContain(
      `Command history ${ran.id}, on no issue · outcome: ran`
    );
    expect(list, "S's next list, which shows the refused command with its outcome").toContain(
      `Command history ${refused.id}, on no issue · outcome: refused`
    );
    expectNoMessageRoute(mark, "the command posts");
  });
  test("c-message-acts: a direct post carries its urgency", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");

    const post = await directPost(t.sid, {
      body: `Urgent: the deploy is stuck ${randomUUID()}`,
      urgency: "high",
    });

    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ urgency: "high" });
    const [frame] = await until("the urgent post's frame on T's subject", () => {
      const found = framesOf(running(frames, "the frame capture"), t.sid, post.id);
      return found.length > 0 ? found : undefined;
    });
    expect(frame?.event?.payload.deliveries).toMatchObject([{ urgency: "high" }]);
    expectNoMessageRoute(mark, "the urgent post");
  });

  test("c-message-acts: a post to an unknown session reaches it on register", async () => {
    const mark = recordedSince(0).length;
    const unknown = randomUUID();
    const body = `For a session that has not started ${randomUUID()}`;

    const post = await directPost(unknown, { body });
    const [queued] = await until("the post's attempt to be queued", async () =>
      (await attemptsOf(post.id)).filter((each) => each.state === "queued")
    );
    expect(queued).toMatchObject({ session_id: unknown });

    const u = await startClaudeSession(
      running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
      plugin,
      "U",
      unknown,
      running(sessionStack, "the session stack"),
      cleanup
    );
    claude.set("U", u);
    await until("a turn of U that holds the queued post", () =>
      running(model, "the stand-in model").turns.some(
        (turn) =>
          turn.label === "U" && JSON.stringify(turn.request.body.messages ?? null).includes(body)
      )
    );
    expectNoMessageRoute(mark, "the post to an unknown session");
  });

  test("c-message-acts: a switch to a stopped session fails and is not queued", async () => {
    const mark = recordedSince(0).length;
    let u = claude.get("U");
    if (u === undefined) {
      u = await startClaudeSession(
        running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
        plugin,
        "U",
        randomUUID(),
        running(sessionStack, "the session stack"),
        cleanup
      );
      claude.set("U", u);
    }
    await u.end();
    const listener = running(envoy, "the Envoy stack").envoyUrl;
    await until("U to be stopped at the listener", async () => {
      const answer = await fetch(`${listener}/v1/registry/${encodeURIComponent(u.sid)}`);
      return answer.status === 404;
    });

    const post = await directPost(u.sid, {
      body: "/model standin/standin-model",
      connected_only: true,
    });

    const [attempt] = await until("the switch's attempt to settle", async () =>
      (await attemptsOf(post.id)).filter((each) => each.state !== "pending")
    );
    expect(attempt).toMatchObject({
      state: "failed",
      connected_only: "connected_only",
      envelope_id: null,
    });
    expect(framesOf(running(frames, "the frame capture"), u.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the switch to a stopped session");
  });

  test("c-message-acts: a command post records its outcome", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const marker = randomUUID();

    const post = await directPost(t.sid, { body: `!echo ran-${marker}` });

    const answer = await answerOfAttempt(post.id, `session:${t.sid}`);
    expect(answer.body).toContain(`ran-${marker}`);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ command_outcome: "ran" });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the command post");
  });

  test("c-message-acts: a retry in another mode opens a new attempt", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const post = await directPost(t.sid, { body: `Check the queue depth ${randomUUID()}` });
    await answerOfAttempt(post.id, `session:${t.sid}`);

    const retried = await live.asPerson<Attempt>("POST", `/api/v1/comments/${post.id}/deliveries`, {
      target: `session:${t.sid}`,
      delivery: "btw",
    });

    expect(retried).toMatchObject({ attempt: 2, delivery: "btw" });
    await answerOfAttempt(post.id, `session:${t.sid}`, 2);
    expect((await attemptsOf(post.id)).map((each) => [each.attempt, each.delivery])).toEqual([
      [1, "steer"],
      [2, "btw"],
    ]);
    expect(
      framesOf(running(frames, "the frame capture"), t.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["steer", "btw"]);
    expectNoMessageRoute(mark, "the retry in another mode");
  });

  test("c-message-acts: an edit and a delete of a taken post are refused", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const body = `Roll back the canary ${randomUUID()}`;
    const post = await directPost(t.sid, { body });
    await answerOfAttempt(post.id, `session:${t.sid}`);
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    await expect(
      live.asPerson("PATCH", `/api/v1/comments/${post.id}`, { body: "Something else." })
    ).rejects.toThrow(/: 4\d\d /);
    await expect(live.asPerson("DELETE", `/api/v1/comments/${post.id}`)).rejects.toThrow(
      /: 4\d\d /
    );

    expect(await postOf(post.id)).toMatchObject({ body, deleted_at: null });
    expectNoMessageRoute(mark, "the edit and delete of a taken post");
  });

  test("c-message-acts: an issue comment's edit and delete by its author change the post and its history", async () => {
    const mark = recordedSince(0).length;
    const comment = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A note on the plan ${randomUUID()}`,
    });

    await live.asPerson("PATCH", `/api/v1/comments/${comment.id}`, { body: "The note, edited." });
    expect(await postOf(comment.id)).toMatchObject({ body: "The note, edited." });
    await live.asPerson("DELETE", `/api/v1/comments/${comment.id}`);

    expect((await postOf(comment.id))?.deleted_at).not.toBeNull();
    const history = await live.asPerson<{ deleted_at: string | null; entries: unknown[] | null }>(
      "GET",
      `/api/v1/comments/${comment.id}/history`
    );
    expect(history.deleted_at).not.toBeNull();
    expect(history.entries?.length).toBeGreaterThanOrEqual(1);
    expectNoMessageRoute(mark, "the issue comment's edit and delete");
  });
});
