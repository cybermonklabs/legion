/** @stack real The browser asks Dispatch, which searches and calls the stand-in Anthropic model. */
import { withAnswerCard } from "./answer-card-option";
import { createIssue, createProject } from "./api";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const question = "quasar sightings";

async function openBar(page: Page) {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  return page.getByRole("dialog", { name: "Search" });
}

test.beforeEach(async () => {
  test.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "uses a dedicated test stack");
  await createProject({ key: "CORE", name: "Core" });
});

test("a pause asks once and the stop button cancels the real server request", async ({
  browser,
}) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "requires the stand-in answer model");
  await createIssue({ project: "CORE", title: "Quasar sightings log" });
  await setModelRules([
    {
      model: "stand-in-command-bar",
      reply: {
        held: true,
        text: JSON.stringify({ answer: "The log has the sightings.", block: { kind: "none" } }),
      },
    },
  ]);
  const context = await asUser(browser, "alice");
  await withAnswerCard(context, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    await expect
      .poll(
        async () =>
          (await modelRequests()).filter((request) => request.model === "stand-in-command-bar")
            .length
      )
      .toBe(1);
    const card = bar.getByTestId("going-answer");
    const stopped = page.waitForResponse(
      (response) =>
        response.url().endsWith("/cancellation") && response.request().method() === "PUT"
    );
    await card.getByRole("button", { name: "Stop" }).click();
    expect((await stopped).status()).toBe(200);
    await expect(card).toHaveAttribute("data-state", "stopped");
    await expect(card.getByTestId("going-answer-stopped")).toHaveText("You stopped this answer.");
  } finally {
    await releaseModelCalls();
    await context.close();
  }
});

test("without an answer model the bar explains why and keeps matching search hits", async ({
  browser,
}) => {
  test.skip(Boolean(process.env.DISPATCH_E2E_MODELS), "requires an unconfigured answer model");
  const issue = await createIssue({ project: "CORE", title: "Quasar sightings log" });
  await searchable(question, "issue", issue.key);
  const context = await asUser(browser, "alice");
  await withAnswerCard(context, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    await expect(bar.getByTestId("going-cannot-answer")).toHaveText(
      "Answers are off on this Dispatch: it has no answering model."
    );
    await expect(bar.locator(`[id^="search-option-issue-${issue.key}"]`)).toBeVisible();
    await expect(bar.getByTestId("going-answer")).toHaveCount(0);
  } finally {
    await context.close();
  }
});
