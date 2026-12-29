/** @stack real the server's refusal or acceptance of a body length is the assertion */
import { DISPATCH_BLOCK_UNITS } from "@legion/contracts/dispatch-tools";

import { createIssue, createProject } from "./api";
import { blockCapRefusal, bodyOf, paragraphsOf } from "./bodies";
import { barAction, composer, openSpec, selectEditorText } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the comment composer takes a 40,000-character body, and shows the server's refusal of one long paragraph", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long comment" });
  const whole = paragraphsOf(40_000);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    await expect(field).toBeVisible();

    await field.fill(whole);
    expect(await field.inputValue()).toBe(whole);

    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(page.getByText(whole.slice(0, 40))).toBeVisible();

    const tooLong = bodyOf(DISPATCH_BLOCK_UNITS + 1);
    const refusal = blockCapRefusal(DISPATCH_BLOCK_UNITS + 1);
    await field.fill(tooLong);
    await expect.poll(async () => (await field.inputValue()).length).toBe(tooLong.length);
    await form.getByRole("button", { exact: true, name: "Send" }).click();

    await expect(form.getByText(refusal)).toBeVisible();
    await expect(field).toHaveValue(tooLong);
  } finally {
    await alice.close();
  }
});

test("the ask composer takes a question past the length it used to cut", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The quick brown fox",
    title: "Long question",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "The quick brown fox");
    await selectEditorText(page, "brown");
    await barAction(page, "Ask");
    const question = composer(page).getByLabel("Question");
    await expect(question).toBeVisible();

    const whole = bodyOf(2_001);
    await question.fill(whole);
    await expect.poll(async () => (await question.inputValue()).length).toBe(2_001);
    expect(await question.inputValue()).toBe(whole);
  } finally {
    await alice.close();
  }
});
