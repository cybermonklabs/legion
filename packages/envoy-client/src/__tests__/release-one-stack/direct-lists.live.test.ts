import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import {
  currentAnswers,
  newInputText,
  readsOutsideLists,
  shellStep,
  timesIn,
} from "../../../test/release-one-stack";
import { createStackHarness, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-lists");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    live,
    attemptsOf,
    deliveredTo,
    directPost,
    expectNoMessageRoute,
    mentionOf,
    promptedTurn,
    recordedSince,
    row,
    session,
    stand,
    turnsOf,
  } = harness;

  beforeAll(() => harness.start(), 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    "c-direct-post: in S's next turn its model's list holds the issue post S had as a card and the direct post S took as its turn, each once",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      await s.settled();
      const cardMark = stand().turns.length;
      const cardBody = `The rollout dashboard moved ${randomUUID()}`;
      const card = await mentionOf(`session:${s.sid}`, cardBody);
      await deliveredTo(s.sid, card.id);
      await s.settled();
      const turnBody = `Is the rollout done ${randomUUID()}`;
      const post = await directPost(s.sid, { body: turnBody });
      await answerOfAttempt(post.id, `session:${s.sid}`);
      await expectTaken(post.id, "S");
      // An Oh My Pi session in RPC mode shows a card that comes before its startup ends with no turn
      // of its own (pi-envoy `CardWake.deliveryFor`), so a later request reads it: its wake
      // notice's, or the turn of the next input.
      await until("a request of S that reads the issue post's card", () =>
        turnsOf("S", cardMark).find((turn) => readsOutsideLists(turn, cardBody))
      );
      await s.settled();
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
    }
  );

  row(
    "c-direct-post: a direct post to S that carries a command shows the command's outcome on its item in S's model list, for a command that ran and one that was refused",
    async () => {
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

      // The command that ran leaves S a report for its next turn, tagged with the post
      // (`runShellCommandTurn`, pi-envoy extensions/envoy.ts), so the request that brings the report
      // takes the post and holds it out of its own list, as a post is not listed beside the turn
      // that takes it. The stand-in keeps S in that turn for one more request, whose list shows the
      // post with its outcome.
      const asked = "Say what the commands did.";
      stand().answer((turn) =>
        turn.label === "S" && !turn.afterTool && newInputText(turn).includes(asked)
          ? [shellStep("omp", "true")]
          : undefined
      );
      const reports = await promptedTurn(s, asked);
      const after = await until(
        "S's request after the one that brings the command's report",
        () => {
          const sent = turnsOf("S", 0);
          return sent[sent.indexOf(reports) + 1];
        }
      );

      const served = (
        await live.asPerson<{ items?: { id: string }[] | null }>(
          "GET",
          `/api/v1/agents/${encodeURIComponent(s.sid)}/answers?command_outcomes=true&targeted_comments=true`
        )
      ).items?.filter((item) => item.id === ran.id || item.id === refused.id);
      const read = `the answers route's items of the two posts: ${JSON.stringify(served)}\nthe list of the request that brings the report:\n${currentAnswers(reports)}\nits new input:\n${newInputText(reports)}\nthe list of the request after it:\n${currentAnswers(after)}`;
      expect(
        newInputText(reports),
        `the request that brings the command's report; ${read}`
      ).toContain(`ran-${marker}`);
      expect(
        currentAnswers(reports),
        `the list of the request that brings the report, which holds the post out; ${read}`
      ).not.toContain(`Command history ${ran.id}`);
      expect(
        currentAnswers(after),
        `the list of the request after it, which shows the command that ran with its outcome; ${read}`
      ).toContain(`Command history ${ran.id}, on no issue · outcome: ran`);
      expect(
        currentAnswers(after),
        `the list of the request after it, which shows the refused command with its outcome; ${read}`
      ).toContain(`Command history ${refused.id}, on no issue · outcome: refused`);
      expectNoMessageRoute(mark, "the command posts");
    }
  );
});
