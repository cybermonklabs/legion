/** @stack real the issue, its parent, its claim and its comments are written through the API; the
 *  refused reads and writes are the ones a case says it refuses */

import type { Browser, Locator, Page } from "@playwright/test";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { listedSession, setLiveSessions } from "./agents";
import { claimIssue, createComment, createIssue, createProject, patchIssue } from "./api";
import { setDefaultFont } from "./default-font";
import { pressFaults } from "./design-audits";
import { documentEditor, openMarginCard } from "./editor";
import { nextFrames } from "./frames";
import { asSession } from "./inbox-threads";
import { closeDetails, detailsControl, issuePage, marginShell } from "./issue-page";
import { viewPanel } from "./issue-views";
import { runClockUntil } from "./keyed-writes";
import { expectClearPresses } from "./press-areas";
import { expectRoomOfLateLine } from "./sends";
import { expect, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { withAlice } from "./users";

const WIDE = { height: 900, width: 1280 };
const HEAD_CONTROLS = "[data-testid=issue-identity] :is(a, button)";

function byTouch(browser: Browser, check: (page: Page) => Promise<void>): Promise<void> {
  return withAlice(browser, check, { hasTouch: true, viewport: WIDE });
}

async function seedFilled(): Promise<string> {
  await createProject({ key: "TOUCH", name: "By touch" });
  const parent = await createIssue({ project: "TOUCH", title: "The parent" });
  const { key } = await createIssue({ parent: parent.key, project: "TOUCH", title: "Its child" });
  await patchIssue(key, { route: "role:architect" });
  await claimIssue(key, asSession());
  await createComment(key, { body: "A comment of the reader's own." });
  return key;
}

async function openOnTouch(page: Page, key: string, tab: string): Promise<void> {
  await page.goto(`/issues/${key}/${tab}?conversation=today&issue_page=new`);
  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
  await expect(detailsControl(page)).toBeVisible();
  expect(
    await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
    "UNKNOWN: the window has no coarse pointer, so no press square stands"
  ).toBe(true);
}

const ISSUE_KEY_ALONE = 1;

function pathOverlaps(page: Page, least: number): Promise<string[]> {
  return page.getByTestId("issue-path").evaluate((path, atLeast) => {
    const words: { box: DOMRect; text: string }[] = [];
    const walker = document.createTreeWalker(path, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node.parentElement?.closest(".sr-only") != null) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      const whole = range.getBoundingClientRect();
      const holder = node.parentElement;
      const cut =
        holder !== null && getComputedStyle(holder).overflowX !== "visible"
          ? holder.getBoundingClientRect()
          : whole;
      const left = Math.max(whole.left, cut.left);
      const right = Math.min(whole.right, cut.right);
      if (right > left) {
        words.push({
          box: new DOMRect(left, whole.top, right - left, whole.height),
          text: node.textContent ?? "",
        });
      }
    }
    if (words.length < atLeast) return [`nothing read: the path draws ${words.length} words`];
    return words.flatMap(({ box, text }, at) =>
      words
        .slice(at + 1)
        .filter(
          (next) =>
            next.box.left < box.right - 1 &&
            box.left < next.box.right - 1 &&
            next.box.top < box.bottom - 1 &&
            box.top < next.box.bottom - 1
        )
        .map((next) => `${text} under ${next.text}`)
    );
  }, least);
}

// SLOW(>=2s): a load by touch, read at five widths and in a large browser font.
test("on a touch screen Details stands whole in the head down to 280 px, also in a large browser font, and opens by a tap", async ({
  browser,
}) => {
  const key = await seedFilled();
  await byTouch(browser, async (page) => {
    await openOnTouch(page, key, "dashboard");
    const details = detailsControl(page);
    for (const width of [480, 390, 320, 280]) {
      await page.setViewportSize({ height: 700, width });
      await expect(details).toHaveCount(1);
      await assertWhole(details);
      expect(await pressFaults(details, HEAD_CONTROLS), `Details at ${width} px`).toEqual([]);
      expect(
        await pathOverlaps(page, width < 390 ? ISSUE_KEY_ALONE : 2),
        `the path at ${width} px`
      ).toEqual([]);
      await assertPageFits(page);
    }
    await setDefaultFont(page, 32);
    await page.evaluate(() => window.scrollTo(0, 0));
    await assertWhole(details);
    expect(await pressFaults(details, HEAD_CONTROLS), "in a browser font of 32 px").toEqual([]);
    expect(
      await pathOverlaps(page, ISSUE_KEY_ALONE),
      "the path in a browser font of 32 px"
    ).toEqual([]);
    await assertPageFits(page);
    await details.tap();
    await expect(marginShell(page), "Details opened no panel").toBeVisible();
    await closeDetails(page);
  });
});

