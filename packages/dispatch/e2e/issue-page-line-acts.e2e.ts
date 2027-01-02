/** @stack real
 *  The rows seed an issue, its comments and two live agents through the API, and read the
 *  outline, Threads and New thread that the server's answers draw. */

import type { Browser, Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { listedSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  patchIssue,
} from "./api";
import { itemOf, waitingOf } from "./dashboard-support";
import { setDefaultFont } from "./default-font";
import { pressFaults } from "./design-audits";
import {
  closeDetails,
  contentsPane,
  detailsControl,
  filterRow,
  gotoIssue,
  issuePage,
  marginShell,
  openDetails,
  outlineControl,
  outlineSheet,
  presetRow,
} from "./issue-page";
import {
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  longWords,
  nodeRow,
  rowAct,
  rowBody,
  rowMore,
} from "./issue-page-g";
import { asPlanner } from "./issue-page-h";
import { focusBranchControl } from "./issue-page-j";
import { composer, composerField, composerKind } from "./issue-page-l";
import { focusedRowFacts, showWholeHistory } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { issueHeader } from "./issue-page-p";
import {
  backToList,
  CHOOSER_FILTER,
  loadThreads,
  NEW_THREAD,
  newThreadPanel,
  openRow,
  recordEntry,
  threadsList,
} from "./issue-page-threads";
import { runClockUntil } from "./keyed-writes";
import { readPresses } from "./press-areas";
import { expectRoomOfLateLine } from "./sends";
import { expect, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser, withAlice } from "./users";

interface Talk {
  readonly key: string;
  readonly reply: string;
  readonly thread: string;
}

async function seedTalk(): Promise<Talk> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Small controls on the page" });
  const thread = await createComment(issue.key, { body: "k" });
  const reply = await createComment(issue.key, {
    body: "The one that the project names.",
    reply_to: thread.id,
  });
  await createComment(issue.key, { body: "A second thread, under the first." });
  await setLiveSessions([
    listedSession("planner-session", "Planner"),
    listedSession("reviewer-session", "Reviewer"),
  ]);
  return { key: issue.key, reply: reply.id, thread: thread.id };
}

function brokenWords(control: Locator): Promise<string[]> {
  return control.evaluate((element) => {
    const text = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const broken: string[] = [];
    let read = 0;
    while (text.nextNode()) {
      const node = text.currentNode;
      for (const word of (node.textContent ?? "").matchAll(/\S+/g)) {
        const range = document.createRange();
        range.setStart(node, word.index);
        range.setEnd(node, word.index + word[0].length);
        read += 1;
        const lines = range.getClientRects().length;
        if (lines !== 1) broken.push(`${word[0]} stands on ${lines} lines`);
      }
    }
    return read === 0 ? ["nothing read: the control has no words"] : broken;
  });
}

async function expectSharedSquare(
  control: Locator,
  what: string,
  neighbours: string,
  target = control
): Promise<void> {
  await expect(control, `${what} is not one control`).toHaveCount(1);
  await expect(control, `${what} is not a shared control`).toHaveAttribute("data-design-focus", "");
  await expect(control, `${what} leaves the page's palette`).toHaveAttribute(
    "data-palette",
    "page"
  );
  expect.soft(await pressFaults(target, neighbours), what).toEqual([]);
}

function touchPage(browser: Browser, check: (page: Page) => Promise<void>): Promise<void> {
  return withAlice(
    browser,
    async (page) => {
      await withIssuePage(page.context(), "alice");
      await check(page);
    },
    { hasTouch: true, viewport: { height: 900, width: 1280 } }
  );
}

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

interface Tint {
  readonly bare: number;
  readonly height: number;
}

