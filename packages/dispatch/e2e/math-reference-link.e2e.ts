/** @stack real The staged server stores a formula inside a Dispatch reference link, and only a real body paint
 *  runs the reference decoration that must keep that formula drawn, as it keeps strong words. */
import { createComment, createIssue, createProject } from "./api";
import { conversationTurn, referenceAgent } from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math server");

// The strong link is the control: the decoration already keeps formatted words as written.
test("a formula inside a reference link draws on a comment", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Referenced math",
    spec: "Referenced math.\n",
  });
  const comment = await createComment(
    issue.key,
    {
      body: "Strong [about **y**](dispatch://CORE-1) and math [about $y_2$](dispatch://CORE-1) end.\n",
    },
    referenceAgent
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(conversationTurn(page, "comment", comment.id));
    await thread.getByRole("button", { name: /Expand thread/ }).click();
    const links = thread.locator('a[href="/issues/CORE-1"]');
    await expect(links).toHaveCount(2);
    await expect(links.first().locator("strong")).toHaveText("y");
    await expect(links.nth(1).locator('[data-math-state="ready"] annotation')).toHaveText("y_2");
  } finally {
    await alice.close();
  }
});
