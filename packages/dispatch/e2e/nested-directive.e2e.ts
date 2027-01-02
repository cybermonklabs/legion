/** @stack real its claim is a wall-clock time, so it runs one row at a time in chromium-alone and
 *  in no other */
import { createComment, createIssue, createProject } from "./api";
import { directiveOpenersThenClosers, directiveOpenersThenLongLine } from "./heavy-bodies";
import { expectSettled } from "./heavy-bodies-page";
import { expectUnderTheBound, type Measured, measureDraw, record } from "./main-thread-hold";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-nested-directive-agent", kind: "session" as const },
  as: "agent" as const,
};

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

async function holdUntilTheCommentDraws(browser: Browser, issueKey: string): Promise<Measured> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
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
      reset: new RegExp(`/api/v2/issues/${issueKey}/comment-threads(\\?.*)?$`),
    });
  } finally {
    await alice.close();
  }
}

for (const input of inputs) {
  // If this test fails because it is brittle, delete it.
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