function tintsOf(option: Locator): Promise<Tint[]> {
  return option.evaluate((element) => {
    const line = element.closest("[data-node-option]");
    if (line === null) throw new Error("the option stands in no list of options");
    const room = line.getBoundingClientRect();
    return [...line.querySelectorAll("*")].flatMap((part) => {
      const box = part.getBoundingClientRect();
      const layer = getComputedStyle(part, "::before");
      const painted = [];
      if (getComputedStyle(part).backgroundColor !== "rgba(0, 0, 0, 0)") painted.push(box);
      if (layer.content !== "none" && layer.backgroundColor !== "rgba(0, 0, 0, 0)") {
        const [left = 0, top = 0, width = 0, height = 0] = [
          layer.left,
          layer.top,
          layer.width,
          layer.height,
        ].map(Number.parseFloat);
        painted.push(new DOMRect(box.x + left, box.y + top, width, height));
      }
      return painted.map((tint) => ({
        bare: Math.round(Math.max(0, tint.left - room.left, room.right - tint.right)),
        height: Math.round(tint.height),
      }));
    });
  });
}

async function expectWholeTint(option: Locator, at: string, height: number): Promise<void> {
  await expect
    .poll(() => tintsOf(option), { message: `the tint of the option's line ${at}` })
    .toEqual([{ bare: 0, height }]);
}

// SLOW(>=2s): a sign-in on a touch screen, and at each of two widths a load of the outline and one
// of Threads, on which the press square of each control is read.
test("on a touch screen the issue page's small controls hold a 44 px press square that covers no neighbour, also in a large browser font", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { key, reply, thread } = await seedTalk();
  const ask = await createAsk(key, { question: "Does the list keep its pages?" });
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Yes, every page." });
  await createComment(key, { ask_id: ask.id, body: "Noted." });
  const open = await createAsk(key, {
    options: [{ label: "Newest first" }, { label: "Oldest first" }],
    question: "Which way does the list go?",
  });
  const long = await createAsk(key, { question: longWords("ask", 130) }, asPlanner);
  await answerAsk(long.id, { expected_edited_at: null, selected: [], text: "As it is." });
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    const outline = "[data-node-row], a, button";
    const expectRowSquares = async (at: string) => {
      const row = await focusRow(page, thread);
      await expectSharedSquare(rowAct(row, "reply"), `a row's Reply ${at}`, outline);
      await expectSharedSquare(row.locator("[data-row-copy]"), `Copy reference ${at}`, outline);
      await expectSharedSquare(
        rowBody(row).getByRole("button", { exact: true, name: CONTROL_LABELS.keep_open }),
        `Keep open ${at}`,
        outline
      );
      const cut = nodeRow(page, long.id).first();
      await cut.scrollIntoViewIfNeeded();
      await expectSharedSquare(rowMore(cut), `a cut question's more ${at}`, outline);
      const options = (await focusRow(page, open.id)).locator("[data-pick-option]");
      await expect(options, `the open question ${at} draws other options`).toHaveCount(2);
      for (const index of [0, 1]) {
        await expectSharedSquare(
          options.nth(index),
          `option ${index + 1} of the open question ${at}`,
          outline
        );
      }
    };
    const expectPickTint = async (at: string, face: number) => {
      const picked = (await focusRow(page, open.id)).locator("[data-pick-option]").first();
      if ((await picked.getAttribute("aria-pressed")) !== "true") await picked.tap();
      await expect(picked, `a press on an option ${at} picks nothing`).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await expectWholeTint(picked, `after a press ${at}`, face);
    };
    for (const size of [
      { height: 900, width: 1280 },
      { height: 800, width: 360 },
    ]) {
      const at = `at ${size.width} px`;
      const phone = size.width < 1280;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, presetPath(key, "conversation"));
      expect(
        await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
        "UNKNOWN: the window has no coarse pointer, so no press square stands"
      ).toBe(true);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);

      const face = phone ? 36 : 28;
      await expectRowSquares(at);
      await expectPickTint(at, face);

      if (phone) await outlineControl(page).tap();
      else await closeDetails(page);
      const branch = focusBranchControl(phone ? outlineSheet(page) : contentsPane(page));
      await expectSharedSquare(
        branch,
        `Focus branch ${at}`,
        "[data-contents-entry], a, button",
        branch.locator("xpath=ancestor::label")
      );
      if (phone) {
        const large = `${at} in a browser font of 32 px`;
        await setDefaultFont(page, 32);
        expect(
          await brokenWords(branch.locator("xpath=ancestor::label")),
          `Focus branch ${large}`
        ).toEqual([]);
        await assertPageFits(page);
        await page.keyboard.press("Escape");
        await expectRowSquares(large);
        await expectPickTint(large, 72);
      }
      await setDefaultFont(page, 20);
      const middling = `${at} in a browser font of 20 px`;
      await expectRowSquares(middling);
      await expectPickTint(middling, (face * 20) / 16);
      await setDefaultFont(page, 16);

      await focusRow(page, thread);
      await page.keyboard.press("ArrowRight");
      await focusRow(page, reply);
      await page.keyboard.press(".");
      const crumbs = issuePage(page).locator("[data-crumb]");
      await expect(crumbs, `. on the reply ${at} drew other crumbs`).toHaveCount(2);
      for (const [index, name] of ["the issue's crumb", "the thread's crumb"].entries()) {
        await expectSharedSquare(crumbs.nth(index), `${name} ${at}`, outline);
      }
      await assertPageFits(page);
      await crumbs.last().tap();
      await expect(crumbs, `a press on the thread's crumb ${at} zoomed nowhere`).toHaveCount(1);

      await loadThreads(page, key);
      const around = "[data-thread-entry], [data-thread-box], a, button";
      await openRow(page, key, thread);
      const entry = recordEntry(page, thread);
      await expectSharedSquare(
        entry.locator("[data-entry-reply]"),
        `an entry's Reply ${at}`,
        around
      );
      await expectSharedSquare(entry.locator("[data-entry-edit]"), `an entry's Edit ${at}`, around);
      if (phone) await backToList(page).tap();

      await openRow(page, key, ask.id);
      await expectSharedSquare(
        recordEntry(page, ask.id).locator("[data-entry-reply]"),
        `an answered ask's Reply ${at}`,
        around
      );
      await assertPageFits(page);
      if (phone) await backToList(page).tap();

      await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).tap();
      const options = newThreadPanel(page).getByRole("option");
      await expect(options.nth(1), `New thread ${at} lists fewer than two agents`).toBeVisible();
      for (const index of [0, 1]) {
        await expectSharedSquare(
          options.nth(index),
          `agent ${index + 1} of New thread ${at}`,
          '[role="option"], input'
        );
      }
      await assertPageFits(page);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a sign-in and a load of the outline at each of two widths.