// SLOW(>=2s): a window whose width crosses 1280 px, where Details changes its place, five times.
test("Details keeps the keyboard's focus where the window crosses 1280 px, open or shut", async ({
  browser,
}) => {
  const key = await seedFilled();
  await byTouch(browser, async (page) => {
    await openOnTouch(page, key, "conversation");
    const details = detailsControl(page);
    const cross = async (width: number) => {
      await page.setViewportSize({ height: 900, width });
      await nextFrames(page);
    };
    await expect(marginShell(page), "Details does not open beside a wide page").toBeVisible();
    await closeDetails(page);
    await details.focus();
    for (const width of [1279, 1280]) {
      await cross(width);
      await expect(details, `Details lost the focus at ${width} px`).toBeFocused();
    }
    for (const width of [1279, 1280]) {
      await page.keyboard.press("Enter");
      await expect(marginShell(page), "Enter on Details opened no panel").toBeVisible();
      await cross(width);
      await closeDetails(page);
      await expect(details, `Details got no focus back at ${width} px`).toBeFocused();
    }
  });
});

// SLOW(>=2s): a load by touch at each of two widths, with three controls of Details measured.
test("on a touch screen the controls of Details' parent, claim and route take a 44 px press that covers no neighbour", async ({
  browser,
}) => {
  const key = await seedFilled();
  await byTouch(browser, async (page) => {
    for (const width of [1280, 390]) {
      await page.setViewportSize({ height: 900, width });
      await openOnTouch(page, key, "conversation");
      const details = marginShell(page);
      if (!(await details.isVisible())) await detailsControl(page).tap();
      await expect(details.getByRole("link", { name: "TOUCH-1" })).toBeVisible();
      await expect(details.getByText("Nobody holds it right now")).toHaveCount(1);
      for (const control of [
        CONTROL_LABELS.edit_parent,
        `Release the claim on ${key}`,
        "Messages default to role:architect",
      ]) {
        expect(
          await pressFaults(
            details.getByRole("button", { exact: true, name: control }),
            "[data-details-property] :is(a, button, time)"
          ),
          `${control} at ${width} px`
        ).toEqual([]);
      }
    }
  });
});

for (const { conversation, key, refused } of [
  {
    conversation: "today",
    key: "TOUCH-2",
    refused: ["comments", "messages", "asks"].map((read) => `/api/v1/issues/TOUCH-2/${read}`),
  },
  { conversation: "tree", key: "TOUCH-1", refused: ["/api/v2/issues/TOUCH-1/tree"] },
]) {
  // SLOW(>=2s): a load by touch at each of two widths with the conversation's reads failing.
  test(`on a touch screen each Retry of the conversation of ${conversation} whose reads fail takes a 44 px press that covers no neighbour`, async ({
    browser,
  }) => {
    await seedFilled();
    await byTouch(browser, async (page) => {
      await page.route(
        (url) => refused.includes(url.pathname),
        (route) =>
          route.fulfill({
            json: { code: "INTERNAL", error: "the read failed" },
            status: 500,
          })
      );
      for (const width of [1280, 390]) {
        await page.setViewportSize({ height: 900, width });
        await page.goto(`/issues/${key}/conversation?conversation=${conversation}&issue_page=new`);
        const retries = viewPanel(page, "Conversation").getByRole("button", {
          name: new RegExp(`^${CONTROL_LABELS.retry}`),
        });
        await expect(retries).toHaveCount(refused.length);
        await expectClearPresses(retries, `at ${width} px`);
      }
    });
  });
}

// SLOW(>=2s): a load of Spec by touch, and an edit whose comment the server does not give
test("on a touch screen Retry and Save of an edited comment that cannot be read each take a 44 px press that covers no neighbour", async ({
  browser,
}) => {
  await createProject({ key: "TOUCH", name: "By touch" });
  const quote = "A paragraph with a comment of its reader.";
  const { key } = await createIssue({
    project: "TOUCH",
    spec: `# The edit\n\n${quote}`,
    title: "A comment that cannot be read",
  });
  const { id } = await createComment(key, {
    anchor: { artifact: "spec", quote },
    body: "A comment to edit.",
  });
  await withAlice(
    browser,
    async (page) => {
      await page.route(`**/api/v2/comments/${id}/body`, (route) =>
        route.fulfill({
          json: { code: "UNAVAILABLE", error: "Not now, while comments move." },
          status: 503,
        })
      );
      await openOnTouch(page, key, "spec");
      await expect(documentEditor(page)).toContainText(quote);
      const card = await openMarginCard(page, id);
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const retry = card.getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
      const save = card.getByRole("button", { exact: true, name: "Save" });
      await expect(card.getByRole("alert")).toBeVisible();
      await expect(retry).toBeVisible();
      await expect(save).toBeVisible();
      await expectClearPresses(retry.or(save), "in the card of the edited comment");
    },
    { hasTouch: true, viewport: { height: 900, width: 1440 } }
  );
});

