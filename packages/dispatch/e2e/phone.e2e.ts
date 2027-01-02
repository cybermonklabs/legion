/** @stack real the trap is asserted while a send is out; asserts the project document's live editor
 *  content */
import { setLiveSessions } from "./agents";

import {
  createArtifactAsk,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  editArtifact,
  getAsk,
  patchIssue,
  putIssueState,
} from "./api";
import { setDefaultFont } from "./default-font";
import { holdRequests } from "./doc-links-network";
import {
  actionBar,
  barAction,
  composer,
  connectedDot,
  documentEditor,
  marginCard,
  needsYouCards,
  openedTurnThread,
  selectEditorText,
} from "./editor";
import { askCard, inboxList } from "./inbox-pane";
import { openIssueDetails } from "./issue-details";
import { expectView, viewPanel } from "./issue-views";
import { distinctKeys, watchWrites } from "./keyed-writes";
import { expectConsecutiveLinksClear } from "./layout";
import { refPicker } from "./ref-picker";
import { insertExternalLink } from "./seed";
import { navigateInApp, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-phone" },
  as: "agent" as const,
};
const initialMarkdown =
  "The quick brown fox jumps over the lazy dog\n\n" +
  "| One | Two | Three | Four | Five | Six |\n" +
  "| --- | --- | --- | --- | --- | --- |\n" +
  "| 1 | 2 | 3 | 4 | 5 | 6 |";
const pinnedMessage = "Pin me before you forget";

function turn(page: Page, text: string) {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li", { hasText: text });
}

async function activeElementInside(page: Page, selector: string): Promise<boolean> {
  return page.evaluate((sel) => {
    const container = document.querySelector(sel);
    return container?.contains(document.activeElement) ?? false;
  }, selector);
}

async function assertTabTrapped(page: Page, selector: string): Promise<void> {
  for (let index = 0; index < 8; index += 1) {
    await page.keyboard.press("Tab");
    expect(await activeElementInside(page, selector)).toBe(true);
  }
  for (let index = 0; index < 8; index += 1) {
    await page.keyboard.press("Shift+Tab");
    expect(await activeElementInside(page, selector)).toBe(true);
  }
}

