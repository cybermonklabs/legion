import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { framesOf } from "../../../test/release-one-stack";
import {
  answerOf,
  createStackHarness,
  DESK,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("mentions-reviewer");
describe.skipIf(!stackEnabled)("release 1 mentions on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    asPersonThroughProxy,
    attemptsOf,
    directPost,
    directPosts,
    expectNoMessageRoute,
    live,
    personsToken,
    postOf,
    posted,
    recordedSince,
    repliesTo,
    row,
    session,
    wrote,
  } = harness;
  let { frames, issue, role } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, issue, role } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    "c-agent-mention: a role mention in aside reaches the role's holder C as an aside",
    async () => {
      const mark = recordedSince(0).length;
      const c = session("C");

      const id = posted(
        await live.runAs(session("B").sid, "comment", [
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

      const attempt = await until("the role mention's attempt to reach C", async () =>
        (await attemptsOf(id)).find((each) => each.session_id === c.sid && each.state === "sent")
      );
      expect(attempt).toMatchObject({ target: `role:${role}`, delivery: "aside" });
      await until("the aside's frame on C's subject", () =>
        framesOf(running(frames, "the frame capture"), c.sid, id).some(
          (frame) => frame.delivery?.mode === "aside"
        )
      );
      expectNoMessageRoute(mark, "the role mention");
    }
  );

  row(
    "c-agent-mention: a direct post that mentions C or a role is refused 400 and reaches no one",
    async () => {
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
    }
  );

  // The person's direct posts below are the person's own, signed in: Dispatch records a post that
  // an agent's token writes for the person with that token's act, and B shows such a post as a
  // card and never takes it as its turn (409 ACCEPT_WRITTEN_BY_AGENT, `takeCommentDeliveryOf`,
  // internal/dispatch/api/direct_post_take.go).
  row(
    "c-agent-mention: a person's direct post to B is answered by B and read back whole",
    async () => {
      const mark = recordedSince(0).length;
      const b = session("B");
      const body = `direct ${randomUUID()}`;

      const { id } = await asPersonThroughProxy<Post>(
        "POST",
        `/api/v1/agents/${encodeURIComponent(b.sid)}/comments`,
        { body, delivery: "steer" }
      );

      const answer = await answerOfAttempt(id, `session:${b.sid}`);
      await expectTaken(id, "B");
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
    }
  );

  row(
    "c-agent-mention: C's reply to B's direct post is refused 403 REPLY_FORBIDDEN and stores nothing",
    async () => {
      const b = session("B");
      const { id: root } = await directPost(b.sid, {
        body: `Can you look at the dashboard ${randomUUID()}`,
      });
      await answerOfAttempt(root, `session:${b.sid}`);
      await expectTaken(root, "B");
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
    }
  );
});