// SLOW(>=2s): a comment is refused on the page's clock until the page offers to stop it.
test("on a touch screen a late comment's Stop trying covers no control of the box", async ({
  browser,
}) => {
  const key = await seedFilled();
  await byTouch(browser, async (page) => {
    await page.route(`**/api/v1/issues/${key}/comments`, (route) =>
      route.request().method() === "POST"
        ? route.fulfill({
            json: { code: "UNAVAILABLE", error: "Dispatch is down." },
            status: 503,
          })
        : route.fallback()
    );
    await page.clock.install();
    await openOnTouch(page, key, "conversation");
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("A comment Dispatch never takes.");
    await composer.getByLabel("Comment").press("ControlOrMeta+Enter");
    const stop = composer.getByRole("button", { exact: true, name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
    for (const [width, room] of [
      [1280, 12],
      [1000, 0],
      [390, 0],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expect(
        page
          .getByTestId("issue-identity")
          .getByRole("button", { exact: true, name: "Open navigation" }),
        `the navigation in the head of a page ${width} px wide`
      ).toHaveCount(width < 768 ? 1 : 0);
      await expectRoomOfLateLine(stop, room, `Stop trying under a comment at ${width} px`);
    }
  });
});

function cutOutline(option: Locator): Promise<string[]> {
  return option.evaluate((element) => {
    const list = element.closest('[role="listbox"]');
    if (list === null) throw new Error("the option stands in no list");
    const style = getComputedStyle(element);
    if (style.outlineStyle === "none") return ["nothing read: the option draws no outline"];
    const reach = Number.parseFloat(style.outlineWidth) + Number.parseFloat(style.outlineOffset);
    const box = element.getBoundingClientRect();
    const edge = list.getBoundingClientRect();
    const left = edge.left + list.clientLeft;
    const top = edge.top + list.clientTop;
    const cuts = {
      bottom: box.bottom + reach - (top + list.clientHeight),
      left: left - (box.left - reach),
      right: box.right + reach - (left + list.clientWidth),
      top: top - (box.top - reach),
    };
    return Object.entries(cuts).flatMap(([side, cut]) =>
      cut > 0.5 ? [`${element.textContent}: ${cut.toFixed(1)} px cut off at the ${side}`] : []
    );
  });
}

// SLOW(>=2s): a load of Threads, on which the keyboard goes through each of twelve agents.
test("New thread's list of agents scrolls, presses none of its rows together, shows the whole outline of the agent that has the keyboard, and takes a 44 px press by touch", async ({
  browser,
}) => {
  await createProject({ key: "TOUCH", name: "By touch" });
  const { key } = await createIssue({ project: "TOUCH", title: "Twelve agents to choose from" });
  const sessions = Array.from({ length: 12 }, (_, at) => ({
    ...listedSession(`session-${at}`, `Agent ${at}`),
    roles: [],
  }));
  await setLiveSessions(sessions);
  await byTouch(browser, async (page) => {
    await page.goto(`/issues/${key}/threads?issue_page=new`);
    await page.getByRole("button", { exact: true, name: "New thread" }).tap();
    const pane = page.locator("[data-issue-threads-new]");
    await pane.getByRole("button", { exact: true, name: "Message" }).tap();
    const list = pane.getByRole("listbox");
    const options = list.getByRole("option");
    await expect(options).toHaveCount(sessions.length);
    const { scrolls, squeezed } = await list.evaluate((element) => ({
      scrolls: element.scrollHeight > element.clientHeight,
      squeezed: [...element.querySelectorAll('[role="option"]')].flatMap((option) => {
        const row = option.getBoundingClientRect();
        return [...option.querySelectorAll("*")]
          .map((line) => line.getBoundingClientRect())
          .filter((line) => line.height > 0 && (line.top < row.top || line.bottom > row.bottom))
          .map(
            (line) => `${option.textContent}: ${line.top - row.top} to ${line.bottom - row.top}`
          );
      }),
    }));
    expect(squeezed).toEqual([]);
    expect(scrolls, "UNKNOWN: the list has room for every agent").toBe(true);
    await expectClearPresses(options, "in New thread's list of agents");

    const cuts: string[] = [];
    await pane.getByRole("combobox").focus();
    for (const option of await options.all()) {
      await page.keyboard.press("Tab");
      await expect(option, "the key left the order of the agents").toBeFocused();
      cuts.push(...(await cutOutline(option)));
    }
    expect(cuts).toEqual([]);
  });
});