// SLOW(>=2s): two focus traps of 32 presses each, every one read back from the page, on an
// If this test fails because it is brittle, delete it.
test("the phone shell traps focus, dismisses on Escape at the right nesting level, never wraps a key, and renders a pinned event's own description @phone", async ({
  browser,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Cache invalidation issue with a long descriptive title",
  });
  await createMessage(issue.key, { body: pinnedMessage }, session);
  await putIssueState(issue.key, { pinned: true });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();

    if (isPhone) {
      await page.goto("/");
      const menuButton = page.getByRole("button", { name: "Open navigation" });
      await menuButton.click();
      const closeButton = page.getByRole("button", { name: "Close navigation" });
      await expect(closeButton).toBeFocused();
      await assertTabTrapped(page, '[aria-label="Navigation"]');

      const keySpan = page
        .getByRole("dialog", { name: "Navigation" })
        .getByText(issue.key, { exact: true });
      const [keyBox, lineHeight] = await Promise.all([
        keySpan.boundingBox(),
        keySpan.evaluate((element) => Number.parseFloat(getComputedStyle(element).lineHeight)),
      ]);
      expect(keyBox?.height ?? Number.POSITIVE_INFINITY).toBeLessThan(lineHeight * 1.5);

      await page.keyboard.press("Escape");
      await expect(closeButton).toBeHidden();
      await expect(menuButton).toBeFocused();
    }
    const openAsk = await createAsk(
      issue.key,
      { question: "Is this landing view ready?" },
      session
    );

    if (isPhone) {
      await navigateInApp(page, `/issues/${issue.key}`);
    } else {
      await page.goto(`/issues/${issue.key}`);
    }
    await expectView(page, "Spec");
    if (isPhone) {
      const reviewToggle = page.getByRole("button", { name: "Open review panel (1 open ask)" });
      await expect(reviewToggle).toBeVisible();
      await reviewToggle.click();
      const askCard = needsYouCards(page).getByTestId(`ask-${openAsk.id}`);
      await askCard.getByLabel("Your answer").fill("Yes.");
      await askCard.getByRole("button", { exact: true, name: "Answer" }).click();
      await expect
        .poll(() => getAsk(openAsk.id))
        .toMatchObject({
          ask: { answer: { text: "Yes.", user: "alice" }, state: "answered" },
        });
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
      ).toBe(true);
      await page.getByRole("button", { name: /Close review panel/ }).click();
    }
    await expect(viewPanel(page, "Spec").getByRole("article")).toContainText(
      "The quick brown fox jumps over the lazy dog"
    );
    await expect(documentEditor(page).locator("table")).toBeVisible();

    await selectEditorText(page, "brown");
    if (isPhone) {
      for (const button of await actionBar(page).getByRole("button").all()) {
        const box = await button.boundingBox();
        expect(box?.height ?? 0).toBeGreaterThanOrEqual(44);
        expect(box?.width ?? 0).toBeGreaterThanOrEqual(44);
      }
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
      ).toBe(true);
    }
    await barAction(page, "Comment");
    const commentComposer = page.getByRole("form", { name: "Comment composer" });
    const commentBody = commentComposer.getByLabel("Comment");
    await expect(commentBody).toBeFocused();

    if (isPhone) {
      await assertTabTrapped(page, '[data-testid="margin-sheet"]');
      await commentBody.focus();
    }

    await commentBody.fill("why?");
    await commentBody.press("Escape");
    await expect(page.getByText("Discard draft?")).toBeVisible();
    await expect(commentComposer).toBeVisible();
    await commentBody.press("Escape");
    await expect(commentComposer).toHaveCount(0);
    if (isPhone) {
      await expect(page.getByRole("button", { name: /Close review panel/ })).toBeVisible();
      await page.getByRole("button", { name: /Close review panel/ }).click();
    }

    await page.getByRole("tab", { name: "Conversation" }).click();
    const pinnedTurn = turn(page, pinnedMessage);
    await pinnedTurn.hover();
    await pinnedTurn.getByRole("button", { exact: true, name: "Pin" }).click();
    if (isPhone) {
      await page.getByRole("button", { name: /Open review panel/ }).click();
    }
    await page.getByRole("tab", { name: "Pinned" }).click();
    const margin = page.getByTestId("margin-sheet");
    await expect(margin.getByText(pinnedMessage)).toBeVisible();
    await expect(margin.getByText(/^Event \d+$/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a phone thread trap keeps Tab inside the sheet while the composer holds a send @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Held composer focus trap",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/issues/${issue.key}`);
    await selectEditorText(page, "brown");
    await barAction(page, "Comment");
    const sheet = page.getByTestId("margin-sheet");
    const form = sheet.getByRole("form", { name: "Comment composer" });
    const body = form.getByLabel("Comment");
    const refuse = await refusePosts(page, "**/api/v1/issues/*/comments");
    const sends = watchWrites(page, "POST", `/api/v1/issues/${issue.key}/comments`);
    await body.fill("Keep this draft");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    const send = form.getByRole("button", { exact: true, name: "Sending…" });
    await expect(body).toBeDisabled();
    await expect(body).toHaveAttribute("aria-disabled", "true");
    await expect(send).toHaveAttribute("aria-disabled", "true");
    await expect(form.locator(":disabled")).toHaveCount(0);

    const start = await sheet.evaluate((container) => {
      const controls = [
        ...container.querySelectorAll<HTMLElement>(
          'a[href], button, textarea, input, select, [tabindex]:not([tabindex="-1"])'
        ),
      ].filter((control) => !control.matches(":disabled"));
      const last = controls.at(-1);
      if (last === undefined) throw new Error("expected a focus target");
      last.focus();
      return { focused: document.activeElement === last, stops: controls.length };
    });
    expect(start.focused, "the sheet's last control did not take the focus").toBe(true);
    const reached: string[] = [];
    for (let press = 0; press <= start.stops; press += 1) {
      await page.keyboard.press("Tab");
      reached.push(
        await sheet.evaluate((container) => {
          const active = document.activeElement;
          if (!(active instanceof HTMLElement) || !container.contains(active)) {
            return "outside the sheet";
          }
          const label =
            active instanceof HTMLTextAreaElement
              ? active.labels[0]?.textContent?.trim()
              : undefined;
          const name =
            active.getAttribute("aria-label") ?? label ?? active.textContent?.trim() ?? "";
          return `${active.localName} ${name}`;
        })
      );
    }
    expect(
      reached.filter((stop) => stop === "outside the sheet"),
      `Tab left the sheet: ${reached.join("; ")}`
    ).toEqual([]);
    expect(
      reached,
      `Tab did not stop on the held body and the held Send: ${reached.join("; ")}`
    ).toEqual(expect.arrayContaining(["textarea Comment", "button Sending…"]));

    await send.focus();
    await expect(send).toBeFocused();
    await page.keyboard.press("Enter");
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    expect(distinctKeys(sends), "Enter on the held Send sent the comment again").toEqual([
      expect.any(String),
    ]);
    await expect(body).toHaveValue("Keep this draft");
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a phone sheet trap wraps Shift+Tab from its first control to its last while the composer holds a send @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Held composer reverse focus trap",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/issues/${issue.key}`);
    await selectEditorText(page, "brown");
    await barAction(page, "Comment");
    const sheet = page.getByTestId("margin-sheet");
    const form = sheet.getByRole("form", { name: "Comment composer" });
    const body = form.getByLabel("Comment");
    const refuse = await refusePosts(page, "**/api/v1/issues/*/comments");
    await body.fill("Keep this draft");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(body).toBeDisabled();

    const startedOnFirst = await sheet.evaluate((container) => {
      const enabled = [
        ...container.querySelectorAll<HTMLElement>(
          'a[href], button, textarea, input, select, [tabindex]:not([tabindex="-1"])'
        ),
      ].filter((control) => !control.matches(":disabled") && control.getClientRects().length > 0);
      const first = enabled[0];
      const last = enabled.at(-1);
      if (first === undefined || last === undefined || first === last)
        throw new Error("expected two enabled focus targets");
      last.dataset.e2eLastControl = "";
      first.focus();
      return document.activeElement === first;
    });
    expect(startedOnFirst).toBe(true);
    await page.keyboard.press("Shift+Tab");
    expect(
      await page.evaluate(
        () => document.activeElement?.hasAttribute("data-e2e-last-control") ?? false
      )
    ).toBe(true);
    await expect(body).toHaveValue("Keep this draft");
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(body).toHaveValue("Keep this draft");
  } finally {
    await alice.close();
  }
});

type BarAndSheetEdges = { barBottom: number; sheetTop: number };

async function barAndSheetEdges(page: Page): Promise<BarAndSheetEdges> {
  const bar = await actionBar(page).boundingBox();
  const sheet = await page.getByTestId("margin-sheet").boundingBox();
  if (bar === null || sheet === null) throw new Error("expected the bar and the sheet on screen");
  return { barBottom: bar.y + bar.height, sheetTop: sheet.y };
}

