/** @stack real */
import { devices, expect, type Locator, type Page, test } from "@playwright/test";

import type { ConversationNodesPage } from "../web/src/api/client";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  deleteComment,
  e2eAgentToken,
} from "./api";
import { resetDatabase } from "./reset";
import { asUser, signIn } from "./users";

const quote = "Keep ten rows";
const requirementWords = "Keep ten saved rows after reload";
const checkWords = "Count the visible rows after reloading the issue";
const failingCondition = "Seed an eleventh row and require the count check to fail";

function answerOf(page: Page, issue: string, id: string): Locator {
  return page.locator(`[data-conversation-answer-source="dispatch://${issue}/ask/${id}"]`);
}

async function dragWords(
  page: Page,
  answer: Locator,
  occurrence: number,
  words = quote
): Promise<void> {
  await answer.scrollIntoViewIfNeeded();
  const rect = await answer.evaluate(
    (root, input) => {
      const nodes = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      let seen = 0;
      for (let entry = nodes.nextNode(); entry !== null; entry = nodes.nextNode()) {
        const text = entry.textContent ?? "";
        for (
          let at = text.indexOf(input.quote);
          at >= 0;
          at = text.indexOf(input.quote, at + input.quote.length)
        ) {
          if (seen++ !== input.occurrence) continue;
          const range = new Range();
          range.setStart(entry, at);
          range.setEnd(entry, at + input.quote.length);
          const { left, right, top, height } = range.getBoundingClientRect();
          return { left, right, top, height };
        }
      }
      throw new Error(`The answer does not draw occurrence ${input.occurrence} of ${input.quote}`);
    },
    { quote: words, occurrence }
  );
  const y = rect.top + rect.height / 2;
  await page.mouse.move(rect.left + 1, y);
  await page.mouse.down();
  await page.mouse.move(rect.right - 1, y, { steps: 12 });
  await page.mouse.up();
  expect(await page.evaluate(() => getSelection()?.toString())).toBe(words);
}

async function authored(page: Page, issue: string): Promise<ConversationNodesPage["nodes"]> {
  const response = await page.request.get(`/api/v2/issues/${issue}/conversation-nodes`);
  expect(response.status(), await response.text()).toBe(200);
  const result = (await response.json()) as ConversationNodesPage;
  return result.nodes;
}

async function phoneTapPoint(target: Locator): Promise<{ x: number; y: number }> {
  await expect(target).toBeVisible();
  const point = await target.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const x = (box.left + box.right) / 2;
    const y = (box.top + box.bottom) / 2;
    return {
      x,
      y,
      viewportWidth: innerWidth,
      fullyOnScreen:
        box.top >= 0 && box.left >= 0 && box.bottom <= innerHeight && box.right <= innerWidth,
      canReceiveTap: element.contains(document.elementFromPoint(x, y)),
    };
  });
  expect(point).toMatchObject({ viewportWidth: 390, fullyOnScreen: true, canReceiveTap: true });
  return point;
}

test("a committed authoring create keeps its key when the reply is lost and the page reloads", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Author across a lost reply" });
  const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
  await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice", { viewport: { width: 1440, height: 1000 } });
  try {
    const page = await writer.newPage();
    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const keys: (string | undefined)[] = [];
    let allowReplay = false;
    const landed = Promise.withResolvers<number>();
    await page.route(`**${endpoint}`, async (route) => {
      keys.push(route.request().headers()["idempotency-key"]);
      if (keys.length !== 1)
        return allowReplay ? route.continue() : route.abort("internetdisconnected");
      const response = await route.fetch();
      await route.abort("failed");
      landed.resolve(response.status());
    });
    const openForm = async () => {
      await dragWords(page, answerOf(page, issue.key, ask.id), 0);
      await page.getByRole("button", { name: "Make a requirement from these words" }).click();
      await page.getByRole("textbox", { name: "Requirement" }).fill(requirementWords);
    };
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    await openForm();
    await page.getByRole("button", { name: "Create requirement" }).click();
    expect(await landed.promise).toBe(200);
    const before = await authored(page, issue.key);
    expect(before).toHaveLength(1);
    expect(before[0]).toMatchObject({ text: requirementWords, parent: { id: ask.id } });
    await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
    await page.reload();
    const resent = page.waitForResponse(
      (response) => response.url().endsWith(endpoint) && response.request().method() === "POST"
    );
    await openForm();
    const form = page.locator("form").filter({
      has: page.getByRole("button", { name: "Create requirement", exact: true }),
    });
    const retry = form.getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toBeVisible();
    allowReplay = true;
    await retry.click();
    expect((await resent).status()).toBe(200);
    expect(keys[0]).toBeTruthy();
    expect(keys.length).toBeGreaterThanOrEqual(2);
    expect(keys.every((key) => key === keys[0])).toBe(true);
    expect(await authored(page, issue.key)).toEqual(before);
  } finally {
    await writer.close();
  }
});

test("automatic replay of a committed create after reload is distinct from a new identical create", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Replay versus a new authoring intent",
  });
  const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
  await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const first = Promise.withResolvers<number>();
    const replayStarted = Promise.withResolvers<void>();
    const releaseReplay = Promise.withResolvers<void>();
    const keys: (string | undefined)[] = [];
    let online = false;
    await page.route(`**${endpoint}`, async (route) => {
      keys.push(route.request().headers()["idempotency-key"]);
      if (keys.length === 1) {
        const response = await route.fetch();
        await route.abort("failed");
        first.resolve(response.status());
      } else if (online) {
        if (keys.at(-1) === keys[0]) {
          replayStarted.resolve();
          await releaseReplay.promise;
        }
        await route.continue();
      } else {
        await route.abort("internetdisconnected");
      }
    });
    const submit = async () => {
      await dragWords(page, answerOf(page, issue.key, ask.id), 0);
      await page.getByRole("button", { name: "Make a requirement from these words" }).click();
      await page.getByRole("textbox", { name: "Requirement" }).fill(requirementWords);
      await page.getByRole("button", { name: "Create requirement" }).click();
    };
    await page.goto(`/issues/${issue.key}/conversation`);
    await submit();
    expect(await first.promise).toBe(200);
    const before = await authored(page, issue.key);
    expect(before).toHaveLength(1);
    expect(keys[0]).toBeTruthy();
    const recovered = page.waitForResponse(
      (response) =>
        response.url().endsWith(endpoint) &&
        response.request().headers()["idempotency-key"] === keys[0]
    );
    page.once("framenavigated", () => {
      online = true;
    });
    await page.reload();
    await replayStarted.promise;
    expect(await authored(page, issue.key)).toEqual(before);
    const newIntent = page.waitForResponse(
      (response) =>
        response.url().endsWith(endpoint) &&
        response.request().headers()["idempotency-key"] !== keys[0]
    );
    await submit();
    releaseReplay.resolve();
    expect((await recovered).status()).toBe(200);
    expect((await newIntent).status()).toBe(200);
    const after = await authored(page, issue.key);
    expect(after).toHaveLength(2);
    expect(after).toContainEqual(before[0]);
    expect(new Set(after.map((node) => node.id)).size).toBe(2);
  } finally {
    await writer.close();
  }
});

