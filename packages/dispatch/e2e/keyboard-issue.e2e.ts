/** @stack real writes a priority and a pin, then reloads; the server's refusal; asserts what was
 *  written */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getIssue,
} from "./api";
import { barAction, documentEditor, selectEditorText } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { focusThePage } from "./issue-page-g";
import { expectView, openView, viewPanel, viewTab } from "./issue-views";
import { onBody, openIssue } from "./keyboard-issue";
import { expect, type Page, type Request, test } from "./test";
import { commentBox } from "./undo-reading";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-keyboard-inbox" },
  as: "agent" as const,
};

function isPinWrite(request: Request): boolean {
  return request.method() === "PUT" && "pinned" in (request.postDataJSON() ?? {});
}

test("the issue scope reaches the header controls and the tab chords, and ? lists them under Issue", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyboard issue" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await openIssue(page, issue.key, "Keyboard issue");
    const header = page.getByTestId("issue-header");
    const priority = listTrigger(page, `Priority level of ${issue.key}`);
    const status = listTrigger(header, "Status");

    await page.keyboard.press("p");
    await expect(priority).toBeFocused();
    await focusThePage(page);
    await page.keyboard.press("s");
    await expect(status).toBeFocused();
    await focusThePage(page);

    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await page.keyboard.press("2");
    expect((await patch).postDataJSON()).toEqual({ priority: 2 });
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} P2`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });
    await focusThePage(page);

    const pinned = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
    );
    await page.keyboard.press("Shift+P");
    await expect(header.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    expect((await pinned).ok()).toBe(true);
    await focusThePage(page);

    await page.reload();
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} P2`);
    await expect(header.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    await focusThePage(page);

    await page.keyboard.press("l");
    await expect(page.getByRole("listbox", { name: "Labels options" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox", { name: "Labels options" })).toHaveCount(0);
    await focusThePage(page);

    await page.keyboard.press("e");
    const titleInput = page.getByLabel("Issue title");
    await expect(titleInput).toBeFocused();
    await page.keyboard.type("sp0");
    await expect(titleInput).toBeFocused();
    await expect(titleInput).toHaveValue(/sp0/);
    await page.keyboard.press("Escape");
    await expect(
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Keyboard issue" })
    ).toBeVisible();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        priority: 2,
        title: "Keyboard issue",
      });
    await focusThePage(page);

    await page.keyboard.press("t");
    const indicator = page.getByTestId("chord-indicator");
    await expect(indicator).toHaveText(/t/);
    await page.keyboard.press("c");
    await expect(indicator).toHaveCount(0);
    await expect(page.getByRole("dialog", { name: "Create issue" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/conversation$`));
    await page.screenshot({
      path: testInfo.outputPath(`issue-tab-conversation-${testInfo.project.name}.png`),
    });

    const tablist = page.getByRole("tablist", { name: "Issue detail" });
    const labels = await tablist.getByRole("tab").allTextContents();
    await page.keyboard.press("t");
    await page.keyboard.press("e");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/plan$`));
    await expectView(page, "Plan");
    await expect(tablist.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
    await expect(viewPanel(page, "Plan")).toBeVisible();
    await expect(page.getByRole("group", { exact: true, name: "View" })).toHaveCount(0);

    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog).toBeVisible();
    const issueSection = dialog.getByRole("region", { name: "Issue", exact: true });
    await expect(issueSection).toContainText("Set priority level P0–P3");
    await expect(issueSection).toContainText("Focus the status");
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: "Set priority level P0–P3" })
        .locator("kbd")
    ).toHaveText(["0", "3"]);
    const advertised = new Map<string, string[]>();
    for (const text of labels) {
      const name = text.replace(/\s+\d+$/, "");
      if (name === "Dashboard") continue;
      const entry = issueSection.getByRole("listitem").filter({ hasText: `${name} tab` });
      await expect(entry).toBeVisible();
      advertised.set(name, await entry.locator("kbd").allTextContents());
    }
    for (const name of ["Spec", "Verification", "Decisions", "Plan"]) {
      expect(advertised.has(name), `the ${name} tab's chord in the list`).toBe(true);
      await expect(
        issueSection.getByRole("listitem").filter({ hasText: `${name} view` })
      ).toHaveCount(0);
    }
    await expect(issueSection.getByRole("listitem").filter({ hasText: "Steps tab" })).toHaveCount(
      0
    );
    await page.screenshot({
      path: testInfo.outputPath(`issue-shortcut-help-${testInfo.project.name}.png`),
    });
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await focusThePage(page);
    for (const [name, keys] of advertised) {
      const [prefix, key] = keys;
      if (prefix !== "t" || !key) throw new Error(`Missing tab chord for ${name}`);
      await page.keyboard.press(prefix);
      await page.keyboard.press(key);
      await expect(tablist.getByRole("tab", { name, selected: true })).toBeVisible();
      await expect(page.getByRole("tabpanel", { name })).toBeVisible();
      await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/${name.toLowerCase()}$`));
    }
    await page.keyboard.press("t");
    await page.keyboard.press("p");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/plan$`));
    await expect(viewPanel(page, "Plan")).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue, the Priorities page and a project are each loaded and walked tab by tab.