function growTheSheetAndReadTheEdges(page: Page, height: number): Promise<BarAndSheetEdges> {
  return page.getByTestId("margin-sheet").evaluate(
    (sheet, grow) =>
      new Promise<BarAndSheetEdges>((resolve, reject) => {
        const reading = new ResizeObserver(() => {
          reading.disconnect();
          const bar = document.querySelector(".dispatch-action-bar");
          if (bar === null || !bar.checkVisibility()) {
            reject(new Error("the selection bar is not on screen"));
            return;
          }
          resolve({
            barBottom: bar.getBoundingClientRect().bottom,
            sheetTop: sheet.getBoundingClientRect().top,
          });
        });
        reading.observe(sheet);
        const block = document.createElement("div");
        block.style.height = `${grow}px`;
        sheet.append(block);
      }),
    height
  );
}

// SLOW(>=2s): it seeds an issue with a spec, signs in, loads the issue at 390 px, opens the review
// If this test fails because it is brittle, delete it.
test("on a phone the selection bar stays above an open review panel that grows @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "A bar above a growing sheet",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/issues/${issue.key}`);
    const sheet = page.getByTestId("margin-sheet");
    await sheet.getByRole("button", { name: /Open review panel/ }).click();
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await selectEditorText(page, "brown", { behindDialog: true });
    await expect(actionBar(page)).toBeVisible();
    const before = await barAndSheetEdges(page);
    expect(before.barBottom).toBeLessThanOrEqual(before.sheetTop + 0.5);

    const after = await growTheSheetAndReadTheEdges(page, 240);
    expect(after.sheetTop).toBeLessThan(before.sheetTop - 100);
    expect(after.barBottom).toBeLessThanOrEqual(after.sheetTop + 0.5);
  } finally {
    await alice.close();
  }
});

const phoneScreens = [
  { height: 342, width: 750 },
  { height: 839, width: 412 },
  { height: 640, width: 360 },
  { height: 568, width: 320 },
  { height: 664, width: 390 },
];
const everyButton = ["Comment", "Suggest", "Ask", "Define", "Quote reply"];

function readTheBar(page: Page) {
  return page.getByTestId("margin-sheet").evaluate((sheet) => {
    const bar = document.querySelector(".dispatch-action-bar");
    if (bar === null) throw new Error("the page holds no selection bar");
    const over = bar.getBoundingClientRect();
    const names = (elements: Element[]) =>
      elements.map((element) => element.ariaLabel ?? element.firstChild?.textContent ?? "");
    const shown = (within: Element, selector: string) =>
      [...within.querySelectorAll(selector)].filter((element) => element.checkVisibility());
    const buttons = shown(bar, "button");
    const controls = shown(sheet, "a, button, input, textarea, [contenteditable], [tabindex]");
    return {
      buttons: names(buttons),
      coveredInThePanel: names(
        controls.filter((control) => {
          const box = control.getBoundingClientRect();
          return (
            box.top < over.bottom &&
            box.bottom > over.top &&
            box.left < over.right &&
            box.right > over.left
          );
        })
      ),
      outOfReach: names(
        buttons.filter((button) => {
          const { bottom, left, right, top } = button.getBoundingClientRect();
          const inside = top >= 0 && left >= 0 && right <= innerWidth && bottom <= innerHeight;
          const drawn = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
          return !inside || !button.contains(drawn);
        })
      ),
    };
  });
}

async function openOnAPhone(page: Page, title: string): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title });
  await page.goto(`/issues/${issue.key}`);
  return page.getByTestId("margin-sheet");
}

