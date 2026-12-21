/** @stack real The browser asks Dispatch, which searches and calls the stand-in Anthropic model. */
import { createIssue, createProject } from "./api";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { modKey } from "./keyboard-palette";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const question = "quasar sightings";
const model = "stand-in-command-bar";
const requestPath = "/api/v2/going-requests";

async function openBar(page: Page) {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  return page.getByRole("dialog", { name: "Search" });
}

async function nextGoingStream(page: Page): Promise<string> {
  const request = await page.waitForRequest((request) => {
    const path = new URL(request.url()).pathname;
    return path.startsWith(`${requestPath}/`) && path.endsWith("/stream");
  });
  return new URL(request.url()).pathname;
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
      model,
      reply: {
        held: true,
        text: JSON.stringify({ answer: "The log has the sightings.", block: { kind: "none" } }),
      },
    },
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    const stream = nextGoingStream(page);
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    await expect
      .poll(async () => (await modelRequests()).filter((request) => request.model === model).length)
      .toBe(1);
    const cancelPath = (await stream).replace(/\/stream$/u, "/cancellation");
    const card = bar.getByTestId("going-answer");
    const stopped = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === cancelPath && response.request().method() === "PUT"
    );
    await card.getByRole("button", { name: "Stop" }).click();
    // The server acknowledged this stop; aborting the browser's read must not say it failed.
    const response = await stopped;
    expect(response.status()).toBe(200);
    expect(response.request().postDataJSON()).toEqual({ reason: "stopped" });
    await expect(card).toHaveAttribute("data-state", "stopped");
    await expect(card.getByTestId("going-answer-stopped")).toHaveText("You stopped this answer.");
  } finally {
    await releaseModelCalls();
    await context.close();
  }
});

test("typing again replaces the card's answer", async ({ browser }) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "requires the stand-in answer model");
  await createIssue({ project: "CORE", title: "Quasar sightings log" });
  const revised = "quasar sightings this week";
  const oldText = "The old log has the sightings.";
  const newText = "The weekly log has the sightings.";
  await setModelRules([
    {
      model,
      once: true,
      reply: { held: true, text: JSON.stringify({ answer: oldText, block: { kind: "none" } }) },
    },
    {
      model,
      contains: revised,
      reply: { text: JSON.stringify({ answer: newText, block: { kind: "none" } }) },
    },
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    const box = bar.getByRole("combobox", { name: "Search" });
    const card = bar.getByTestId("going-answer");
    const answerText = card.getByTestId("going-answer-text");
    const oldStream = nextGoingStream(page);
    const writes: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (
        (request.method() === "POST" && path === requestPath) ||
        (request.method() === "PUT" && path.endsWith("/cancellation"))
      ) {
        writes.push(path);
      }
    });
    await box.fill(question);
    await expect
      .poll(
        async () =>
          (await modelRequests()).filter(
            (request) => request.model === model && request.text.includes(question)
          ).length
      )
      .toBe(1);
    await expect(card.getByRole("button", { name: "Stop" })).toBeVisible();
    const streamPath = await oldStream;
    const cancelPath = streamPath.replace(/\/stream$/u, "/cancellation");
    const cancelled = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === cancelPath && response.request().method() === "PUT"
    );
    await box.fill(revised);
    const response = await cancelled;
    expect(response.status()).toBe(200);
    expect(response.request().postDataJSON()).toEqual({ reason: "superseded" });

    // The replacement must be visible while the old model reply is still held.
    await expect(answerText).toHaveText(newText);
    await expect(card).toHaveAttribute("data-state", "ended");
    expect(writes).toEqual([requestPath, cancelPath, requestPath]);
    expect(await releaseModelCalls()).toBe(1);

    // Read the old run's persisted ending after releasing its competing reply. No old text
    // should be readable, let alone replace the new answer in the command bar.
    const ended = await context.request.get(streamPath, { headers: { "Last-Event-ID": "0" } });
    expect(ended.ok()).toBe(true);
    const frames = await ended.text();
    expect(frames).toContain("ANSWER_SUPERSEDED");
    expect(frames).not.toContain("event: text");
    await expect(box).toHaveValue(revised);
    await expect(answerText).toHaveText(newText);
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
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    const box = bar.getByRole("combobox", { name: "Search" });
    const notice = bar.getByTestId("going-cannot-answer");
    await box.fill(question);
    await expect(notice).toHaveText("Answers are off on this Dispatch: it has no answering model.");
    const hit = bar.locator(`[id^="search-option-issue-${issue.key}"]`);
    await expect(hit).toBeVisible();
    await expect(bar.getByTestId("going-answer")).toHaveCount(0);

    // An exact title is navigation, not a question about why answers are off.
    await box.fill("Quasar sightings log");
    await expect(hit).toBeVisible();
    await expect(notice).toHaveCount(0);
  } finally {
    await context.close();
  }
});