test("on an issue, Priorities and a project, an arrow key, Home and End move the focus between the tabs and open none, Enter opens one, and the Tab key comes back to the open one", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Keyboard tabs" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const [name, address] of [
      ["Issue detail", `/issues/${key}/conversation`],
      ["Priorities page", "/priorities"],
      ["Project", "/projects/CORE/issues"],
    ] as const) {
      await page.goto(address);
      const tabs = page.getByRole("tablist", { exact: true, name }).getByRole("tab");
      const open = tabs.and(page.locator("[aria-selected=true]"));
      await expect(open).toHaveCount(1);
      const first = await open.evaluate((tab) =>
        [...(tab.parentElement?.children ?? [])].indexOf(tab)
      );
      const last = (await tabs.count()) - 1;
      const before = page.url();
      await open.focus();
      for (const [press, to] of [
        ["ArrowRight", first + 1],
        ["ArrowLeft", first],
        ["End", last],
        ["ArrowRight", 0],
        ["ArrowLeft", last],
        ["Home", 0],
      ] as const) {
        await page.keyboard.press(press);
        await expect(tabs.nth(to), `${press} on ${name}`).toBeFocused();
        await expect(tabs.nth(first), `${press} on ${name}`).toHaveAttribute(
          "aria-selected",
          "true"
        );
        expect(page.url(), `the address after ${press} on ${name}`).toBe(before);
      }
      await page.keyboard.press("End");
      await page.keyboard.press("Tab");
      await page.keyboard.press("Shift+Tab");
      await expect(tabs.nth(first), `Tab back to ${name}`).toBeFocused();
      await page.keyboard.press("ArrowRight");
      await page.keyboard.press("Enter");
      await expect(tabs.nth(first + 1), `Enter on ${name}`).toHaveAttribute(
        "aria-selected",
        "true"
      );
      await expect(tabs.nth(first + 1), `Enter on ${name}`).toBeFocused();
      expect(page.url(), `the address after Enter on ${name}`).not.toBe(before);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): thirty messages are written, and the conversation is read, left and read again.
test("a tab left by Enter is at the same scroll place when Enter opens it again, also after a press that ended outside a tab", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Keyboard tabs keep the place" });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(key, { body: `Existing message ${index}` }, session);
  }
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${key}/conversation`);
    await expect(page.getByText("Existing message 29")).toBeVisible();
    const tabs = page.getByRole("tablist", { exact: true, name: "Issue detail" });
    const conversation = tabs.getByRole("tab", { name: "Conversation" });
    const next = tabs.getByRole("tab", { exact: true, name: "Spec" });
    const scrolled = () => page.evaluate(() => window.scrollY);
    for (const [place, pressed] of [
      [90, false],
      [60, true],
    ] as const) {
      if (pressed) {
        await page.evaluate(() => window.scrollTo(0, 0));
        await next.hover();
        await page.mouse.down();
        await page.mouse.move(4, 4);
        await page.mouse.up();
      }
      await conversation.focus();
      await page.evaluate((to) => window.scrollTo(0, to), place);
      await expect.poll(scrolled).toBe(place);
      await page.keyboard.press("ArrowRight");
      await expect(next).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(next).toHaveAttribute("aria-selected", "true");
      await page.keyboard.press("ArrowLeft");
      await page.keyboard.press("Enter");
      await expect(conversation).toHaveAttribute("aria-selected", "true");
      await expect.poll(scrolled, `the place, pressed outside first: ${pressed}`).toBe(place);
    }
  } finally {
    await context.close();
  }
});

/** An issue whose spec is 60 lines long with the requirement r1 after them. */
async function longSpecIssue(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const lines = Array.from({ length: 60 }, (_, at) => `Line ${at + 1} of the spec.`);
  const { key } = await createIssue({
    project: "CORE",
    spec: `${lines.join("\n\n")}\n\n:::requirement{#r1}\nThe log keeps each write.\n:::\n`,
    title: "Press the open tab",
  });
  return key;
}