// SLOW(>=2s): it seeds an issue with a spec, signs in and reads the bar on five screens.
test("on a phone every button of the selection bar is in the window, the bar leaves the closed review panel free, and a tap on Comment opens the composer @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const sheet = await openOnAPhone(page, "A bar with the review panel closed");
    await selectEditorText(page, "brown");
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    for (const screen of phoneScreens) {
      await page.setViewportSize(screen);
      await expect
        .poll(() => readTheBar(page), { message: `${screen.width} x ${screen.height}` })
        .toEqual({ buttons: everyButton, coveredInThePanel: [], outOfReach: [] });
    }
    const lines = await actionBar(page)
      .getByRole("button")
      .evaluateAll(
        (buttons) =>
          new Set(buttons.map((button) => Math.round(button.getBoundingClientRect().top))).size
      );
    expect(lines, "the lines of the bar at 390 px").toBe(2);
    await actionBar(page).getByRole("button", { exact: true, name: "Comment" }).tap();
    await expect(composer(page)).toBeInViewport();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue with a spec, signs in and reads the bar over a full panel.
test("on a phone a full review panel leaves every button of the selection bar in the window, and the bar leaves every control of the panel free @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const sheet = await openOnAPhone(page, "A bar over a full review panel");
    await sheet.getByRole("button", { name: /Open review panel/ }).click();
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await selectEditorText(page, "brown", { behindDialog: true });
    await growTheSheetAndReadTheEdges(page, 1000);
    for (const screen of phoneScreens) {
      await page.setViewportSize(screen);
      await expect
        .poll(async () => ((await sheet.boundingBox())?.height ?? 0) / screen.height)
        .toBeCloseTo(0.85, 2);
      await expect
        .poll(() => readTheBar(page), { message: `${screen.width} x ${screen.height}` })
        .toEqual({ buttons: everyButton, coveredInThePanel: [], outOfReach: [] });
    }
    for (const small of [true, false]) {
      await sheet.evaluate((element, hidden) => {
        element.lastElementChild?.toggleAttribute("hidden", hidden);
      }, small);
      await expect
        .poll(async () => ((await sheet.boundingBox())?.height ?? 0) < 500, {
          message: `the panel is ${small ? "small" : "full again"}`,
        })
        .toBe(small);
      await expect
        .poll(() => readTheBar(page), { message: `over the ${small ? "small" : "full"} panel` })
        .toEqual({ buttons: everyButton, coveredInThePanel: [], outOfReach: [] });
    }
    await actionBar(page)
      .getByRole("button", { exact: true, includeHidden: true, name: "Comment" })
      .tap();
    await expect(composer(page)).toBeInViewport();

    await page.setViewportSize({ height: 568, width: 320 });
    await selectEditorText(page, "lazy", { behindDialog: true });
    await expect.poll(() => readTheBar(page)).toMatchObject({ outOfReach: [] });
    await sheet
      .getByRole("button", { name: /Close review panel/ })
      .tap({ position: { x: 130, y: 2 } });
    await expect(sheet).toHaveAttribute("data-expanded", "false");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it opens the spec once for each of the four buttons.
test("on a phone a tap on each button of the selection bar acts, also where the browser takes the focus from the editor first, as Safari on an iPhone does @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openOnAPhone(page, "A bar pressed by touch");
    await page.addInitScript(() => {
      window.addEventListener(
        "pointerdown",
        (event) => {
          event.preventDefault = () => {};
        },
        { capture: true }
      );
      window.addEventListener("mousedown", (event) => {
        if (event.defaultPrevented) return;
        event.preventDefault();
        if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      });
    });
    const opens = {
      Ask: composer(page),
      Comment: composer(page),
      Define: page.locator("[data-define-popover]"),
      Suggest: composer(page),
    };
    for (const [name, opened] of Object.entries(opens)) {
      await test.step(name, async () => {
        await page.reload();
        await selectEditorText(page, "brown");
        await expect(opened).toHaveCount(0);
        await actionBar(page).getByRole("button", { exact: true, name }).tap();
        await expect(opened).toBeInViewport();
        await expect(actionBar(page)).toBeHidden();
      });
    }
  } finally {
    await alice.close();
  }
});

const tasksUnderTheBar = [
  ...Array.from({ length: 8 }, (_, at) => `Lead paragraph ${at + 1} above the tasks`),
  "- [ ] Rope task words\n- [ ] Sail task words",
  ...Array.from({ length: 14 }, (_, at) => `Filler paragraph ${at + 1} below the tasks`),
].join("\n\n");

function readOverTheBar(row: Locator) {
  return row.evaluate((item) => {
    const bar = document.querySelector(".dispatch-action-bar");
    const handle = document.querySelector(
      '.proof-outline-controls button[aria-label="Move block"]'
    );
    const box = item.querySelector(':scope > input[data-task-checkbox="true"]');
    if (bar === null || handle === null || box === null)
      return "the bar, handle or task box is missing";
    const over = bar.getBoundingClientRect();
    const drawnAt = (part: Element) => {
      const at = part.getBoundingClientRect();
      const left = Math.max(at.left, over.left);
      const right = Math.min(at.right, over.right);
      const top = Math.max(at.top, over.top);
      const bottom = Math.min(at.bottom, over.bottom);
      if (left >= right || top >= bottom) return "apart from the bar";
      const drawn = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
      return bar.contains(drawn) ? "the bar" : (drawn?.ariaLabel ?? drawn?.localName ?? "nothing");
    };
    return { box: drawnAt(box), handle: drawnAt(handle) };
  });
}