test("an authoring edit that lost its reply resumes by its original key after reload", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Recover a committed edit" });
  const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
  await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const seeded = await page.request.post(endpoint, {
      data: {
        ops: [
          {
            op: "create",
            kind: "requirement",
            under: `dispatch://${issue.key}/ask/${ask.id}`,
            text: requirementWords,
          },
        ],
      },
      headers: { Origin: dashboardOrigin },
    });
    expect(seeded.status(), await seeded.text()).toBe(200);
    const [node] = await authored(page, issue.key);
    if (!node?.id || !node.revision) throw new Error("expected the seeded requirement");
    const calls: (string | undefined)[] = [];
    const committed = Promise.withResolvers<number>();
    let afterReload = false;
    await page.route(`**${endpoint}`, async (route) => {
      calls.push(route.request().headers()["idempotency-key"]);
      if (calls.length === 1) {
        const answer = await route.fetch();
        await route.abort("failed");
        committed.resolve(answer.status());
      } else if (afterReload) await route.continue();
      else await route.abort("internetdisconnected");
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const row = page.locator(`[data-authored-id="${node.id}"]`);
    await row.getByRole("button", { name: "Edit", exact: true }).click();
    const edited = "Retain the same edit after losing the reply";
    await row.getByRole("textbox", { name: "Edit requirement" }).fill(edited);
    await row.getByRole("button", { name: "Save edit" }).click();
    expect(await committed.promise).toBe(200);
    const before = await authored(page, issue.key);
    expect(before).toHaveLength(1);
    expect(before[0]).toMatchObject({ id: node.id, text: edited });
    expect(before[0]?.revision).not.toBe(node.revision);
    const replayed = page.waitForResponse((response) => response.url().endsWith(endpoint));
    page.once("framenavigated", () => {
      afterReload = true;
    });
    await page.reload();
    expect((await replayed).status()).toBe(200);
    expect(calls[0]).toBeTruthy();
    expect(calls.length).toBeGreaterThanOrEqual(2);
    expect(calls.every((key) => key === calls[0])).toBe(true);
    expect(await authored(page, issue.key)).toEqual(before);
  } finally {
    await writer.close();
  }
});

for (const action of ["Create", "Edit", "Accept", "Reopen", "Reject"] as const) {
  test(`authoring ${action} refuses a switched cookie in the same context`, async ({ browser }) => {
    await resetDatabase();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      title: "Keep the action bound to its reader",
    });
    const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
    await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
    const writer = await asUser(browser, "alice");
    const releaseIdentity = Promise.withResolvers<void>();
    const refreshStarted = Promise.withResolvers<void>();
    try {
      const page = await writer.newPage();
      const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
      const seeded = await page.request.post(endpoint, {
        data: {
          actor: { kind: "session", id: "e2e-authoring" },
          ops: [
            {
              op: "create",
              kind: "requirement",
              under: `dispatch://${issue.key}/ask/${ask.id}`,
              text: requirementWords,
            },
          ],
        },
        headers: { Authorization: `Bearer ${e2eAgentToken}` },
      });
      expect(seeded.status(), await seeded.text()).toBe(200);
      const [node] = await authored(page, issue.key);
      if (!node?.ref || !node.revision) throw new Error("expected the seeded proposal");
      const stateEndpoint = `/api/v1/issues/${issue.key}/nodes/${encodeURIComponent(node.ref)}`;
      if (action === "Reopen") {
        const accepted = await page.request.post(`${stateEndpoint}/settle`, {
          headers: { Origin: dashboardOrigin },
          data: { revision: node.revision },
        });
        expect(accepted.status(), await accepted.text()).toBe(200);
      }
      const before = await authored(page, issue.key);
      const routePath =
        action === "Accept"
          ? `${stateEndpoint}/settle`
          : action === "Reopen"
            ? `${stateEndpoint}/state`
            : endpoint;
      const intercepted = Promise.withResolvers<{
        login: string | undefined;
        status: number;
        code: unknown;
      }>();
      await page.route(`**${routePath}`, async (route) => {
        await signIn(writer, "bob");
        const whoami = await writer.request.get("/auth/whoami");
        expect(await whoami.json()).toMatchObject({ login: "bob" });
        await page.route("**/auth/whoami", async (refresh) => {
          refreshStarted.resolve();
          await releaseIdentity.promise;
          await refresh.continue();
        });
        const cookie = (await writer.cookies(page.url()))
          .map(({ name, value }) => `${name}=${value}`)
          .join("; ");
        expect(cookie.length).toBeGreaterThan(0);
        const response = await route.fetch({
          headers: { ...route.request().headers(), cookie },
        });
        const answer = await response.json();
        intercepted.resolve({
          login: route.request().headers()["dispatch-login"],
          status: response.status(),
          code: answer.code,
        });
        await route.fulfill({ response });
      });
      await page.goto(`/issues/${issue.key}/conversation`);
      const row = page.locator(`[data-authored-id="${node.id}"]`);
      await expect(row).toContainText(requirementWords);
      if (action === "Create") {
        await dragWords(page, answerOf(page, issue.key, ask.id), 0);
        await page.getByRole("button", { name: "Make a requirement from these words" }).click();
        await page.getByRole("textbox", { name: "Requirement" }).fill("A different requirement");
        await page.getByRole("button", { name: "Create requirement" }).click();
      } else {
        await row.getByRole("button", { name: action, exact: true }).click();
        if (action === "Edit") {
          await row
            .getByRole("textbox", { name: "Edit requirement" })
            .fill("A mistaken edit from the old tab");
          await row.getByRole("button", { name: "Save edit" }).click();
        }
      }
      expect(await intercepted.promise).toEqual({
        login: "alice",
        status: 409,
        code: "LOGIN_CHANGED",
      });
      expect(await authored(page, issue.key)).toEqual(before);
      const boundRead = await page.request.get(`/api/v2/issues/${issue.key}/conversation-nodes`, {
        headers: { "Dispatch-Login": "alice" },
      });
      expect(boundRead.status(), await boundRead.text()).toBe(409);
      expect(await boundRead.json()).toMatchObject({ code: "LOGIN_CHANGED" });
      await refreshStarted.promise;
      await expect(row).toHaveCount(0);
    } finally {
      releaseIdentity.resolve();
      await writer.close();
    }
  });
}