test("with a mouse an open question's option takes a press on its whole line, and shows its tint there at a control's height", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const ask = await createAsk(key, {
    options: [{ label: "Yes" }, { label: "No" }],
    question: "Does the list keep its pages?",
  });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    for (const { face, label, width } of [
      { face: 28, label: "Yes", width: 1280 },
      { face: 36, label: "No", width: 390 },
    ]) {
      const at = `at ${width} px`;
      await page.setViewportSize({ height: 800, width });
      await gotoIssue(page, presetPath(key, "conversation"));
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      const option = (await focusRow(page, ask.id)).locator(`[data-pick-option="${label}"]`);
      await expect(option, `an option is picked ${at} before a press`).toHaveAttribute(
        "aria-pressed",
        "false"
      );
      await option.scrollIntoViewIfNeeded();
      const line = await option.locator("xpath=ancestor::li").boundingBox();
      if (line === null) throw new Error("the option's line has no box");
      await page.mouse.move(line.x + line.width - 2, line.y + line.height / 2);
      await expectWholeTint(option, `under the pointer ${at}`, face);
      await page.mouse.down();
      await page.mouse.up();
      await expect(option, `a press at the line's end ${at} picks nothing`).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await page.mouse.move(0, 0);
      await expectWholeTint(option, `after a press ${at}`, face);
    }
  } finally {
    await alice.close();
  }
});

