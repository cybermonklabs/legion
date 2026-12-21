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

test("Stop cancels the run when the held creation response arrives", async ({ browser }) => {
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
  const accepted = Promise.withResolvers<string>();
  const release = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    await page.route(`**${requestPath}`, async (route) => {
      const response = await route.fetch();
      expect(response.status()).toBe(201);
      const { id } = (await response.json()) as { id: string };
      accepted.resolve(id);
      await release.promise;
      await route.fulfill({ response });
    });
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    const id = await accepted.promise;
    const cancelled = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === `${requestPath}/${id}/cancellation` &&
        response.request().method() === "PUT"
    );
    await bar.getByRole("combobox", { name: "Search" }).press("Escape");
    await expect(bar.getByTestId("going-answer")).toHaveAttribute("data-state", "stopped");
    release.resolve();
    const response = await cancelled;
    expect(response.status()).toBe(200);
    expect(response.request().postDataJSON()).toEqual({ reason: "stopped" });
  } finally {
    release.resolve();
    await releaseModelCalls();
    await context.close();
  }
});

test("Escape before the answer card mounts sends no request", async ({ browser }) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "requires the stand-in answer model");
  await createIssue({ project: "CORE", title: "Quasar sightings log" });
  const context = await asUser(browser, "alice");
  const held = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    const cardAsset = /\/assets\/GoingCard-[^/]+\.js$/u;
    const posts: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === requestPath && request.method() === "POST") {
        const { words } = request.postDataJSON() as { words: string };
        posts.push(words);
      }
    });
    await page.route(cardAsset, async (route) => {
      held.resolve();
      await release.promise;
      await route.continue();
    });
    const bar = await openBar(page);
    const input = bar.getByRole("combobox", { name: "Search" });
    await input.fill(question);
    await held.promise;
    await expect(bar.getByText("Answering…")).toBeVisible();
    await input.press("Escape");
    await expect(bar).toHaveCount(0);
    const script = page.waitForResponse(cardAsset);
    release.resolve();
    await (await script).finished();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const next = "quasar sightings this week";
    const accepted = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === requestPath && response.request().method() === "POST"
    );
    await input.fill(next);
    expect((await accepted).status()).toBe(201);
    expect(posts).toEqual([next]);
  } finally {
    release.resolve();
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

test("the card draws only links to items the server gives it", async ({ browser }) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "requires the stand-in answer model");
  const title = "Quasar sightings log";
  const issue = await createIssue({
    project: "CORE",
    spec: "The quasar sightings are in the log.",
    title,
  });
  const href = `/issues/${issue.key}`;
  await setModelRules([
    {
      model,
      reply: {
        text: JSON.stringify({
          answer: `Read [the outside note](https://example.invalid/note), ![a picture](https://example.invalid/p.png), or https://example.invalid/bare, then [${title}](1). <img src=x onerror="window.__goingUnexpectedHandler=1">`,
          block: { kind: "none" },
        }),
      },
    },
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    const card = bar.getByTestId("going-answer");
    await expect(card).toHaveAttribute("data-state", "ended");
    const text = card.getByTestId("going-answer-text");
    await expect(text).toContainText("the outside note");
    await expect(text).toContainText("a picture");
    // Rendering the model's markup as HTML would create nodes or let the handler run.
    await expect(text.locator("a, img, [onerror]")).toHaveCount(0);
    await expect(card.locator('a[href*="example.invalid"]')).toHaveCount(0);
    expect(
      await page.evaluate(() => Reflect.get(window, "__goingUnexpectedHandler"))
    ).toBeUndefined();
    const source = card.getByTestId("going-answer-item");
    await expect(card.locator("a")).toHaveCount(1);
    await expect(source).toHaveCount(1);
    await expect(source).toHaveAttribute("href", href);
  } finally {
    await context.close();
  }
});

test("an issue cited in the answer text opens without reloading the dashboard", async ({
  browser,
}) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "requires the stand-in answer model");
  const issue = await createIssue({
    project: "CORE",
    title: "Quasar sightings log",
    spec: "The observation schedule is Tuesday at dawn.",
  });
  await setModelRules([
    {
      model,
      reply: {
        text: JSON.stringify({
          answer: `Read [${issue.key}](1) for the observation schedule.`,
          block: { kind: "none" },
        }),
      },
    },
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const bar = await openBar(page);
    await bar.getByRole("combobox", { name: "Search" }).fill(question);
    const source = bar.getByTestId("going-answer-text").getByRole("link").first();
    await expect(source).toHaveAttribute("href", `/issues/${issue.key}`);
    await page.evaluate(() => Reflect.set(window, "__answerNavigationWitness", true));
    await source.click();
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}$`));
    expect(await page.evaluate(() => Reflect.get(window, "__answerNavigationWitness"))).toBe(true);
  } finally {
    await context.close();
  }
});