test("authoring counts a selected word without joining earlier paragraphs", async ({ browser }) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Author words across paragraph boundaries",
  });
  const ask = await createAsk(issue.key, { question: "Which words are the requirement?" });
  await answerAsk(ask.id, { selected: [], text: "ab\n\ncd\n\nabcd", expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const paragraph = answerOf(page, issue.key, ask.id).getByText("abcd", { exact: true });
    await dragWords(page, paragraph, 0, "abcd");
    await page.getByRole("button", { name: "Make a requirement from these words" }).click();
    const completed = page.waitForResponse(
      (response) =>
        response.url().endsWith(`/api/v2/issues/${issue.key}/node-operations`) &&
        response.request().method() === "POST"
    );
    await page.getByRole("button", { name: "Create requirement" }).click();
    const response = await completed;
    expect(response.status(), await response.text()).toBe(200);
    const nodes = await authored(page, issue.key);
    expect(nodes).toHaveLength(1);
    expect(nodes[0]).toMatchObject({
      text: "abcd",
      parent: { id: ask.id },
      fields: { source_quote: "abcd", source_occurrence: "0" },
    });
  } finally {
    await writer.close();
  }
});

test("on a phone a selected answer authors linked nodes and their revision survives reload @phone @phone-only", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Author a saved check by touch" });
  const ask = await createAsk(issue.key, { question: "Which word records the decision?" });
  await answerAsk(ask.id, { selected: [], text: "Rows", expected_edited_at: null });
  const writer = await asUser(browser, "alice", { ...devices["iPhone 13"] });
  try {
    const page = await writer.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    expect(
      await page.evaluate(() => ({
        width: innerWidth,
        touch: matchMedia("(pointer: coarse)").matches,
      }))
    ).toEqual({ width: 390, touch: true });
    const select = async () => {
      const words = answerOf(page, issue.key, ask.id).getByText("Rows", { exact: true });
      await words.scrollIntoViewIfNeeded();
      // Supply the selected range that phone emulation did not produce from a touch hold.
      await words.evaluate((element) => {
        const selection = document.getSelection();
        const range = document.createRange();
        range.selectNodeContents(element);
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      await expect.poll(() => page.evaluate(() => getSelection()?.toString())).toBe("Rows");
    };

    await select();
    await page.getByRole("button", { name: "Make a requirement from these words" }).tap();
    await page.getByRole("textbox", { name: "Requirement", exact: true }).fill(requirementWords);
    await page.getByRole("button", { name: "Create requirement" }).tap();
    await expect(page.getByRole("button", { name: "Create requirement" })).toHaveCount(0);
    const [requirement] = await authored(page, issue.key);
    if (requirement?.ref === undefined) throw new Error("the phone did not save a requirement");
    expect(requirement).toMatchObject({
      text: requirementWords,
      parent: { id: ask.id },
      fields: { source_quote: "Rows", source_occurrence: "0" },
    });

    await select();
    await page.getByRole("button", { name: "Make a check from these words" }).tap();
    await page.getByRole("textbox", { name: "Check", exact: true }).fill(checkWords);
    await page.getByLabel("Requirements this check serves").selectOption(requirement.ref);
    await page
      .getByRole("textbox", { name: "Negative control", exact: true })
      .fill(failingCondition);
    await page.getByRole("button", { name: "Create check" }).tap();
    await expect(page.getByRole("button", { name: "Create check" })).toHaveCount(0);
    const check = (await authored(page, issue.key)).find((node) => node.kind === "check");
    if (check === undefined) throw new Error("the phone did not save a check");
    expect(check).toMatchObject({
      text: checkWords,
      parent: { id: ask.id },
      serves: [requirement.ref],
      fields: { source_quote: "Rows", source_occurrence: "0", negative_control: failingCondition },
    });
    const row = page.locator(`[data-authored-id="${check.id}"]`);
    await row.getByRole("button", { name: "Reopen", exact: true }).tap();
    await expect(row).toHaveAttribute("data-authored-state", "proposed");
    await row.getByRole("button", { name: "Accept", exact: true }).tap();
    await expect(row).toHaveAttribute("data-authored-state", "settled");
    const committed = await authored(page, issue.key);
    expect(committed.find((node) => node.id === check.id)?.revision).not.toBe(check.revision);
    await page.reload();
    await expect(row).toContainText(checkWords);
    expect(await authored(page, issue.key)).toEqual(committed);
  } finally {
    await writer.close();
  }
});

for (const when of ["after_merge", "default_branch"] as const) {
  test(`authoring edits text of a ${when} check without a negative control`, async ({
    browser,
  }) => {
    await resetDatabase();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: `Edit a ${when} check` });
    const ask = await createAsk(issue.key, { question: "What should we check?" });
    await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
    const writer = await asUser(browser, "alice");
    try {
      const page = await writer.newPage();
      const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
      const source = `dispatch://${issue.key}/ask/${ask.id}`;
      const requirement = await page.request.post(endpoint, {
        headers: { Origin: dashboardOrigin },
        data: {
          ops: [{ op: "create", kind: "requirement", under: source, text: requirementWords }],
        },
      });
      expect(requirement.status(), await requirement.text()).toBe(200);
      const [served] = await authored(page, issue.key);
      if (served?.ref === undefined) throw new Error("expected the saved requirement address");
      const created = await page.request.post(endpoint, {
        headers: { Origin: dashboardOrigin },
        data: {
          ops: [
            {
              op: "create",
              kind: "check",
              under: source,
              serves: [served.ref],
              text: checkWords,
              fields: { when },
            },
          ],
        },
      });
      expect(created.status(), await created.text()).toBe(200);
      const check = (await authored(page, issue.key)).find((node) => node.kind === "check");
      if (check === undefined) throw new Error("expected the saved check");
      expect(check.fields?.negative_control).toBeUndefined();
      await page.goto(`/issues/${issue.key}/conversation`);
      const row = page.locator(`[data-authored-id="${check.id}"]`);
      await row.getByRole("button", { name: "Edit", exact: true }).click();
      const edited = "Count the visible rows after reopening the issue";
      await row.getByRole("textbox", { name: "Edit check" }).fill(edited);
      await expect(row.getByRole("textbox", { name: "Negative control" })).toHaveValue("");
      await row.getByRole("button", { name: "Save edit" }).click();
      await expect(row.getByRole("textbox", { name: "Edit check" })).toHaveCount(0);
      const saved = (await authored(page, issue.key)).find((node) => node.id === check.id);
      expect(saved).toMatchObject({ text: edited, fields: { when }, serves: [served.ref] });
      expect(saved?.revision).not.toBe(check.revision);
      expect(saved?.fields?.negative_control).toBeUndefined();
    } finally {
      await writer.close();
    }
  });
}

