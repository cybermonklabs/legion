import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { framesOf } from "../../../test/release-one-stack";
import {
  ASK_OPTIONS,
  ASK_QUESTION,
  answerOf,
  createStackHarness,
  DEFINED_WORD,
  DESK,
  type Post,
  PROJECT,
  running,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("mentions");
describe.skipIf(!stackEnabled)("release 1 mentions on a local stack", () => {
  const {
    answerOfAttempt,
    attemptsOf,
    database,
    directPost,
    directPosts,
    expectNoMessageRoute,
    live,
    personsToken,
    postOf,
    posted,
    recordedSince,
    repliesTo,
    session,
    wrote,
  } = harness;
  let { frames, issue, role } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, issue, role } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  test("c-agent-mention: A's btw mention reaches B once and B's answer is the attempt's reply", async () => {
    const mark = recordedSince(0).length;
    const body = `question ${randomUUID()}`;
    const b = session("B");

    const id = posted(
      await live.runAs(session("A").sid, "comment", [
        "--issue",
        issue,
        "--mention",
        `session:${b.sid}`,
        "--delivery",
        "btw",
        "--body",
        body,
      ])
    );

    const answer = await answerOfAttempt(id, `session:${b.sid}`);
    expect(answer.author).toMatchObject({ kind: "session", id: b.sid });
    const [attempt] = (await attemptsOf(id)).filter((each) => each.target === `session:${b.sid}`);
    expect(attempt).toMatchObject({ attempt: 1, delivery: "btw", session_id: b.sid });
    expect(
      framesOf(running(frames, "the frame capture"), b.sid, id).map((frame) => frame.delivery?.mode)
    ).toEqual(["btw"]);
    expect(wrote(mark, `/api/v1/comments/${id}/reply`)).toHaveLength(1);
    expectNoMessageRoute(mark, "A's btw mention");
  });

  test("c-agent-mention: a role mention in aside reaches the role's holder C as an aside", async () => {
    const mark = recordedSince(0).length;
    const c = session("C");

    const id = posted(
      await live.runAs(session("A").sid, "comment", [
        "--issue",
        issue,
        "--mention-role",
        role,
        "--delivery",
        "aside",
        "--body",
        `For the reviewer ${randomUUID()}`,
      ])
    );

    const [attempt] = await until("the role mention's attempt to reach C", async () =>
      (await attemptsOf(id)).filter((each) => each.session_id === c.sid && each.state === "sent")
    );
    expect(attempt).toMatchObject({ target: `role:${role}`, delivery: "aside" });
    await until("the aside's frame on C's subject", () =>
      framesOf(running(frames, "the frame capture"), c.sid, id).some(
        (frame) => frame.delivery?.mode === "aside"
      )
    );
    expectNoMessageRoute(mark, "the role mention");
  });

  test("c-agent-mention: a person's unmentioned comment reaches the claimant B once and records no attempt", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");

    const id = posted(
      await live.runAs(
        DESK,
        "comment",
        ["--issue", issue, "--body", `For whoever works it ${randomUUID()}`],
        await personsToken()
      )
    );

    const copies = await until("the claimant's copy on B's subject", () => {
      const found = framesOf(running(frames, "the frame capture"), b.sid, id);
      return found.length > 0 ? found : undefined;
    });
    expect(copies.map((frame) => [frame.event?.type, frame.delivery])).toEqual([
      ["comment.created", undefined],
    ]);
    const intents = await database(
      (db) => db<{ count: number }[]>`
        select count(*)::int as count from delivery_intents where post_id = ${id}`
    );
    expect(await attemptsOf(id)).toEqual([]);
    expect(intents[0]?.count).toBe(0);
    expectNoMessageRoute(mark, "the unmentioned comment");
  });

  test("c-agent-mention: a person's direct post to B is answered by B and read back whole", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const body = `direct ${randomUUID()}`;

    const id = posted(
      await live.runAs(DESK, "comment", ["--session", b.sid, "--body", body], await personsToken())
    );

    const answer = await answerOfAttempt(id, `session:${b.sid}`);
    expect(answer).toMatchObject({
      body: answerOf("B"),
      author: { kind: "session", id: b.sid },
      direct_session_id: b.sid,
    });
    expect(await postOf(id)).toMatchObject({
      body,
      issue_key: null,
      artifact_id: null,
      direct_session_id: b.sid,
    });
    const shown = await live.asPerson<{ items?: { id: string }[] }>(
      "GET",
      `/api/v1/issues/${issue}/comments`
    );
    expect((shown.items ?? []).map((comment) => comment.id)).not.toContain(id);
    expect(wrote(mark, `/api/v1/agents/${b.sid}/comments`)).toHaveLength(1);
    expect(wrote(mark, `/api/v1/comments/${id}/direct-replies`)).toHaveLength(1);

    const read = await live.runAs(b.sid, "read", ["--comment", id]);
    expect(read.code, read.stdout + read.stderr).toBe(0);
    expect(read.stdout).toContain(`Body: ${body}`);
    expect(read.stdout).toContain(`Body: ${answerOf("B")}`);
    expectNoMessageRoute(mark, "the direct post to B");
  });

  test("c-agent-mention: a direct post without the person scope is refused 403 and stores nothing", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const before = await directPosts(b.sid);

    const run = await live.runAs(session("A").sid, "comment", [
      "--session",
      b.sid,
      "--body",
      "Hello.",
    ]);

    expect(run.code).toBe(1);
    expect(run.stdout).toContain("OAUTH_SCOPE_REQUIRED");
    expect(wrote(mark, `/api/v1/agents/${b.sid}/comments`)).toEqual([]);
    expect(await directPosts(b.sid)).toEqual(before);
    expectNoMessageRoute(mark, "the direct post without the person scope");
  });

  test("c-agent-mention: a direct post that mentions C or a role is refused 400 and reaches no one", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const c = session("C");
    const before = await directPosts(b.sid);
    const marker = randomUUID();

    for (const mention of [
      ["--mention", `session:${c.sid}`],
      ["--mention-role", role],
    ]) {
      const run = await live.runAs(
        DESK,
        "comment",
        ["--session", b.sid, "--body", `Ask them too ${marker}`, ...mention],
        await personsToken()
      );
      expect(run.code, mention.join(" ")).toBe(1);
      expect(run.stdout, mention.join(" ")).toContain("MENTION_INPUT");
    }

    expect(await directPosts(b.sid)).toEqual(before);
    expect(
      running(frames, "the frame capture").frames.filter((frame) =>
        String(frame.event?.payload.body ?? "").includes(marker)
      )
    ).toEqual([]);
    expectNoMessageRoute(mark, "the direct posts with a mention");
  });

  test("c-agent-mention: C's reply to B's direct post is refused 403 REPLY_FORBIDDEN and stores nothing", async () => {
    const b = session("B");
    const root = posted(
      await live.runAs(
        DESK,
        "comment",
        ["--session", b.sid, "--body", `Can you look at the dashboard ${randomUUID()}`],
        await personsToken()
      )
    );
    await answerOfAttempt(root, `session:${b.sid}`);
    const before = await repliesTo(root);
    const mark = recordedSince(0).length;

    const run = await live.runAs(session("C").sid, "comment", [
      "--reply-to",
      root,
      "--body",
      "Me too.",
    ]);

    expect(run.code).toBe(1);
    expect(run.stdout).toContain("REPLY_FORBIDDEN");
    expect(await repliesTo(root)).toEqual(before);
    expectNoMessageRoute(mark, "C's reply");
  });

  test("c-agent-mention: the close reason of dispatch issue-update is a comment of the issue", async () => {
    const closing = (await live.createIssue(PROJECT, "Close with a reason")).key;
    const reason = `Shipped in the release ${randomUUID()}`;
    const mark = recordedSince(0).length;

    const run = await live.runAs(session("A").sid, "issue-update", [
      "--issue",
      closing,
      "--status",
      "done",
      "--reason",
      reason,
    ]);

    expect(run.code, run.stdout + run.stderr).toBe(0);
    const comments = await database(
      (db) => db<{ id: string }[]>`
        select id::text from comments where issue_key = ${closing} and body = ${reason}`
    );
    expect(comments).toHaveLength(1);
    expect(wrote(mark, `/api/v1/issues/${closing}/comments`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the close reason");
  });
  test("c-one-frame-family: each kind of targeted delivery reaches its session as a comment frame and is answered at its route", async () => {
    const mark = recordedSince(0).length;
    const capture = running(frames, "the frame capture");
    const framesBefore = capture.frames.length;
    const t = session("T");
    const c = session("C");

    const mention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A mention for T ${randomUUID()}`,
      mentions: [{ target: `session:${t.sid}` }],
      delivery: "btw",
    });
    const roleMention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A mention for the reviewer ${randomUUID()}`,
      mentions: [{ target: `role:${role}` }],
      delivery: "btw",
    });
    const post = await directPost(t.sid, {
      body: `A side question for T ${randomUUID()}`,
      delivery: "btw",
    });
    const broadcast = await live.asPerson<{
      recipients: { session_id: string; message: { id: string } }[] | null;
    }>("POST", "/api/v1/broadcasts", {
      body: `A broadcast for T ${randomUUID()}`,
      delivery: "btw",
      session_ids: [t.sid],
    });
    const copy = running(
      broadcast.recipients?.find((recipient) => recipient.session_id === t.sid)?.message.id,
      "the broadcast's copy to T"
    );

    for (const [id, sid, target, route] of [
      [mention.id, t.sid, `session:${t.sid}`, `/api/v1/comments/${mention.id}/reply`],
      [roleMention.id, c.sid, `role:${role}`, `/api/v1/comments/${roleMention.id}/reply`],
      [post.id, t.sid, `session:${t.sid}`, `/api/v1/comments/${post.id}/direct-replies`],
      [copy, t.sid, `session:${t.sid}`, `/api/v1/comments/${copy}/direct-replies`],
    ] as const) {
      const answer = await answerOfAttempt(id, target);
      expect(answer.author, id).toMatchObject({ kind: "session", id: sid });
      expect(wrote(mark, route), route).toHaveLength(1);
      expect(
        framesOf(capture, sid, id).map((frame) => frame.event?.type),
        `the frames of ${id} on ${sid}'s subject`
      ).toEqual(["comment.created"]);
    }
    expect(
      capture.frames
        .slice(framesBefore)
        .filter((frame) => frame.event !== undefined && !frame.event.type.startsWith("comment."))
        .map((frame) => [frame.subject, frame.event?.type])
    ).toEqual([]);
    expectNoMessageRoute(mark, "the targeted deliveries");
  });

  test("c-one-frame-family: an Ask Rewrite side question and a Define side question reach the asking session as comment frames and are answered at direct-replies", async () => {
    const mark = recordedSince(0).length;
    const capture = running(frames, "the frame capture");
    const t = session("T");
    const sideQuestions = async (): Promise<string[]> =>
      (
        await database(
          (db) => db<{ id: string }[]>`
            select id::text from comments
            where direct_session_id = ${t.sid} and author->>'kind' = 'system'`
        )
      ).map(({ id }) => id);
    const Created = z.object({ id: z.string() });
    const ask = Created.parse(
      await live.asMachine("POST", `/api/v1/issues/${issue}/asks`, {
        question: ASK_QUESTION,
        options: ASK_OPTIONS,
        actor: { kind: "session", id: t.sid },
      })
    );
    const before = new Set(await sideQuestions());

    await live.asPerson("POST", `/api/v1/asks/${ask.id}/rewrites`, {});

    const question = await until("the Rewrite's side question to T", async () =>
      (await sideQuestions()).find((id) => !before.has(id))
    );
    const answer = await answerOfAttempt(question, `session:${t.sid}`);
    expect(answer.author).toMatchObject({ kind: "session", id: t.sid });
    expect(framesOf(capture, t.sid, question).map((frame) => frame.event?.type)).toEqual([
      "comment.created",
    ]);
    expect(wrote(mark, `/api/v1/comments/${question}/direct-replies`)).toHaveLength(1);

    const definition = Created.parse(
      await live.asPerson("POST", "/api/v1/definitions", { ask_id: ask.id, words: [DEFINED_WORD] })
    );

    await until("T's answer to the Define side question at direct-replies", () =>
      wrote(mark, `/api/v1/comments/${definition.id}/direct-replies`).length > 0 ? true : undefined
    );
    expect(
      framesOf(capture, t.sid, definition.id).map((frame) => [
        frame.event?.type,
        frame.delivery?.comment_id,
      ])
    ).toEqual([["comment.created", definition.id]]);
    const left = await database(
      (db) => db<{ comments: number; events: number }[]>`
        select
          (select count(*)::int from comments where id::text = ${definition.id}) as comments,
          (select count(*)::int from events
           where payload->>'id' = ${definition.id} or payload->>'comment_id' = ${definition.id})
            as events`
    );
    expect(left[0], "the rows the Define side question and its answer left").toEqual({
      comments: 0,
      events: 0,
    });
    const Read = z.object({ agent: z.object({ state: z.string() }) });
    await until("the answer kept with the definition", async () =>
      Read.parse(await live.asPerson("GET", `/api/v1/definitions/${definition.id}`)).agent.state ===
      "answered"
        ? true
        : undefined
    );
    expectNoMessageRoute(mark, "the Rewrite and Define side questions");
  });
});