function foldFaults(page: Page): Promise<string[]> {
  return page.evaluate((side) => {
    const folds = [
      ...document.querySelectorAll<HTMLElement>("[data-node-row] button[data-node-bullet]"),
    ].filter((fold) => fold.checkVisibility());
    if (folds.length === 0) return ["nothing read: no row draws a fold control"];
    return folds.flatMap((fold) => {
      const row = fold.closest("[data-node-card]");
      const words = row?.querySelector("[data-node-content]");
      if (row == null || words == null) return ["nothing read: a fold control stands in no row"];
      fold.scrollIntoView({ block: "center" });
      const top = row.getBoundingClientRect().top;
      const face = fold.getBoundingClientRect();
      const middle = face.left + face.width / 2;
      const edge = words.getBoundingClientRect().left;
      const pressed = (x: number, y: number) => fold.contains(document.elementFromPoint(x, y));
      const name = (words.textContent ?? "").trim().slice(0, 30);
      const picks = (x: number, y: number) =>
        [...words.querySelectorAll("[data-pick-option]")].some((option) =>
          option.contains(document.elementFromPoint(x, y))
        );
      return [top + 1, top + side / 2, top + side - 1].flatMap((y) => [
        ...[middle - side / 2 + 1, middle, middle + side / 2 - 1].flatMap((x) =>
          pressed(x, y) || picks(x, y)
            ? []
            : [`${name}: ${Math.round(x - middle)}, ${Math.round(y - top)} does not fold the row`]
        ),
        ...(pressed(edge + 1, y)
          ? [`${name}: the words fold the row at ${Math.round(y - top)}`]
          : []),
      ]);
    });
  }, 44);
}

function pressedInFoldSquare(row: Locator): Promise<string[]> {
  return row.evaluate((element, side) => {
    const card = element.querySelector("[data-node-card]");
    const fold = element.querySelector("button[data-node-bullet]");
    if (card === null || fold === null) throw new Error("the row draws no fold control");
    fold.scrollIntoView({ block: "center" });
    const face = fold.getBoundingClientRect();
    const right = face.left + face.width / 2 + side / 2;
    const bottom = card.getBoundingClientRect().top + side;
    return [...element.querySelectorAll("[data-pick-option]")].flatMap((option) => {
      const box = option.getBoundingClientRect();
      const parts = [option, ...option.querySelectorAll("*")];
      const x = Math.min(...parts.map((part) => part.getBoundingClientRect().left)) + 1;
      return [box.top + 1, bottom - 1]
        .filter((y) => x < right && y > box.top && y < bottom)
        .map((y) => {
          const hit = document.elementFromPoint(x, y);
          const taker = option.contains(hit) ? "option" : fold.contains(hit) ? "fold" : "nothing";
          return `${option.getAttribute("data-pick-option")}: ${taker}`;
        });
    });
  }, 44);
}