test("a refused bound authoring read clears the previous login's rows before identity refresh", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Refresh the reader of an authoring row",
  });
  const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
  await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  const releaseIdentity = Promise.withResolvers<void>();
  try {
    const page = await writer.newPage();
    const endpoint = `/api/v2/issues/${issue.key}/conversation-nodes`;
    for (const [first, count] of [
      [1, 100],
      [101, 100],
      [201, 1],
    ] as const) {
      const seeded = await page.request.post(`/api/v2/issues/${issue.key}/node-operations`, {
        headers: { Origin: dashboardOrigin },
        data: {
          ops: Array.from({ length: count }, (_, index) => ({
            op: "create",
            kind: "requirement",
            under: `dispatch://${issue.key}/ask/${ask.id}`,
            text: `${requirementWords} ${first + index}`,
          })),
        },
      });
      expect(seeded.status(), await seeded.text()).toBe(200);
    }
    const [node] = await authored(page, issue.key);
    if (!node?.id) throw new Error("expected the seeded requirement");
    await page.goto(`/issues/${issue.key}/conversation`);
    const row = page.locator(`[data-authored-id="${node.id}"]`);
    const rows = page.locator("[data-authored-id]");
    await expect(row).toContainText(requirementWords);
    const refreshStarted = Promise.withResolvers<void>();
    await page.route("**/auth/whoami", async (route) => {
      refreshStarted.resolve();
      await releaseIdentity.promise;
      await route.continue();
    });
    const loadMore = page.getByRole("button", { name: "Load more authored nodes" });
    await expect(loadMore).toBeVisible();
    await signIn(writer, "bob");
    const identity = await writer.request.get("/auth/whoami");
    expect(await identity.json()).toMatchObject({ login: "bob" });
    const refetched = page.waitForResponse((answer) => {
      const url = new URL(answer.url());
      return (
        url.pathname === endpoint &&
        !!url.searchParams.get("after") &&
        answer.request().method() === "GET"
      );
    });
    await loadMore.click();
    const refusal = await refetched;
    expect(refusal.request().headers()["dispatch-login"]).toBe("alice");
    expect(refusal.status()).toBe(409);
    expect(await refusal.json()).toMatchObject({ code: "LOGIN_CHANGED" });
    await expect(rows).toHaveCount(0);
    await expect(loadMore).toBeHidden();
    await refreshStarted.promise;
  } finally {
    releaseIdentity.resolve();
    await writer.close();
  }
});

test("Verification keeps the visible removed requirement on its check", async ({ browser }) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A removed served requirement" });
  const ask = await createAsk(issue.key, { question: "Which rows stay visible?" });
  await answerAsk(ask.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const write = async (operation: Record<string, unknown>) => {
      const response = await page.request.post(endpoint, {
        data: { ops: [operation] },
        headers: { Origin: dashboardOrigin },
      });
      expect(response.status(), await response.text()).toBe(200);
      const result: unknown = await response.json();
      if (
        result === null ||
        typeof result !== "object" ||
        !("nodes" in result) ||
        !Array.isArray(result.nodes)
      )
        throw new Error("The operation returned no nodes array");
      const [node]: unknown[] = result.nodes;
      if (
        node === null ||
        typeof node !== "object" ||
        !("address" in node) ||
        typeof node.address !== "string"
      )
        throw new Error("The operation returned no node address");
      return node;
    };
    const under = `dispatch://${issue.key}/ask/${ask.id}`;
    const requirement = await write({
      op: "create",
      kind: "requirement",
      under,
      text: requirementWords,
    });
    await write({
      op: "create",
      kind: "check",
      under,
      text: checkWords,
      serves: [requirement.address],
      fields: { negative_control: failingCondition },
    });
    const removed = await write({ op: "delete", node: requirement.address });
    expect(removed).toMatchObject({ state: "gone" });
    await page.reload();
    const check = page.getByRole("region", { name: "Authored checks" });
    await expect(check).toContainText(checkWords);
    await expect(
      check.getByText(`Serves · ${requirement.address} (removed)`, { exact: true })
    ).toBeVisible();
  } finally {
    await writer.close();
  }
});