/** Writes an unsent comment in Conversation, then loads the spec's first version at r1. */
async function specVersionAtBlock(page: Page, key: string): Promise<string> {
  await page.goto(`/issues/${key}/conversation`);
  await commentBox(page).fill("An unsent thought.");
  const address = `/issues/${key}/artifacts/spec?v=1#b-r1`;
  await page.goto(address);
  await expectView(page, "Spec");
  await expect(viewPanel(page, "Spec").getByTestId("version-view")).toContainText(
    "Line 60 of the spec."
  );
  return address;
}

/** The address, the steps of the history and the place read, once two frames read the same. */
async function settledPlace(page: Page): Promise<{ address: string; steps: number; y: number }> {
  const read = () =>
    page.evaluate(() => ({
      address: location.pathname + location.search + location.hash,
      steps: history.length,
      y: Math.round(window.scrollY),
    }));
  let now = await read();
  await expect(async () => {
    now = await read();
    await nextFrames(page);
    expect(await read()).toEqual(now);
  }).toPass();
  return now;
}

async function backToTheDraft(page: Page, key: string): Promise<void> {
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation$`));
  await expectView(page, "Conversation");
  await expect(commentBox(page)).toHaveValue("An unsent thought.");
}

// SLOW(>=2s): a long spec, an unsent comment, a load of the spec's first version at a block, a
// press, a chord and Back.
test("a press or the chord on the open Spec tab changes nothing: its address with the version and the block, the place read, the page Back goes to and the unsent comment stay", async ({
  browser,
}) => {
  const key = await longSpecIssue();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 800 });
    const address = await specVersionAtBlock(page, key);
    await page.evaluate(() => window.scrollTo(0, 400));
    const before = await settledPlace(page);
    expect(before.address).toBe(address);
    expect(before.y, "the page is scrolled").toBeGreaterThan(0);

    await viewTab(page, "Spec").dispatchEvent("click");
    expect(await settledPlace(page), "after a press on the open Spec tab").toEqual(before);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    expect(await settledPlace(page), "after t s on the open Spec tab").toEqual(before);
    await backToTheDraft(page, key);
  } finally {
    await context.close();
  }
});

for (const { hasTouch, width } of [
  { hasTouch: true, width: 390 },
  { hasTouch: false, width: 1280 },
] as const) {
  const press = hasTouch ? "tap" : "mouse click";
  // SLOW(>=2s): a long spec, an unsent comment, a load of the spec's first version at a block, a
  // real press and Back.
  test(`at ${width} px a ${press} on the open Spec tab, with its pointer down and up, changes nothing: the address keeps the version and the block, the history its steps, and Back goes to Conversation with the unsent comment`, async ({
    browser,
  }) => {
    const key = await longSpecIssue();
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 800, width } });
    try {
      const page = await context.newPage();
      const address = await specVersionAtBlock(page, key);
      const tab = viewTab(page, "Spec");
      await tab.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
      await expect(tab).toBeInViewport();
      const before = await settledPlace(page);
      expect(before.address).toBe(address);

      if (hasTouch) await tab.tap();
      else await tab.click();
      expect(await settledPlace(page), `after a ${press} on the open Spec tab`).toEqual(before);
      await expectView(page, "Spec");
      await backToTheDraft(page, key);
    } finally {
      await context.close();
    }
  });
}

for (const { hasTouch, width } of [
  { hasTouch: true, width: 390 },
  { hasTouch: false, width: 1280 },
] as const) {
  const press = hasTouch ? "tap" : "mouse click";
  // SLOW(>=2s): a long document opened at a version and a block, a thread, an unsent comment,
  // four presses on each open tab, and Back.
  test(`at ${width} px a ${press}, Enter, Space and the chord on the open Artifacts or Threads tab change nothing: the opened document at its version and block or the opened thread, the history and the place read stay${hasTouch ? ", the thread's own back button leads to its list" : ""}, and Back goes to Conversation with the unsent comment`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: "Stay on the opened item" });
    const lines = Array.from({ length: 60 }, (_, at) => `Line ${at + 1} of the notes.`);
    const { artifact } = await createIssueArtifact(key, {
      content: `${lines.join("\n\n")}\n\n:::ask{#which urgency="med" multiple="false"}\nWhich log?\n\n- The old log\n- The new log\n:::\n`,
      name: "notes.md",
    });
    const thread = await createComment(key, { body: "A thread to keep open." });
    const list = `${buildIssuePath({ key, kind: "threads" })}?threads=1`;
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 844, width } });
    try {
      const page = await context.newPage();
      const threadBack = page.getByRole("button", { name: "Back to the issue's threads" });
      for (const { drawn, letter, opened, tab } of [
        {
          drawn: documentEditor(page).getByText("Which log?"),
          letter: "a",
          opened: `/issues/${key}/artifacts/${artifact.slug}?v=1#b-which`,
          tab: /^Artifacts/u,
        },
        {
          // On a phone the thread stands alone under its back button; on a wide page it stands
          // beside the list, after its row.
          drawn: hasTouch ? threadBack : page.getByText("A thread to keep open.").last(),
          letter: "t",
          opened: `${buildIssuePath({ key, kind: "threads", record: thread.id })}?threads=1`,
          tab: /^Threads/u,
        },
      ]) {
        await page.goto(`/issues/${key}/conversation`);
        await commentBox(page).fill("An unsent thought.");
        await page.goto(opened);
        const open = page.getByRole("tab", { name: tab });
        await expect(open).toHaveAttribute("aria-selected", "true");
        // The opened item, once drawn, puts itself in sight; the reading starts after that.
        await expect(drawn).toBeVisible();
        await open.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
        const before = await settledPlace(page);
        expect(before.address).toBe(opened);

        if (hasTouch) await open.tap();
        else await open.click();
        expect(await settledPlace(page), `a ${press} at ${opened}`).toEqual(before);
        for (const pressed of ["Enter", "Space"]) {
          await open.focus();
          await page.keyboard.press(pressed);
          expect(await settledPlace(page), `${pressed} at ${opened}`).toEqual(before);
        }
        await focusThePage(page);
        await page.keyboard.press("t");
        await page.keyboard.press(letter);
        expect(await settledPlace(page), `t ${letter} at ${opened}`).toEqual(before);
        if (hasTouch && letter === "t") {
          // On a phone its own back button leads to the list, in the thread's place in the
          // history.
          await threadBack.tap();
          await expect(page).toHaveURL(list);
        }
        await backToTheDraft(page, key);
      }
    } finally {
      await context.close();
    }
  });
}

