import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { framesOf } from "../../../test/release-one-stack";
import { createStackHarness, type Post, PROJECT, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("mentions");
describe.skipIf(!stackEnabled)("release 1 mentions on a local stack", () => {
  const {
    answerOfAttempt,
    asPersonThroughProxy,
    attemptsOf,
    database,
    directPosts,
    expectNoMessageRoute,
    live,
    posted,
    recordedSince,
    row,
    session,
    wrote,
  } = harness;
  let { frames, issue } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, issue } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    "c-agent-mention: A's btw mention reaches B once and B's answer is the attempt's reply",
    async () => {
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
        framesOf(running(frames, "the frame capture"), b.sid, id).map(
          (frame) => frame.delivery?.mode
        )
      ).toEqual(["btw"]);
      expect(wrote(mark, `/api/v1/comments/${id}/reply`)).toHaveLength(1);
      expectNoMessageRoute(mark, "A's btw mention");
    }
  );

  row(
    "c-agent-mention: a person's unmentioned comment reaches the claimant B once and records no attempt",
    async () => {
      const mark = recordedSince(0).length;
      const b = session("B");

      // The person writes it signed in. The `dispatch` command names its session as the writer, and
      // Dispatch records that session, whose comment reaches no claimant (`takesClaimantRoute`,
      // internal/dispatch/outbox/recipients.go).
      const { id } = await asPersonThroughProxy<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `For whoever works it ${randomUUID()}`,
      });

      const copies = await until("the claimant's copy on B's subject", () => {
        const found = framesOf(running(frames, "the frame capture"), b.sid, id);
        return found.length > 0 ? found : undefined;
      }).catch(async (error: unknown) => {
        const published = await database(
          (db) => db`
            select e.notify, e.actor, e.published_destinations, e.refused_destinations,
                   i.claimed_by
            from events e join issues i on i.key = e.issue_key
            where e.type = 'comment.created' and e.payload->>'id' = ${id}`
        );
        throw new Error(
          `${error instanceof Error ? error.message : String(error)}\nthe comment's event and the issue's claim: ${JSON.stringify(published)}`,
          { cause: error }
        );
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
    }
  );

  row(
    "c-agent-mention: a direct post without the person scope is refused 403 and stores nothing",
    async () => {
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
    }
  );

  row(
    "c-agent-mention: the close reason of dispatch issue-update is a comment of the issue",
    async () => {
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
    }
  );
});