test("selected answers author and settle durable linked nodes in two browser contexts", async ({
  browser,
}, testInfo) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Author from answers",
    spec: "The saved rows survive a reload.\n",
  });
  const first = await createAsk(issue.key, { question: "Which rows stay visible?" });
  const second = await createAsk(issue.key, { question: "How should the report read?" });
  const unlicensed = await createAsk(issue.key, {
    question: "What did the unlicensed answer say?",
  });
  const elsewhere = await createIssue({
    project: "CORE",
    title: "A different issue with the same answer",
  });
  const foreign = await createAsk(elsewhere.key, {
    question: "Which words appear in the other issue?",
  });
  await answerAsk(foreign.id, {
    selected: [],
    text: `${quote} visible.`,
    expected_edited_at: null,
  });
  await answerAsk(first.id, {
    selected: [],
    text: `${quote}. ${quote} visible.`,
    expected_edited_at: null,
  });
  await answerAsk(second.id, { selected: [], text: `${quote} visible.`, expected_edited_at: null });
  const writer = await asUser(browser, "alice", { viewport: { width: 1440, height: 1000 } });
  const reader = await asUser(browser, "bob", {
    hasTouch: true,
    viewport: { width: 390, height: 850 },
  });
  try {
    const page = await writer.newPage();
    const other = await reader.newPage();
    const path = `/issues/${issue.key}/conversation`;
    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const sessionHeaders = { Authorization: `Bearer ${e2eAgentToken}` };
    const actor = { kind: "session", id: "e2e-authoring" };
    const create = (under: string) => ({
      actor,
      ops: [{ op: "create", kind: "requirement", under, text: "An agent proposal" }],
    });
    await page.goto(path);
    const badParent = await page.request.post(endpoint, {
      data: create(`dispatch://${issue.key}/ask/${unlicensed.id}`),
      headers: sessionHeaders,
    });
    expect(badParent.status(), await badParent.text()).toBe(400);
    expect((await badParent.json()).code).toBe("NODE_NEEDS_SOURCE");
    const wrongIssue = await page.request.post(endpoint, {
      data: create(`dispatch://${elsewhere.key}/ask/${foreign.id}`),
      headers: sessionHeaders,
    });
    expect(wrongIssue.status(), await wrongIssue.text()).toBe(400);
    expect((await wrongIssue.json()).code).toBe("NODE_NEEDS_SOURCE");
    expect(await authored(page, issue.key)).toEqual([]);

    const seed = await page.request.post(endpoint, {
      data: create(`dispatch://${issue.key}/ask/${second.id}`),
      headers: sessionHeaders,
    });
    expect(seed.status(), await seed.text()).toBe(200);
    const [proposal] = await authored(page, issue.key);
    if (proposal === undefined || proposal.ref === undefined)
      throw new Error("the session returned no proposed node");
    expect(proposal).toMatchObject({ state: "proposed", parent: { id: second.id } });
    expect(proposal.revision).toBeTruthy();
    const noApproval = await page.request.post(
      `/api/v1/issues/${issue.key}/nodes/${encodeURIComponent(proposal.ref ?? "")}/settle`,
      {
        data: { actor },
        headers: sessionHeaders,
      }
    );
    expect(noApproval.status()).toBe(403);
    expect((await noApproval.json()).code).toBe("SETTLE_NOT_PERMITTED");
    await page.reload();
    const proposalRow = page.locator(`[data-authored-id="${proposal.id}"]`);
    await expect(proposalRow).toHaveAttribute("data-authored-state", "proposed");
    await page.screenshot({ path: testInfo.outputPath("01-agent-proposal.png") });
    await other.goto(path);
    await expect(other.locator(`[data-authored-id="${proposal.id}"]`)).toHaveAttribute(
      "data-authored-state",
      "proposed"
    );
    const seeProposal = async (state: "proposed" | "settled", previous: string | undefined) => {
      const held = (await authored(other, issue.key)).find((node) => node.id === proposal.id);
      expect(held).toMatchObject({ state, ref: proposal.ref, parent: { id: second.id } });
      if (!held?.revision) throw new Error("the second reader returned no proposal revision");
      expect(held.revision).not.toBe(previous);
      return held.revision;
    };
    await proposalRow.getByRole("button", { name: "Edit", exact: true }).click();
    await proposalRow
      .getByRole("textbox", { name: "Edit requirement" })
      .fill("An agent proposal, edited by a person");
    const editResponse = page.waitForResponse(
      (response) => response.url().endsWith(endpoint) && response.request().method() === "POST"
    );
    await proposalRow.getByRole("button", { name: "Save edit" }).click();
    const saved = await editResponse;
    expect(saved.status(), await saved.text()).toBe(200);
    await expect(proposalRow.getByRole("textbox", { name: "Edit requirement" })).toHaveCount(0);
    await expect(proposalRow).toContainText("An agent proposal, edited by a person");
    const editedRevision = await seeProposal("proposed", proposal.revision);
    expect(await saved.json()).toMatchObject({
      nodes: [{ address: proposal.ref, state: "proposed", revision: editedRevision }],
    });
    await proposalRow.getByRole("button", { name: "Accept", exact: true }).click();
    await expect(proposalRow).toHaveAttribute("data-authored-state", "settled");
    const settledRevision = await seeProposal("settled", editedRevision);
    await page.screenshot({ path: testInfo.outputPath("02-person-settled.png") });
    await proposalRow.getByRole("button", { name: "Reopen", exact: true }).click();
    await expect(proposalRow).toHaveAttribute("data-authored-state", "proposed");
    const reopenedRevision = await seeProposal("proposed", settledRevision);
    await proposalRow.getByRole("button", { name: "Reject", exact: true }).click();
    await expect(proposalRow).toHaveCount(0);
    expect((await authored(other, issue.key)).some((node) => node.id === proposal.id)).toBe(false);

    await dragWords(page, answerOf(page, issue.key, first.id), 1);
    await expect(
      page.getByRole("button", { name: "Make a requirement from these words" })
    ).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("03-selected-answer.png") });
    await page.getByRole("button", { name: "Make a requirement from these words" }).click();
    await page.getByRole("textbox", { name: "Requirement" }).fill(requirementWords);
    await page.getByRole("button", { name: "Create requirement" }).click();
    await expect(
      page.locator("[data-authored-id]").filter({ hasText: requirementWords })
    ).toBeVisible();
    const requirement = (await authored(page, issue.key)).find(
      (node) => node.text === requirementWords
    );
    expect(requirement).toMatchObject({
      kind: "requirement",
      state: "settled",
      parent: { id: first.id },
      fields: { source_quote: quote, source_occurrence: "1" },
    });
    if (requirement?.ref === undefined) throw new Error("saved requirement has no reference");
    const brokenCheck = await page.request.post(endpoint, {
      data: {
        ops: [
          {
            op: "create",
            kind: "check",
            text: checkWords,
            serves: [requirement.ref],
            under: `dispatch://${issue.key}/ask/${second.id}`,
          },
        ],
      },
      headers: { Origin: dashboardOrigin },
    });
    expect(brokenCheck.status()).toBe(400);
    expect((await brokenCheck.json()).code).toBe("NEGATIVE_CONTROL_REQUIRED");
    await dragWords(page, answerOf(page, issue.key, second.id), 0);
    await page.getByRole("button", { name: "Make a check from these words" }).click();
    await page.getByRole("textbox", { name: "Check", exact: true }).fill(checkWords);
    await page
      .getByRole("listbox", { name: "Requirements this check serves" })
      .selectOption(requirement.ref);
    await page.getByRole("textbox", { name: "Negative control" }).fill(failingCondition);
    await page.getByRole("button", { name: "Create check" }).click();
    const checkRow = page.locator("[data-authored-id]").filter({ hasText: checkWords });
    await expect(checkRow).toBeVisible();
    const initialCheck = (await authored(page, issue.key)).find((node) => node.text === checkWords);
    expect(initialCheck).toMatchObject({
      kind: "check",
      state: "settled",
      parent: { id: second.id },
      serves: [requirement.ref],
      fields: { negative_control: failingCondition, source_occurrence: "0" },
    });
    if (!initialCheck?.revision) throw new Error("saved check has no revision");
    const range = {
      source_from: initialCheck.fields?.source_from,
      source_to: initialCheck.fields?.source_to,
      source_answer_at: initialCheck.fields?.source_answer_at,
    };
    expect(range.source_answer_at).toBeTruthy();
    expect(Number(range.source_to) - Number(range.source_from)).toBe(quote.length);
    await checkRow.getByRole("button", { name: "Reopen", exact: true }).click();
    await expect(checkRow).toHaveAttribute("data-authored-state", "proposed");
    const reopenedCheck = (await authored(other, issue.key)).find(
      (node) => node.id === initialCheck.id
    );
    expect(reopenedCheck).toMatchObject({
      state: "proposed",
      parent: { id: second.id },
      serves: [requirement.ref],
      fields: { negative_control: failingCondition },
    });
    if (!reopenedCheck?.revision) throw new Error("the reopened check has no revision");
    expect(reopenedCheck.revision).not.toBe(initialCheck.revision);
    await checkRow.getByRole("button", { name: "Accept", exact: true }).click();
    await expect(checkRow).toHaveAttribute("data-authored-state", "settled");
    const check = (await authored(other, issue.key)).find((node) => node.id === initialCheck.id);
    if (!check?.revision) throw new Error("the settled check has no revision");
    expect(check.revision).not.toBe(reopenedCheck.revision);

    await other.goto(`/issues/${issue.key}/verification`);
    const projected = other.locator(`[data-projected-authored-id="${check.id}"]`);
    await expect(projected).toContainText(checkWords);
    await expect(projected).toContainText(requirementWords);
    await expect(projected).toContainText(failingCondition);
    const sourceLink = projected.getByRole("link", { name: "Open source answer" });
    await expect(other.getByTestId("verification-empty")).toHaveCount(0);
    await phoneTapPoint(projected.getByText(checkWords, { exact: true }));
    const point = await phoneTapPoint(sourceLink);
    await other.screenshot({ path: testInfo.outputPath("04-linked-verification.png") });
    await other.touchscreen.tap(point.x, point.y);
    await expect(
      other.getByTestId(`ask-${second.id}`).locator(`[data-authored-id="${check.id}"]`)
    ).toBeVisible();
    await expect(
      other.getByTestId(`ask-${first.id}`).locator(`[data-authored-id="${check.id}"]`)
    ).toHaveCount(0);
    await other.reload();
    await expect(
      other.getByTestId(`ask-${second.id}`).locator(`[data-authored-id="${check.id}"]`)
    ).toBeVisible();
    const reread = await authored(other, issue.key);
    const afterReload = reread.find((node) => node.id === check.id);
    expect(afterReload).toMatchObject({
      revision: check.revision,
      parent: { id: second.id },
      fields: range,
    });
    await other.goto(`/issues/${issue.key}/spec`);
    await expect(other.locator(`[data-projected-authored-id="${requirement.id}"]`)).toContainText(
      requirementWords
    );
    await expect(other.locator(`[data-projected-authored-id="${check.id}"]`)).toHaveCount(0);
    await expect(other.getByText("This spec marks no requirements.", { exact: true })).toHaveCount(
      0
    );
    await expect(
      other.getByText("The saved rows survive a reload.", { exact: true })
    ).toBeVisible();
    await testInfo.attach("observed authoring identities", {
      contentType: "application/json",
      body: JSON.stringify({
        issue: issue.key,
        proposal: {
          id: proposal.id,
          sourceAnswer: second.id,
          transitions: [
            { action: "session created", state: proposal.state, revision: proposal.revision },
            { action: "person edited", state: "proposed", revision: editedRevision },
            { action: "person accepted", state: "settled", revision: settledRevision },
            { action: "person reopened", state: "proposed", revision: reopenedRevision },
            { action: "person rejected", presentInSecondReader: false },
          ],
        },
        requirement: { id: requirement.id, revision: requirement.revision, sourceAnswer: first.id },
        check: {
          id: check.id,
          revisionBeforeReopen: initialCheck.revision,
          reopenedRevision: reopenedCheck.revision,
          sourceAnswer: second.id,
          revisionBeforeReload: check.revision,
          idAfterReload: afterReload?.id,
          revisionAfterReload: afterReload?.revision,
          sourceAnswerAfterReload: afterReload?.parent?.id,
          rangeBeforeReload: range,
          rangeAfterReload: {
            source_from: afterReload?.fields?.source_from,
            source_to: afterReload?.fields?.source_to,
            source_answer_at: afterReload?.fields?.source_answer_at,
          },
        },
      }),
    });
  } finally {
    await writer.close();
    await reader.close();
  }
});

