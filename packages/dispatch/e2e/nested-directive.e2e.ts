/** @stack real its claim is a wall-clock time, so it runs one row at a time in chromium-alone and
 *  in no other */
import { createComment, createIssue, createProject } from "./api";
import { directiveOpenersThenClosers, directiveOpenersThenLongLine } from "./heavy-bodies";
import { expectSettled } from "./heavy-bodies-page";
import { issueLandingWithout } from "./landing";
import { expectUnderTheBound, type Measured, measureDraw, record } from "./main-thread-hold";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-nested-directive-agent", kind: "session" as const },
  as: "agent" as const,
};

/** The two bodies that froze a reader's tab for about a minute and 15 s (INFRA-581). They are
 *  spelled in `heavy-bodies.ts` with the rest of this suite's heavy bodies, where the digest
 *  table holds them to the bytes Go writes through the API (`heavy-bodies.ts:7-14`). */
const inputs = [
  {
    name: "2,000 nested unclosed openers then a 21,000-character line",
    body: directiveOpenersThenLongLine,
  },
  {
    name: "1,000 nested openers then 1,000 closing lines",
    body: directiveOpenersThenClosers,
  },
];

/**
 * Opens the issue's Conversation tab as alice and measures what the page's own work holds the
 * main thread for while the comment card draws, which is the longest gap between two ticks of
 * the page's own heartbeat on a machine these rows have to themselves. This spec runs in
 * `chromium-alone`, which is out of the default selection, so a command names that project:
 * `bun run e2e -- --project=chromium-alone e2e/nested-directive.e2e.ts --workers=1`. The command
 * names that count itself rather than taking the configuration's default, and
 * `main-thread-hold.ts` fails a measuring row in a run of more than one worker, which is what
 * holds the reading to a machine nothing else of this suite is running on. The thread is left
 * as a reader finds it, collapsed, so what the card draws is its two-line preview of the body
 * (`ThreadCard`); the body is parsed whole for that preview, which is where the freeze was. The
 * record starts again when the page first asks for the issue's comments, before that request
 * goes out: the bundle has been evaluated and the tab drawn by then, and the card cannot draw
 * before the answer. The measurement ends where the card has drawn a `:::a` line and owes no
 * formatting: nothing on it is still pending, and the parser refused nothing.
 *
 * What the rows answer with is the parse's own cost: on an issue pod of two cores the hold is
 * 61 and 79 ms with the parse in the worker, and 312 to 444 ms over three runs with the
 * worker's threshold raised past these bodies, so that the page parses them itself - against
 * the 1,000 ms bound, and against the minute and a quarter the tab was held for before the
 * parser was fixed.
 */
async function holdUntilTheCommentDraws(browser: Browser, issueKey: string): Promise<Measured> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The landing carries the comment, so the row answers it null and the page reads it on the
    // comments route, where the record starts (`issueLandingWithout`, `e2e/landing.ts`).
    await issueLandingWithout(page, "comments");
    const card = page.locator('[data-turn^="comment:"]');
    return await measureDraw(page, {
      drawn: async () => {
        await expect(card.getByText(":::a").first()).toBeVisible();
        await expectSettled(card);
      },
      open: async () => {
        await page.goto(`/issues/${issueKey}/conversation`);
        await expect(card).toHaveCount(1);
      },
      reset: new RegExp(`/api/v1/issues/${issueKey}/comments(\\?.*)?$`),
    });
  } finally {
    await alice.close();
  }
}

for (const input of inputs) {
  test(`Conversation draws a comment of ${input.name} without holding the main thread for a second`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Nested directives" });
    await createComment(issue.key, { body: input.body }, agent);

    const measured = await holdUntilTheCommentDraws(browser, issue.key);
    record(measured);
    expectUnderTheBound(measured);
  });
}