// SLOW(>=2s): it seeds an issue with tasks, signs in, and scrolls a task row under the bar.
test("on a phone every button of the selection bar stays above the row under it, its handle and its task box, and a tap there leaves the task as it was @phone @phone-only", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: tasksUnderTheBar,
      title: "Tasks under the bar",
    });
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("Filler paragraph 14 below the tasks");
    await expect(connectedDot(page)).toHaveText("connected");
    const row = editor.locator("li", { hasText: "Rope task words" });
    const box = row.locator(':scope > input[data-task-checkbox="true"]');
    await selectEditorText(page, "Rope");
    await expect(actionBar(page)).toHaveAttribute("data-touch", "true");
    await expect(page.getByRole("button", { exact: true, name: "Move block" })).toBeVisible();
    await row.evaluate((item) => {
      const bar = document.querySelector(".dispatch-action-bar")?.getBoundingClientRect();
      if (bar === undefined) throw new Error("the page holds no selection bar");
      let scroller = item.parentElement;
      while (scroller !== null && scroller.scrollHeight <= scroller.clientHeight + 1)
        scroller = scroller.parentElement;
      const mark = item.getBoundingClientRect().top + 12;
      (scroller ?? document.scrollingElement)?.scrollBy(0, mark - (bar.top + bar.height / 2));
    });
    await expect.poll(() => readOverTheBar(row)).toEqual({ box: "the bar", handle: "the bar" });
    const point = await box.evaluate((input) => {
      const at = input.getBoundingClientRect();
      return { x: at.left + at.width / 2, y: at.top + at.height / 2 };
    });
    await page.touchscreen.tap(point.x, point.y);
    await expect(box).not.toBeChecked();
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a phone can open a project document's Comments margin sheet @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: "# Design notes\\n\\nProject document body.",
    name: "Design notes",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/design-notes");
    await expect(documentEditor(page)).toContainText("Project document body.");
    await expect(connectedDot(page)).toHaveText("connected");
    await page.getByRole("button", { name: /Open review panel/ }).click();
    await expect(page.getByRole("tab", { name: "Comments" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Pinned" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twelve comments seeded, and a thread opened and closed twice.
test("on a phone, closing a thread gives the focus back to the card that opened it, in sight @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const words = Array.from({ length: 12 }, (_, index) => `word${index + 1}`);
  const issue = await createIssue({
    project: "CORE",
    spec: words.map((word) => `Here is ${word} alone.`).join("\n\n"),
    title: "Thread opened from its card",
  });
  const comments: string[] = [];
  for (const word of words) {
    const comment = await createComment(issue.key, {
      anchor: { artifact: "spec", quote: `${word} alone` },
      body: `About ${word}`,
    });
    comments.push(comment.id);
  }
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await page.getByRole("button", { name: /^Open review panel/ }).tap();
    const card = marginCard(page, comments.at(-1) ?? "").getByRole("button", { expanded: false });
    const thread = page.getByRole("dialog", { name: "Thread" });
    for (const close of ["Back", "Escape"]) {
      await card.tap();
      await expect(thread.getByRole("textbox", { name: "Reply" })).toBeFocused();
      if (close === "Back") await thread.getByRole("button", { name: "Back" }).tap();
      else await page.keyboard.press("Escape");
      await expect(thread).toHaveCount(0);
      await expect(card, `${close} lost the card`).toBeFocused();
      await expect(card, `${close} left the card out of sight`).toBeInViewport({ ratio: 1 });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a comment seeded, its thread opened, resolved and reopened.
test("on a phone, Resolve and Reopen in a document's thread keep the focus in it @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The quick brown fox waits here.",
    title: "Thread reopened on a phone",
  });
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown fox" },
    body: "On the fox",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await page.getByRole("button", { name: /^Open review panel/ }).tap();
    await marginCard(page, comment.id).getByRole("button", { expanded: false }).tap();
    const thread = page.getByRole("dialog", { name: "Thread" });
    const resolve = thread.getByRole("button", { exact: true, name: "Resolve" });
    const reopen = thread.getByRole("button", { exact: true, name: "Reopen" });
    const focused = thread.locator("button:focus");
    const saving = await holdRequests(page, (url) => url.pathname.endsWith("/resolve"));
    await resolve.tap();
    await expect(reopen).toBeVisible();
    await expect(focused, "Resolve took the focus out of the thread").toHaveCount(1);
    await expect(reopen, "Reopen takes a press before Resolve is saved").toBeDisabled();
    await saving.release();
    await reopen.tap();
    await expect(resolve).toBeVisible();
    await expect(focused, "Reopen took the focus out of the thread").toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("inline @ autocomplete lets a phone reader pick and send a live session mention @phone @phone-only", async ({
  browser,
}) => {
  await setLiveSessions([
    {
      capabilities: ["aside", "btw"],
      dir: "/w/legion",
      last_seen: 1_700_000_000_000,
      roles: ["legion-planner"],
      session_id: "phone-planner",
      title: "planner",
    },
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone inline mentions" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Comment").fill("@");
    const picker = refPicker(composer);
    await expect(picker).toBeVisible();
    const option = picker.getByRole("option", { name: /^planner\b/ });
    await expect(option).toBeVisible();
    await option.click();
    await composer.getByRole("button", { name: "Send" }).click();
    await expect(turn(page, "planner").last()).toBeVisible();
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("an inline link keeps its line and grows its hit box without covering its neighbours @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Inline links" });
  const ask = await createAsk(
    issue.key,
    { question: "Which transport?" },
    { actor: { id: "e2e-session", kind: "session" }, as: "agent" }
  );
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "Still measuring." },
    { actor: { id: "e2e-session", kind: "session" }, as: "agent" }
  );
  const bodyAsk = await createAsk(
    issue.key,
    {
      question: [
        "Read the [handbook for the deployment gate and its rollout rules](https://example.invalid/handbook) before changing it.",
        "",
        "[First choice](https://example.invalid/one)",
        "",
        "[Second choice](https://example.invalid/two)",
        "",
        "[Upper choice](https://example.invalid/upper-choice)\\\n[Lower choice](https://example.invalid/lower-choice)",
      ].join("\n"),
    },
    { actor: { id: "e2e-session", kind: "session" }, as: "agent" }
  );

  await createMessage(
    issue.key,
    {
      body: "[Upper line](https://example.invalid/upper)\\\n[Lower line](https://example.invalid/lower)",
    },
    { actor: { id: "e2e-session", kind: "session" }, as: "agent" }
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(page.getByRole("link", { name: "view" }).first()).toBeVisible();
    const inline = await page.evaluate(() => {
      const view = [...document.querySelectorAll("main a")].find(
        (link) => (link.textContent ?? "") === "view"
      );
      if (view === undefined) {
        throw new Error("the activity is missing its seeded view link");
      }
      const range = document.createRange();
      range.selectNodeContents(view.parentElement ?? view);
      const lines = [...range.getClientRects()].map((rect) => rect.height);
      if (lines.length === 0) {
        throw new Error("the activity line the view link sits in has no line box");
      }
      return {
        lineHeight: Math.max(...lines),
        viewHeight: view.getBoundingClientRect().height,
      };
    });

    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    const thread = await openedTurnThread(page, turn(page, "Upper line"));
    await expect(thread.getByRole("link", { name: "Lower line" })).toBeVisible();
    await thread.evaluate(async (root) => {
      const upper = [...root.querySelectorAll("a")].find(
        (link) => (link.textContent ?? "") === "Upper line"
      );
      if (upper === undefined) {
        throw new Error("the thread is missing its seeded upper link");
      }
      upper.scrollIntoView({ block: "center" });
      let stable = 0;
      let previous = upper.getBoundingClientRect().y;
      for (let sample = 0; sample < 400; sample += 1) {
        const tick = Promise.withResolvers<void>();
        setTimeout(tick.resolve, 50);
        await tick.promise;
        const y = upper.getBoundingClientRect().y;
        stable = y === previous ? stable + 1 : 0;
        previous = y;
        if (stable >= 6) {
          return;
        }
      }
      throw new Error("the seeded upper link never stopped moving");
    });
    const line = await thread.evaluate((root) => {
      const links = [...root.querySelectorAll("a")];
      const upper = links.find((link) => (link.textContent ?? "") === "Upper line");
      const lower = links.find((link) => (link.textContent ?? "") === "Lower line");
      if (upper === undefined || lower === undefined) {
        throw new Error("the thread is missing a seeded link");
      }
      const range = document.createRange();
      range.selectNodeContents(upper);
      const upperText = range.getBoundingClientRect();
      const x = upperText.x + upperText.width / 2;
      const probeY = upperText.bottom + 0.5;
      const box = upper.getBoundingClientRect();
      const style = getComputedStyle(upper);
      const padTop = box.top + Number.parseFloat(style.borderTopWidth);
      const padLeft = box.left + Number.parseFloat(style.borderLeftWidth);
      const composer = root.querySelector('[aria-label="Comment composer"]');
      return {
        hitX: x - padLeft,
        inPaddingY: probeY - padTop,
        lowerClearance: lower.getBoundingClientRect().y - upperText.bottom,
        onTextBottomY: upperText.bottom - 1 - padTop,
        probeClear:
          composer !== null &&
          x >= 0 &&
          x <= window.innerWidth &&
          probeY >= 0 &&
          probeY <= window.innerHeight &&
          probeY < composer.getBoundingClientRect().top,
      };
    });

    expect(
      line.probeClear,
      'the body was left under the thread\'s fixed comment composer, so the probe measured the composer - or [aria-label="Comment composer"] is gone'
    ).toBe(true);
    expect(
      line.lowerClearance,
      "the lower link's padded box starts within half a pixel of the upper link's own text, so the probe half a pixel below that text is inside the lower link, and the padding check below would go red for the pitch rather than for the padding"
    ).toBeGreaterThan(0.5);

    const upperLink = thread.getByRole("link", { exact: true, name: "Upper line" });
    await expect(upperLink).toHaveCount(1);
    await upperLink.click({
      position: { x: line.hitX, y: line.onTextBottomY },
      timeout: 5_000,
      trial: true,
    });
    await upperLink.click({
      position: { x: line.hitX, y: line.inPaddingY },
      timeout: 5_000,
      trial: true,
    });

    await page.evaluate(() => {
      document.addEventListener(
        "click",
        (event) => {
          const target = event.target;
          document.documentElement.dataset.e2eTappedLink =
            target instanceof Element ? (target.closest("a")?.textContent ?? "not-a-link") : "none";
          event.preventDefault();
        },
        true
      );
    });
    await upperLink.tap({ position: { x: line.hitX, y: line.inPaddingY } });
    await expect
      .poll(() => page.evaluate(() => document.documentElement.dataset.e2eTappedLink ?? "no-click"))
      .toBe("Upper line");

    await navigateInApp(page, "/");
    const card = await askCard(page, bodyAsk.id);
    await expect(card.getByRole("link", { name: "Second choice" })).toBeVisible();

    const measured = await card.evaluate((cardElement) => {
      const links = [...cardElement.querySelectorAll("a")];
      const named = (text: string) =>
        links.find((link) => (link.textContent ?? "").startsWith(text));
      const wrapped = named("handbook for the deployment gate");
      const first = named("First choice");
      const second = named("Second choice");
      if (wrapped === undefined || first === undefined || second === undefined) {
        throw new Error("the seeded links are not all rendered");
      }
      const hitAt = (x: number, y: number) => {
        const node = document.elementFromPoint(x, y);
        return node === null ? "null" : (node.closest("a")?.textContent ?? "not-a-link");
      };
      const firstRect = first.getBoundingClientRect();
      const secondRect = second.getBoundingClientRect();
      const lead = wrapped.parentElement?.firstChild;
      if (lead === null || lead === undefined || lead.nodeType !== Node.TEXT_NODE) {
        throw new Error("the link's paragraph does not open with text");
      }
      const range = document.createRange();
      range.setStart(lead, 0);
      range.setEnd(lead, 4);
      const wordRect = range.getBoundingClientRect();
      return {
        firstBottom: firstRect.y + firstRect.height,
        onFirstLowerEdge: hitAt(
          firstRect.x + firstRect.width / 2,
          firstRect.y + firstRect.height - 1
        ),
        onWord: hitAt(wordRect.x + wordRect.width / 2, wordRect.y + wordRect.height / 2),
        secondTop: secondRect.y,
      };
    });

    expect(inline.lineHeight).toBeLessThanOrEqual(28);
    expect(inline.viewHeight).toBeGreaterThanOrEqual(24);
    expect(measured.onWord).toBe("not-a-link");
    expect(measured.onFirstLowerEdge).toBe("First choice");
    expect(measured.firstBottom).toBeLessThanOrEqual(measured.secondTop);
    await expectConsecutiveLinksClear(card, "Upper choice", "Lower choice", {
      fontSize: 14,
      lineHeight: 24,
    });
  } finally {
    await context.close();
  }
});

async function expectEllipsis(link: Locator): Promise<void> {
  await expect(link).toBeVisible();
  const state = await link.evaluate((node) => {
    const clippers = [node, ...node.querySelectorAll("*")].filter((element) => {
      const style = getComputedStyle(element);
      const clamped = style.webkitLineClamp !== "none";
      return (
        style.display !== "inline" &&
        (clamped
          ? element.scrollHeight > element.clientHeight
          : element.scrollWidth > element.clientWidth) &&
        (clamped ? style.overflow === "hidden" : style.overflowX === "hidden")
      );
    });
    const container = node.parentElement?.getBoundingClientRect();
    return {
      clipperStyles: clippers.map((element) => {
        const style = getComputedStyle(element);
        return style.webkitLineClamp === "none"
          ? `${style.display}/${style.textOverflow}`
          : `clamp/${style.webkitLineClamp}`;
      }),
      overflowsContainer:
        container === undefined || node.getBoundingClientRect().right > container.right + 0.5,
    };
  });
  const said = (await link.textContent())?.trim().slice(0, 60) ?? "";
  expect.soft(state.overflowsContainer, `${said} stays inside its container`).toBe(false);
  expect.soft(state.clipperStyles.length, `${said} is cut by something`).toBeGreaterThan(0);
  for (const style of state.clipperStyles) {
    expect
      .soft(style, `what cuts ${said} draws an ellipsis`)
      .toMatch(/^((block|inline-block)\/ellipsis|clamp\/\d+)$/);
  }
}
async function expectStacked(control: Locator): Promise<void> {
  await expect(control).toBeVisible();
  const rows = await control.evaluate((node) =>
    [...node.children].map((child) => {
      const box = child.getBoundingClientRect();
      return { bottom: box.bottom, left: box.left, top: box.top };
    })
  );
  expect.soft(rows.length).toBeGreaterThan(1);
  for (const [index, row] of rows.entries()) {
    if (index === 0) continue;
    expect.soft(Math.abs(row.left - rows[0].left)).toBeLessThanOrEqual(1);
    expect.soft(row.top).toBeGreaterThanOrEqual(rows[index - 1].bottom - 1);
  }
}

// SLOW(>=2s): Opens four pages at the reader's own font size.
test("a page's title breaks inside its column at 280 px with a 32 px font", async ({ browser }) => {
  const login = "alexandria@example.com";
  const context = await asUser(browser, login, { viewport: { height: 800, width: 280 } });
  try {
    const page = await context.newPage();
    await setDefaultFont(page, 32);
    for (const { path, title } of [
      { path: "/agents", title: "Agents" },
      { path: "/agents/broadcasts", title: "Broadcasts" },
      { path: "/priorities", title: "Priorities" },
      { path: `/people/${encodeURIComponent(login)}`, title: login },
    ]) {
      await page.goto(path);
      const heading = page.getByRole("heading", { exact: true, level: 1, name: title });
      await expect(heading).toBeVisible();
      const cut = await heading.evaluate((element) => element.scrollWidth - element.clientWidth);
      expect.soft(cut, path).toBe(0);
    }
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a long name ends in an ellipsis wherever a link or control truncates it @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const longName =
    "legion-go-coordinator-stage-4b-sandbox-tree-runbook-with-every-checkpoint-and-the-evidence-each-one-left-on-the-production-cluster.md";
  const longQuestion =
    "Which checkpoint gates the sandbox tree before the daemon restarts mid-tree: the fence, the node release, or the linger close that follows both of them?";
  const longUrl = `https://docs.example.com/runbooks/legion/go-coordinator/stage-4b/${"sandbox-tree-".repeat(4)}checkpoints`;
  const longRoute = "role:merge-queue-controller-for-legion-and-every-queued-fork-of-it";
  const longLabel = "sandbox-tree-checkpoint-evidence-runbook";
  const longBroadcast =
    "Please rebase every open pull request onto main before the stage 4b sandbox tree run, and post the new head in this thread once its checks have gone green again";
  const longTitle =
    "LEGION-67 implementer: long names end in an ellipsis wherever a link or a control truncates them, on a 390 px phone and in a 280 px margin as much as on a 1280 px desktop";
  const longTitledSession = {
    actor: {
      kind: "session" as const,
      id: "e2e-long-title",
      origin: { session_title: longTitle, tmux: "legion:1.2" },
    },
    as: "agent" as const,
  };
  await setLiveSessions([
    {
      capabilities: ["aside", "btw"],
      dir: "/w/legion",
      last_seen: Date.now(),
      roles: ["legion-implementer"],
      session_id: "e2e-long-title",
      title: longTitle,
    },
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Stage 4b runbook" });
  await patchIssue(issue.key, { route: longRoute });
  const labelled = await createIssue({ project: "CORE", title: "Labelled" });
  await patchIssue(labelled.key, { labels: [longLabel] });
  await createIssueArtifact(issue.key, { content: "# Runbook\n", name: longName });
  const document = await createProjectDocument("CORE", { content: "# Runbook\n", name: longName });
  const documentAsk = await createArtifactAsk(
    document.artifact.id,
    { question: "Does this runbook cover it?" },
    longTitledSession
  );
  await insertExternalLink(issue.key, longUrl);
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: `:::ask{#gate urgency="high" multiple="false" state="open"}\n${longQuestion}\n\n- Fence\n- Release\n:::\n`,
          op: "insert",
        },
      ],
    },
    session
  );
  await createBroadcast({ body: longBroadcast, delivery: "btw", session_ids: ["e2e-long-title"] });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  if (testInfo.project.name === "chromium") {
    await page.setViewportSize({ height: 900, width: 1280 });
  }
  try {
    await page.goto("/projects/CORE/documents");
    const row = page.getByRole("listitem", { name: longName });
    await expectEllipsis(row.getByRole("link", { name: longName }));
    await expect
      .soft(row.getByRole("link", { name: longName }).locator("[title]"))
      .toHaveAttribute("title", longName);

    await navigateInApp(page, `/issues/${issue.key}/artifacts`);
    const artifactLink = page.getByRole("link", { exact: true, name: longName });
    await expectEllipsis(artifactLink);
    await expect.soft(artifactLink.locator("[title]")).toHaveAttribute("title", longName);

    await navigateInApp(page, "/?assignee=everyone");
    const inboxOwner = inboxList(page).locator("[data-inbox-owner]", { hasText: longName });
    await expectEllipsis(inboxOwner);
    await expect.soft(inboxOwner.locator("[title]")).toHaveCount(0);
    const authorName = (await askCard(page, documentAsk.id)).locator(
      "[data-ask-byline] [data-byline-name]"
    );
    const authorChip = authorName.getByRole("link", { exact: true, name: longTitle });
    await expectEllipsis(authorChip);
    await expect.soft(authorName).toHaveAttribute("title", `${longTitle} · e2e-long-title`);

    await navigateInApp(page, `/issues/${issue.key}`);
    await openIssueDetails(page);
    await expectEllipsis(page.getByRole("link", { name: longUrl }));
    await expectEllipsis(
      page
        .getByRole("navigation", { name: "Open decisions" })
        .getByRole("link", { name: longQuestion })
    );
    await expectEllipsis(page.locator(`button[title="${longRoute}"]`));

    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Comment").fill("@");
    const roleOption = refPicker(composer).getByRole("option", {
      name: /^legion-implementer\b/,
    });
    const name = roleOption.getByText("legion-implementer", { exact: true });
    const detail = roleOption.getByText(new RegExp(`^${longTitle} · /w/legion · `));
    await expectEllipsis(detail);
    await expect(name).toBeVisible();
    await expect.soft(detail).toHaveAttribute("title", (await detail.textContent()) ?? "");

    await navigateInApp(page, `/issues/${labelled.key}`);
    await page.getByRole("button", { name: "Edit labels" }).click();
    const labelOption = page.getByRole("option", { exact: true, name: longLabel });
    await expectEllipsis(labelOption);
    await expect
      .soft(labelOption.getByText(longLabel, { exact: true }))
      .toHaveAttribute("title", longLabel);

    await navigateInApp(page, "/agents/broadcasts");
    const broadcastRow = page
      .getByRole("region", { name: "Broadcasts" })
      .getByRole("listitem")
      .getByRole("link");
    await expectEllipsis(broadcastRow);
    await expectStacked(broadcastRow);
    await expect
      .soft(broadcastRow.locator("[data-markdown-preview]"))
      .toHaveAttribute("title", longBroadcast);
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// SLOW(>=2s): It seeds an issue with a spec, opens it on a 1366 px touch screen and measures the selection bar, the link box and the Edit table menu.
test("on a wide touch screen the selection bar, the link box and the Edit table menu leave each control a touch of 44 px @phone @phone-only", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Bar buttons by touch",
  });
  await page.setViewportSize({ height: 1024, width: 1366 });
  await page.goto(`/issues/${issue.key}`);
  await selectEditorText(page, "brown");
  await expect(actionBar(page)).toHaveAttribute("data-touch", "true");
  const sizes = await actionBar(page)
    .getByRole("button")
    .evaluateAll((buttons) =>
      buttons.map((button) => {
        const { width, height } = button.getBoundingClientRect();
        return { name: button.textContent, width, height };
      })
    );
  expect(sizes.map(({ name }) => name)).toContain("Comment");
  expect(sizes.filter(({ width, height }) => width < 44 || height < 44)).toEqual([]);

  await page.keyboard.press("Meta+k");
  const linkBox = page.getByRole("dialog", { name: "Link address", exact: true });
  const middle = async (control: Locator) => {
    const box = await control.boundingBox();
    if (!box) throw new Error("The link box draws no such control");
    return box.y + box.height / 2;
  };
  const address = await middle(linkBox.getByRole("textbox", { name: "Address", exact: true }));
  const cancel = linkBox.getByRole("button", { name: "Cancel", exact: true });
  expect((await middle(cancel)) - address).toBeGreaterThanOrEqual(44);
  await cancel.click();
  await expect(linkBox).toHaveCount(0);

  await documentEditor(page).getByRole("cell", { name: "3", exact: true }).click();
  await page.getByRole("button", { name: "Edit table", exact: true }).click();
  const rows = await page
    .getByRole("menu", { name: "Edit table", exact: true })
    .getByRole("menuitem")
    .evaluateAll((items) =>
      items.map((item) => ({ name: item.textContent, height: item.getBoundingClientRect().height }))
    );
  expect(rows.map(({ name }) => name)).toContain("Delete column");
  expect(rows.filter(({ height }) => height < 44)).toEqual([]);
});