test("a proposal remains reviewable when its source comment is removed", async ({ browser }) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Review a proposal whose source is removed",
  });
  const source = await createComment(issue.key, { body: "Keep the published totals." });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    const path = `/issues/${issue.key}/conversation`;
    await page.goto(path);
    const proposed = await page.request.post(`/api/v2/issues/${issue.key}/node-operations`, {
      headers: { Authorization: `Bearer ${e2eAgentToken}` },
      data: {
        actor: { kind: "session", id: "e2e-authoring" },
        ops: [
          {
            op: "create",
            kind: "requirement",
            under: `dispatch://${issue.key}/comment/${source.id}`,
            text: "Retain the published totals",
          },
        ],
      },
    });
    expect(proposed.status(), await proposed.text()).toBe(200);
    const [node] = await authored(page, issue.key);
    if (node?.ref === undefined) throw new Error("the comment proposal is absent");
    await page.reload();
    const row = page
      .getByRole("region", { name: "Other authored nodes" })
      .locator(`[data-authored-id="${node.id}"]`);
    await expect(row.getByRole("link", { name: "Open source comment" })).toBeVisible();
    await deleteComment(source.id);
    await page.reload();
    await expect(row).toContainText("Source removed");
    await row.getByRole("button", { name: "Accept", exact: true }).click();
    await expect(row).toHaveAttribute("data-authored-state", "settled");
    expect((await authored(page, issue.key)).find((held) => held.id === node.id)).toMatchObject({
      id: node.id,
      state: "settled",
      parent: { id: source.id, removed: true },
    });

    const child = await createIssue({
      project: "CORE",
      parent: issue.key,
      title: "Check an inherited requirement",
    });
    const makeCheck = await page.request.post(`/api/v2/issues/${child.key}/node-operations`, {
      headers: { Origin: dashboardOrigin },
      data: {
        ops: [
          {
            op: "create",
            kind: "check",
            serves: [node.ref],
            under: node.ref,
            text: "Read the published totals",
            fields: { negative_control: "Remove a published total and require the check to fail" },
          },
        ],
      },
    });
    expect(makeCheck.status(), await makeCheck.text()).toBe(200);
    const [check] = await authored(page, child.key);
    if (check === undefined) throw new Error("the child check is absent");
    const verification = `/issues/${child.key}/verification`;
    await page.goto(verification);
    const childRow = page.locator(`[data-projected-authored-id="${check.id}"]`);
    const requirementLink = childRow.getByRole("link", { name: "Open source requirement" });
    await expect(requirementLink).toHaveAttribute(
      "href",
      `/issues/${issue.key}/spec#authored-projection-${node.id}`
    );
    await requirementLink.click();
    await expect(page.locator(`[data-projected-authored-id="${node.id}"]`)).toBeVisible();

    const removeRequirement = await page.request.post(
      `/api/v2/issues/${issue.key}/node-operations`,
      {
        headers: { Origin: dashboardOrigin },
        data: { ops: [{ op: "delete", node: node.ref }] },
      }
    );
    expect(removeRequirement.status(), await removeRequirement.text()).toBe(200);
    await page.goto(verification);
    await expect(childRow).toContainText("Source removed");
    expect((await authored(page, child.key)).find((held) => held.id === check.id)).toMatchObject({
      id: check.id,
      revision: check.revision,
      parent: { id: node.id, removed: true },
    });
  } finally {
    await writer.close();
  }
});