// SLOW(>=2s): a sign-in on a touch screen and a load of the outline at each of three widths.
test("on a touch screen a row's fold control takes a press over 44 by 44 px, beside its words and apart from the next row's", async ({
  browser,
}) => {
  const { key, thread } = await seedTalk();
  const second = await createComment(key, { body: "A third thread, with an answer." });
  await createComment(key, { body: "Its answer.", reply_to: second.id });
  const ask = await createAsk(key, {
    options: [{ label: "Yes" }, { label: "No" }],
    question: "Does it keep its pages?",
  });
  await createComment(key, { ask_id: ask.id, body: "It drops them today." });
  const edited = await createIssue({
    force: true,
    project: "CORE",
    spec: [
      "# How the list loads",
      "",
      ":::requirement{#r-one}",
      "The list keeps its pages.",
      ":::",
      "",
    ].join("\n"),
    title: "A statement with a check under it",
  });
  await createIssueArtifact(edited.key, {
    content: [
      `:::check{#c-one serves="dispatch://${edited.key}/spec#b-r-one" surface="browser" run="bun run e2e"}`,
      "A second page of the list keeps the first.",
      ":::",
      "",
    ].join("\n"),
    name: "verification.md",
  });
  await touchPage(browser, async (page) => {
    for (const width of [1280, 768, 360]) {
      await page.setViewportSize({ height: 800, width });
      await gotoIssue(page, presetPath(key, "conversation"));
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      const row = nodeRow(page, thread).first();
      const open = await row.getAttribute("aria-expanded");
      expect(open, `the thread's row at ${width} px has nothing to fold`).toMatch(/^(true|false)$/);
      const question = nodeRow(page, ask.id).first();
      const fold = question.locator("button[data-node-bullet]");
      await expect(fold, `the question at ${width} px has nothing to fold`).toHaveCount(1);
      if ((await question.getAttribute("aria-expanded")) === "false") await fold.tap();
      await expect(
        question.locator("[data-pick-option]"),
        `the open question at ${width} px draws other options`
      ).toHaveCount(2);
      expect(await foldFaults(page), `at ${width} px`).toEqual([]);
      expect(
        await pressedInFoldSquare(question),
        `what takes a press on an option's corner inside the square at ${width} px`
      ).toEqual(width < 761 ? ["Yes: option", "Yes: option"] : []);
      const card = await row.locator("[data-node-card]").boundingBox();
      if (card === null) throw new Error("the thread's row has no box");
      await page.touchscreen.tap(card.x + 1, card.y + 42);
      await expect(
        row,
        `a press on the square's corner at ${width} px changes no row`
      ).toHaveAttribute("aria-expanded", open === "true" ? "false" : "true");
      expect(await foldFaults(page), `at ${width} px, after the press`).toEqual([]);
      await assertPageFits(page);
    }
    await gotoIssue(page, presetPath(edited.key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const { slug } = await getArtifact(edited.primary_artifact_id);
    const statement = await focusRow(page, blockNodeId(slug, "r-one"));
    await expect(statement, "the statement has nothing to fold").toHaveAttribute(
      "aria-expanded",
      /^(true|false)$/
    );
    await page.keyboard.press("Enter");
    await expect(
      statement.locator('[data-editor-box] [contenteditable="true"]'),
      "Enter opened no editor in the statement's row"
    ).toBeVisible();
    expect(await foldFaults(page), "at 360 px, beside an open editor").toEqual([]);
  });
});

// SLOW(>=2s): a sign-in on a touch screen and one load of the outline, read at six sizes.
test("on a touch screen Details stands in the header from 480 px, and below that beside the view's menu and Outline, where it stays on the screen", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  await touchPage(browser, async (page) => {
    await page.setViewportSize({ height: 700, width: 480 });
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const details = detailsControl(page);
    const inViewRow = () =>
      details.evaluate((control) => control.closest("[data-filter-row]") !== null);
    await expect(details).toHaveCount(1);
    expect(await inViewRow(), "at 480 px Details left the header").toBe(false);
    const readRow = async (at: string) => {
      await expect.poll(inViewRow, { message: `Details is not in the view row ${at}` }).toBe(true);
      await expect(details, `the page draws no one Details ${at}`).toHaveCount(1);
      for (const control of await filterRow(page).getByRole("button").all()) {
        await assertWhole(control);
      }
      await assertPageFits(page);
    };
    for (const width of [479, 390, 320, 280]) {
      await page.setViewportSize({ height: 700, width });
      await readRow(`at ${width} px`);
      await expectSharedSquare(details, `Details at ${width} px`, "[data-filter-row] button");
    }
    await setDefaultFont(page, 32);
    await readRow("at 280 px in a browser font of 32 px");
    expect((await details.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
    await details.tap({ trial: true });
    await setDefaultFont(page, 16);

    await page.setViewportSize({ height: 300, width: 390 });
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(issueHeader(page).getByRole("heading", { level: 1 })).not.toBeInViewport();
    await expect(details, "Details scrolled away with the header").toBeInViewport({ ratio: 1 });
    await details.tap();
    await expect(marginShell(page), "Details opened no panel").toBeVisible();
    await closeDetails(page);
  });
});

// SLOW(>=2s): one load of the outline, and a window whose width crosses 480 px five times.
test("Details keeps the keyboard's focus where the window crosses 480 px, open or shut, and Tab reaches it after the view's menu and Outline", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  await touchPage(browser, async (page) => {
    const details = detailsControl(page);
    const cross = async (width: number) => {
      await page.setViewportSize({ height: 700, width });
      await expect
        .poll(() => details.evaluate((control) => control.closest("[data-filter-row]") !== null), {
          message: `Details did not change its place at ${width} px`,
        })
        .toBe(width < 480);
    };
    await page.setViewportSize({ height: 700, width: 480 });
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await details.focus();
    for (const width of [479, 480]) {
      await cross(width);
      await expect(details, `Details lost the focus at ${width} px`).toBeFocused();
    }
    for (const width of [479, 480]) {
      await page.keyboard.press("Enter");
      await expect(marginShell(page), "Enter on Details opened no panel").toBeVisible();
      await cross(width);
      await closeDetails(page);
      await expect(details, `Details got no focus back at ${width} px`).toBeFocused();
    }

    await cross(479);
    await presetRow(page).getByRole("button").focus();
    await page.keyboard.press("Tab");
    await expect(outlineControl(page), "Tab goes from the view's menu elsewhere").toBeFocused();
    await page.keyboard.press("Tab");
    await expect(details, "Tab goes from Outline elsewhere").toBeFocused();
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the page with two of its reads failed.
test("on a touch screen each Retry of the failed reads that stand under each other holds a press square that covers no neighbour", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  await touchPage(browser, async (page) => {
    const failed = ["comments", "messages"].map((read) => `/api/v1/issues/${key}/${read}`);
    await page.route(
      (url) => failed.includes(url.pathname),
      (route) => route.fulfill({ json: { code: "INTERNAL", error: "no answer" }, status: 500 })
    );
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await openDetails(page);
    await showWholeHistory(page);
    for (const [where, lines] of [
      ["the outline", issuePage(page).locator("[data-failed-read]")],
      ["History", page.getByTestId("issue-history")],
    ] as const) {
      const retries = lines.getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
      await expect(retries, `${where} draws no Retry for each failed read`).toHaveCount(2);
      for (const index of [0, 1]) {
        await expectSharedSquare(
          retries.nth(index),
          `Retry ${index + 1} of ${where}`,
          'a, button, [role="alert"]'
        );
      }
    }
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the page with Details open.
test("on a touch screen the controls of Details' parent, claim, route and comment hold press squares that cover no neighbour", async ({
  browser,
}) => {
  const project = "WMWMWMWMWM";
  await createProject({ key: project, name: "Wide letters" });
  const parent = await createIssue({ project, title: "The parent" });
  const child = await createIssue({ parent: parent.key, project, title: "Its child" });
  await patchIssue(child.key, { route: "role:architect" });
  await claimIssue(child.key, asPlanner);
  const cited = await createComment(child.key, { body: "The comment that the next one names." });
  await createComment(child.key, {
    body: `It answers dispatch://${child.key}/comment/${cited.id} here.`,
  });
  await touchPage(browser, async (page) => {
    await gotoIssue(page, presetPath(child.key, "conversation"));
    await expectOpeningLanded(page);
    await openDetails(page);
    const details = marginShell(page);
    const control = (name: string) => details.getByRole("button", { exact: true, name });
    const edit = await control(CONTROL_LABELS.edit_parent).boundingBox();
    const key = await details.getByRole("link", { exact: true, name: parent.key }).boundingBox();
    expect(
      (edit?.y ?? 0) - ((key?.y ?? 0) + (key?.height ?? 0)),
      "the parent's Edit does not stand under its key"
    ).toBeGreaterThan(0);
    for (const name of [
      CONTROL_LABELS.edit_parent,
      `Release the claim on ${child.key}`,
      "Messages default to role:architect",
    ]) {
      await expectSharedSquare(control(name), name, "[data-details-property] :is(a, button, time)");
    }

    const facts = await focusedRowFacts(page, cited.id);
    const references = facts.getByRole("button", {
      exact: true,
      name: NODE_REFERENCES_WORDS.what_references,
    });
    await references.click();
    await expect(facts.getByRole("link", { name: /^It answers/ })).toBeVisible();
    for (const one of [
      facts.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }),
      facts.getByRole("button", { exact: true, name: CONTROL_LABELS.resolve }),
      references,
    ]) {
      await expectSharedSquare(
        one,
        `${one} of a comment`,
        '[data-testid="focused-node-facts"] :is(a, button)'
      );
    }
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the page with Details open.
test("on a touch screen Unfollow and Unpin of a question in Details press apart", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const kim = listedSession("planner-session", "Kim");
  await setLiveSessions([kim]);
  const ask = await createAsk(
    key,
    { question: "Which release?" },
    { actor: { id: kim.session_id, kind: "session" }, as: "agent" }
  );
  await touchPage(browser, async (page) => {
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await openDetails(page);
    const facts = await focusedRowFacts(page, ask.id);
    await facts.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }).click();
    for (const name of ["Unfollow", CONTROL_LABELS.unpin]) {
      const control = facts.getByRole("button", { exact: true, name });
      await expect(control).toBeVisible();
      const [read] = await readPresses(control);
      expect.soft(read?.press.height, `the press of ${name}`).toBeGreaterThanOrEqual(44);
      expect.soft(read?.press.width, `the press of ${name}`).toBeGreaterThanOrEqual(44);
      expect.soft(read?.faults, `what the press of ${name} lies over`).toEqual([]);
    }
  });
});

// SLOW(>=2s): an answer is refused on the page's clock until Dashboard offers to stop it.
test("on a touch screen the line of a late answer in Dashboard takes room only where Stop trying is lower than its press", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const ask = await createAsk(
    key,
    { question: "Which release?" },
    { actor: { id: "planner-session", kind: "session" }, as: "agent" }
  );
  await touchPage(browser, async (page) => {
    await page.route(`**/api/v1/asks/${ask.id}/answer`, (route) => route.abort());
    await page.clock.install();
    await gotoIssue(page, presetPath(key, "dashboard"));
    const card = itemOf(waitingOf(page.locator("main")), { id: ask.id, kind: "question" });
    await card.locator("[data-ask-answer]").fill("The next one");
    await card.locator("[data-ask-answer]").press("ControlOrMeta+Enter");
    const stop = card.getByRole("button", { exact: true, name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
    for (const [width, room] of [
      [1280, 12],
      [1000, 0],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expectRoomOfLateLine(stop, room, `Stop trying under an answer at ${width} px`);
    }
  });
});

// SLOW(>=2s): a comment is refused on the page's clock until the page offers to stop it.
test("on a touch screen a late comment's Stop trying covers no control of the box, and its held words keep the page's colour", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const reached = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  let holds = false;
  await touchPage(browser, async (page) => {
    await page.route(`**/api/v1/issues/${key}/comments`, async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      if (holds) {
        reached.resolve();
        await answer.promise;
      }
      return route.fulfill({
        json: { code: "UNAVAILABLE", error: "Dispatch is down." },
        status: 503,
      });
    });
    await page.clock.install();
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await composerField(page).fill("A comment Dispatch never takes.");
    await composerField(page).press("Enter");
    const stop = composer(page).getByRole("button", { exact: true, name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
    for (const width of [1280, 1000]) {
      await page.setViewportSize({ height: 900, width });
      await expectSharedSquare(
        stop,
        `Stop trying at ${width} px`,
        "[data-issue-composer] :is(button, textarea)"
      );
      await expectRoomOfLateLine(stop, 12, `Stop trying under a comment at ${width} px`);
    }

    holds = true;
    await runClockUntil(page, reached.promise);
    await stop.click();
    const held = composer(page).getByRole("button", { exact: true, name: "Stopping…" });
    await expect(held).toHaveAttribute("aria-disabled", "true");
    const quiet = await held.evaluate((button) => {
      const words = document.createElement("i");
      words.style.color = "var(--color-page-quiet)";
      button.after(words);
      const { color } = getComputedStyle(words);
      words.remove();
      return color;
    });
    await expect(held).toHaveCSS("color", quiet);
    await expect(held).toHaveCSS("opacity", "1");
    answer.resolve();
  });
});

// SLOW(>=2s): a sign-in on a touch screen, and a refused comment measured at nine widths.
test("on a touch screen the chips of the box keep their press areas off a refused comment's Retry", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  await touchPage(browser, async (page) => {
    await page.route(`**/api/v1/issues/${key}/comments`, (route) =>
      route.request().method() === "POST"
        ? route.fulfill({
            json: { code: "INVALID", error: "The server gives a long reason. ".repeat(7).trim() },
            status: 400,
          })
        : route.fallback()
    );
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await composerField(page).fill("A comment Dispatch refuses.");
    await composerField(page).press("Enter");
    const retry = composer(page).getByRole("button", { exact: true, name: "Retry" });
    await expect(retry).toBeVisible();
    let under = 0;
    for (let width = 1260; width >= 780; width -= 60) {
      await page.setViewportSize({ height: 900, width });
      const at = await retry.boundingBox();
      for (const kind of ["comment", "ask"] as const) {
        const chip = composerKind(page, kind);
        const face = await chip.boundingBox();
        if (at === null || face === null) throw new Error(`nothing drawn at ${width} px`);
        if (at.x < face.x + face.width && face.x < at.x + at.width) under += 1;
        expect(
          await pressFaults(chip, '[data-issue-composer] [role="alert"] button'),
          `the ${kind} chip at ${width} px`
        ).toEqual([]);
      }
    }
    expect(under, "Retry stood under a chip at no width").toBeGreaterThan(0);
  });
});

// SLOW(>=2s): a sign-in and a load of Threads, on which the keyboard goes through each of twelve
// agents' rows.
test("New thread's list of agents scrolls, presses none of its two-line rows together, and shows the whole outline of the agent that has the keyboard", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Twelve agents to choose from" });
  const sessions = Array.from({ length: 12 }, (_, at) => ({
    ...listedSession(`session-${at}`, `Agent ${at}`),
    roles: [],
  }));
  await setLiveSessions(sessions);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await loadThreads(page, key);
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const list = newThreadPanel(page).getByRole("listbox");
    await expect
      .poll(() => list.getByRole("option").count(), { message: "New thread's agents" })
      .toBeGreaterThanOrEqual(sessions.length);
    const { scrolls, squeezed } = await list.evaluate((element) => {
      const squeezed: string[] = [];
      for (const option of element.querySelectorAll('[role="option"]')) {
        const row = option.getBoundingClientRect();
        for (const line of option.querySelectorAll("[data-author-text]")) {
          const words = line.getBoundingClientRect();
          if (words.top < row.top || words.bottom > row.bottom) {
            squeezed.push(
              `${line.textContent}: ${words.top - row.top} to ${words.bottom - row.top} px of a row of ${row.height} px`
            );
          }
        }
      }
      return { scrolls: element.scrollHeight > element.clientHeight, squeezed };
    });
    expect(squeezed).toEqual([]);
    expect(scrolls, "UNKNOWN: the list has room for every agent").toBe(true);

    const options = list.getByRole("option");
    const filter = newThreadPanel(page).getByRole("combobox", {
      exact: true,
      name: CHOOSER_FILTER,
    });
    const cuts: string[] = [];
    await filter.focus();
    for (const option of await options.all()) {
      await page.keyboard.press("Tab");
      await expect(option, "Tab left the order of the agents").toBeFocused();
      cuts.push(...(await cutOutline(option)));
    }
    await filter.fill("Agent 7");
    await expect(options, "the filter leaves other agents than Agent 7").toHaveCount(1);
    await filter.press("Tab");
    await expect(options, "Tab from the filter missed the one agent left").toBeFocused();
    cuts.push(...(await cutOutline(options)).map((cut) => `alone, ${cut}`));
    expect(cuts).toEqual([]);
  } finally {
    await alice.close();
  }
});