test("a priority the server refuses shows the header's own failure, whether the digit key or the picker sent it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refused priority" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      await route.fulfill({
        body: JSON.stringify({ code: "ISSUE_INPUT", error: "Dispatch refused the priority" }),
        contentType: "application/json",
        status: 400,
      });
    });
    await openIssue(page, issue.key, "Refused priority");
    const header = page.getByTestId("issue-header");

    await page.keyboard.press("2");
    const failure = header.getByRole("alert").filter({ hasText: "Dispatch refused the priority" });
    await expect(failure).toBeVisible();
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    const priority = listTrigger(header, `Priority level of ${issue.key}`);
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} No priority level`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });

    await pickFromList(priority, "P3");
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} No priority level`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
  } finally {
    await context.close();
  }
});

test("Escape leaves a focused header list's trigger, so the next chord is a chord and opens no list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Type-ahead" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await openIssue(page, issue.key, "Type-ahead");
    const patched: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") {
        patched.push(new URL(request.url()).pathname);
      }
    });

    for (const [key, control] of [
      ["s", listTrigger(page.getByTestId("issue-header"), "Status")],
      ["p", listTrigger(page, `Priority level of ${issue.key}`)],
    ] as const) {
      await page.keyboard.press(key);
      await expect(control).toBeFocused();
      await page.keyboard.press("Escape");
      await expect.poll(() => onBody(page)).toBe(true);
      await page.keyboard.press("t");
      await expect(page.getByTestId("chord-indicator")).toHaveText(/t/);
      await page.keyboard.press("c");
      await expectView(page, "Conversation");
      await openView(page, "Spec");
      await focusThePage(page);
    }

    expect(patched).toEqual([]);
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        priority: null,
        status: "triage",
      });
  } finally {
    await context.close();
  }
});
test.describe("issue page", () => {
  test("a digit on an ask's option writes no priority, while the same digit on the page does", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Priority and options" });
    await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way?" },
      session
    );
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 900 });
      await page.goto(`/issues/${issue.key}`);
      await expect(
        page
          .getByTestId("issue-header")
          .getByRole("heading", { level: 1, name: "Priority and options" })
      ).toBeVisible();

      let patched = 0;
      await page.route(`**/api/v1/issues/${issue.key}`, (route) => {
        if (route.request().method() === "PATCH") patched += 1;
        return route.fallback();
      });

      const hold = page.getByRole("radio", { name: "Hold" });
      await hold.click();
      await expect(hold).toBeFocused();
      await page.keyboard.press("2");
      await page.evaluate(() => fetch("/api/v1/auth/whoami").then(({ status }) => status));
      expect(patched).toBe(0);
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });

      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      const patch = page.waitForRequest(
        (request) =>
          request.method() === "PATCH" &&
          new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
      );
      await page.keyboard.press("2");
      expect((await patch).postDataJSON()).toEqual({ priority: 2 });
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });

      let pinned = 0;
      await page.route(`**/api/v1/me/issues/${issue.key}/state`, (route) => {
        if (isPinWrite(route.request())) pinned += 1;
        return route.fallback();
      });
      await hold.click();
      await expect(hold).toBeFocused();
      await page.keyboard.press("Shift+P");
      await page.evaluate(() => fetch("/api/v1/auth/whoami").then(({ status }) => status));
      expect(pinned).toBe(0);
      await expect(page.getByRole("button", { name: "Pin issue" })).toBeVisible();

      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("Shift+P");
      await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
      await expect.poll(() => pinned).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("a digit on a page checkbox writes no priority, and neither does Shift+P", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "Composer and priority",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 900 });
      await page.goto(`/issues/${issue.key}/spec`);
      await selectEditorText(page, "brown");
      await barAction(page, "Ask");
      const multiple = page
        .getByRole("form", { name: "Comment composer" })
        .getByLabel("Allow multiple");
      await expect(multiple).toBeVisible();

      let patched = 0;
      await page.route(`**/api/v1/issues/${issue.key}`, (route) => {
        if (route.request().method() === "PATCH") patched += 1;
        return route.fallback();
      });
      let pinned = 0;
      await page.route(`**/api/v1/me/issues/${issue.key}/state`, (route) => {
        if (isPinWrite(route.request())) pinned += 1;
        return route.fallback();
      });

      await multiple.focus();
      await expect(multiple).toBeFocused();
      await page.keyboard.press("1");
      await page.keyboard.press("Shift+P");
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
      await expect(page.getByRole("button", { name: "Pin issue" })).toBeVisible();
      expect({ patched, pinned }).toEqual({ patched: 0, pinned: 0 });

      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("1");
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 1 });
      await page.keyboard.press("Shift+P");
      await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    } finally {
      await context.close();
    }
  });

  test("a create dialog closed after the reader scrolled leaves the page where they scrolled it", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Scrolled under the dialog" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 400 });
      await openIssue(page, issue.key, "Scrolled under the dialog");
      const opener = page
        .getByTestId("issue-header")
        .getByRole("button", { includeHidden: true, name: "Pin issue" });
      await opener.focus();

      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      await expect(dialog.getByRole("textbox", { name: "Title" })).toBeFocused();
      await expect
        .poll(
          () =>
            opener.evaluate((element) => {
              window.scrollTo(0, document.documentElement.scrollHeight);
              return element.getBoundingClientRect().bottom;
            }),
          { message: "the page did not scroll the opener out of view" }
        )
        .toBeLessThan(0);
      const from = await page.evaluate(() => window.scrollY);

      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
      await nextFrames(page);
      expect(await page.evaluate(() => window.scrollY), "the close scrolled the page").toBe(from);
    } finally {
      await context.close();
    }
  });
});