test("authored nodes lead populated documents on a phone and empty issues retain their guidance", async ({
  browser,
}) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Published requirement and verification",
    spec: ":::requirement{#r1}\nRetain the signed export.\n::::\n",
  });
  await createIssueArtifact(issue.key, {
    name: "verification.md",
    content: `:::check{#c-legacy serves="dispatch://${issue.key}/spec#b-r1" when="after_merge" surface="cli" run="check" negative_control="Remove the signature."}
Verify the signature on the saved export.
::::
`,
  });
  const empty = await createIssue({ project: "CORE", title: "An issue awaiting authoring" });
  const ask = await createAsk(issue.key, { question: "What should we add to the export?" });
  await answerAsk(ask.id, {
    selected: [],
    text: "Lock the export count.",
    expected_edited_at: null,
  });
  const reader = await asUser(browser, "bob", {
    hasTouch: true,
    viewport: { width: 390, height: 850 },
  });
  try {
    const page = await reader.newPage();
    const tabs = [
      { tab: "spec", documentWords: "Retain the signed export.", node: "Store the export count" },
      {
        tab: "verification",
        documentWords: "Verify the signature on the saved export.",
        node: "Check the export count",
      },
    ];
    for (const { tab, documentWords } of tabs) {
      await page.goto(`/issues/${issue.key}/${tab}`);
      await expect(page.getByText(documentWords, { exact: true }).first()).toBeVisible();
      await expect(page.locator("[data-projected-authored-id]")).toHaveCount(0);
    }
    await page.goto(`/issues/${empty.key}/verification`);
    await expect(page.getByTestId("verification-empty")).toBeVisible();
    await page.goto(`/issues/${empty.key}/spec`);
    await expect(page.getByText("This spec marks no requirements.", { exact: true })).toBeVisible();

    const endpoint = `/api/v2/issues/${issue.key}/node-operations`;
    const source = `dispatch://${issue.key}/ask/${ask.id}`;
    const actor = { kind: "session", id: "e2e-authoring" };
    const headers = { Authorization: `Bearer ${e2eAgentToken}` };
    const req = await page.request.post(endpoint, {
      headers,
      data: {
        actor,
        ops: [{ op: "create", kind: "requirement", under: source, text: tabs[0]?.node }],
      },
    });
    expect(req.status(), await req.text()).toBe(200);
    const [requirement] = await authored(page, issue.key);
    if (!requirement?.ref) throw new Error("the new proposal is missing");
    const check = await page.request.post(endpoint, {
      headers,
      data: {
        actor,
        ops: [
          {
            op: "create",
            kind: "check",
            under: source,
            text: tabs[1]?.node,
            serves: [requirement.ref],
            fields: { negative_control: "Change the count without changing the export" },
          },
        ],
      },
    });
    expect(check.status(), await check.text()).toBe(200);
    for (const { tab, documentWords, node } of tabs) {
      await page.goto(`/issues/${issue.key}/${tab}`);
      const documentText = page.getByText(documentWords, { exact: true }).first();
      const row = page.locator("[data-projected-authored-id]").filter({ hasText: node });
      const link = row.getByRole("link", { name: "Open source answer" });
      await expect(documentText).toBeVisible();
      await expect(row).toContainText("Proposed");
      const authoredFirst = await documentText.evaluate((text, words) => {
        const node = [...document.querySelectorAll("[data-projected-authored-id]")].find((row) =>
          row.textContent?.includes(words)
        );
        return (
          node !== undefined &&
          (node.compareDocumentPosition(text) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
        );
      }, node);
      expect(authoredFirst).toBe(true);
      await phoneTapPoint(row.getByText(node, { exact: true }));
      const point = await phoneTapPoint(link);
      await page.touchscreen.tap(point.x, point.y);
      await expect(
        page.getByTestId(`ask-${ask.id}`).getByText(node, { exact: true })
      ).toBeVisible();
    }
  } finally {
    await reader.close();
  }
});

test("a source link opens an ancestor requirement beyond the first page", async ({ browser }) => {
  test.slow();
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "Paged source requirements" });
  const child = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "Check an inherited requirement",
  });
  const ask = await createAsk(parent.key, {
    question: "What requirements should the issue retain?",
  });
  await answerAsk(ask.id, {
    selected: [],
    text: "Retain every export requirement.",
    expected_edited_at: null,
  });
  const reader = await asUser(browser, "bob");
  try {
    const page = await reader.newPage();
    await page.goto(`/issues/${child.key}/verification`);
    const headers = { Origin: dashboardOrigin };
    const created: { address: string }[] = [];
    for (const [first, count] of [
      [1, 100],
      [101, 100],
      [201, 1],
    ] as const) {
      const result = await page.request.post(`/api/v2/issues/${parent.key}/node-operations`, {
        headers,
        data: {
          ops: Array.from({ length: count }, (_, index) => ({
            kind: "requirement",
            op: "create",
            text: `Retain export requirement ${first + index}`,
            under: `dispatch://${parent.key}/ask/${ask.id}`,
          })),
        },
      });
      expect(result.status(), await result.text()).toBe(200);
      const answer = (await result.json()) as { nodes: { address: string }[] };
      expect(answer.nodes).toHaveLength(count);
      created.push(...answer.nodes);
    }
    const firstPage = await authored(page, parent.key);
    expect(firstPage).toHaveLength(200);
    const source = created.find(({ address }) => !firstPage.some(({ ref }) => ref === address));
    if (source === undefined) throw new Error("the next page has no requirement");
    const target = source.address.split("/").at(-1);
    const check = await page.request.post(`/api/v2/issues/${child.key}/node-operations`, {
      headers,
      data: {
        ops: [
          {
            kind: "check",
            op: "create",
            text: "Verify the inherited requirement",
            under: source.address,
            serves: [source.address],
            fields: { negative_control: "Omit the inherited requirement from the export" },
          },
        ],
      },
    });
    expect(check.status(), await check.text()).toBe(200);
    await page.reload();
    await page.getByRole("link", { name: "Open source requirement" }).click();
    const row = page.locator(`[data-projected-authored-id="${target}"]`);
    await expect(row).toBeInViewport();
  } finally {
    await reader.close();
  }
});

test("selected option words author a check for an inherited requirement", async ({ browser }) => {
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "Parent of an authored check" });
  const child = await createIssue({
    project: "CORE",
    parent: parent.key,
    title: "Check the parent requirement",
  });
  const source = await createAsk(parent.key, { question: "What should the parent retain?" });
  await answerAsk(source.id, { selected: [], text: quote, expected_edited_at: null });
  const choose = await createAsk(child.key, {
    question: "Which action should be tested?",
    options: [{ label: quote }, { label: "Keep nine rows" }],
  });
  await answerAsk(choose.id, { selected: [quote], expected_edited_at: null });
  const writer = await asUser(browser, "alice");
  try {
    const page = await writer.newPage();
    await page.goto(`/issues/${child.key}/conversation`);
    const setup = await page.request.post(`/api/v2/issues/${parent.key}/node-operations`, {
      headers: { Origin: dashboardOrigin },
      data: {
        ops: [
          {
            op: "create",
            kind: "requirement",
            under: `dispatch://${parent.key}/ask/${source.id}`,
            text: "Keep the inherited row count",
          },
        ],
      },
    });
    expect(setup.status(), await setup.text()).toBe(200);
    const [requirement] = await authored(page, parent.key);
    if (requirement?.ref === undefined) throw new Error("the inherited requirement is missing");
    const option = answerOf(page, child.key, choose.id).and(
      page.locator("[data-conversation-answer-choice='0']")
    );
    await dragWords(page, option, 0);
    await page.getByRole("button", { name: "Make a check from these words" }).click();
    const checkName = "Count the inherited rows";
    await page.getByRole("textbox", { name: "Check", exact: true }).fill(checkName);
    const submit = page.getByRole("button", { name: "Create check" });
    await submit.click();
    expect(await authored(page, child.key)).toEqual([]);
    await page
      .getByRole("listbox", { name: "Requirements this check serves" })
      .selectOption(requirement.ref);
    await submit.click();
    expect(await authored(page, child.key)).toEqual([]);
    await page.getByRole("textbox", { name: "Negative control" }).fill("Add an eleventh row");
    await submit.click();
    await expect(page.locator("[data-authored-id]").filter({ hasText: checkName })).toBeVisible();
    const [check] = await authored(page, child.key);
    expect(check).toMatchObject({
      parent: { id: choose.id },
      serves: [requirement.ref],
      fields: { source_choice: "0", source_quote: quote, source_occurrence: "0" },
    });
    expect(Number(check?.fields?.source_to) - Number(check?.fields?.source_from)).toBe(
      quote.length
    );
  } finally {
    await writer.close();
  }
});
