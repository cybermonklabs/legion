/** @stack real
 *  The rows seed an issue, its comments and two live agents through the API, and read the
 *  outline, Threads and New thread that the server's answers draw. */

import type { Locator } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { listedSession, setLiveSessions } from "./agents";
import { answerAsk, createAsk, createComment, createIssue, createProject } from "./api";
import { setDefaultFont } from "./default-font";
import { PRESS_SQUARE } from "./design-audits";
import { contentsPane, gotoIssue, issuePage, outlineControl, outlineSheet } from "./issue-page";
import {
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  rowAct,
  rowBody,
} from "./issue-page-g";
import { focusBranchControl } from "./issue-page-j";
import { withIssuePage } from "./issue-page-option";
import {
  loadThreads,
  NEW_THREAD,
  newThreadPanel,
  openedRecord,
  recordEntry,
  threadsList,
} from "./issue-page-threads";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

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

function pressFaults(control: Locator, neighbours: string): Promise<string[]> {
  return control.evaluate(
    (element, { neighbours, side }) => {
      element.scrollIntoView({ block: "center" });
      const words = (one: Element) => (one.textContent ?? "").trim().slice(0, 30) || one.tagName;
      const box = element.getBoundingClientRect();
      const width = Math.max(box.width, side);
      const height = Math.max(box.height, side);
      const left = box.x + box.width / 2 - width / 2;
      const top = box.y + box.height / 2 - height / 2;
      const faults: string[] = [];
      for (const x of [left + 1, left + width / 2, left + width - 1]) {
        for (const y of [top + 1, top + height / 2, top + height - 1]) {
          const hit = document.elementFromPoint(x, y);
          if (hit === null || !element.contains(hit)) {
            faults.push(
              `a press at ${Math.round(x - left)}, ${Math.round(y - top)} of ${Math.round(width)} by ${Math.round(height)} px lands on ${hit === null ? "nothing" : words(hit)}`
            );
          }
        }
      }
      let read = 0;
      for (const near of document.querySelectorAll(neighbours)) {
        if (near.contains(element) || element.contains(near) || !near.checkVisibility()) continue;
        const face = near.getBoundingClientRect();
        if (face.width === 0 || face.height === 0) continue;
        read += 1;
        const across = Math.min(left + width, face.right) - Math.max(left, face.left);
        const down = Math.min(top + height, face.bottom) - Math.max(top, face.top);
        if (across > 0.5 && down > 0.5) {
          faults.push(`its square covers ${words(near)} by ${Math.round(down)} px`);
        }
      }
      if (read === 0) faults.push(`nothing read: no neighbour matches ${neighbours}`);
      return faults;
    },
    { neighbours, side: PRESS_SQUARE }
  );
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
  expect(await pressFaults(target, neighbours), what).toEqual([]);
}

// SLOW(>=2s): a sign-in on a touch screen, and at each of two widths a load of the outline and one
// of Threads, on which the press square of each control is read.
test("on a touch screen the issue page's small controls hold a 44 px press square that covers no neighbour, and Enter and Space turn Focus branch", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { key, reply, thread } = await seedTalk();
  const ask = await createAsk(key, { question: "Does the list keep its pages?" });
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Yes, every page." });
  await createComment(key, { ask_id: ask.id, body: "Noted." });
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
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

      const row = await focusRow(page, thread);
      const outline = "[data-node-row], a, button";
      await expectSharedSquare(rowAct(row, "reply"), `a row's Reply ${at}`, outline);
      await expectSharedSquare(row.locator("[data-row-copy]"), `Copy reference ${at}`, outline);
      await expectSharedSquare(
        rowBody(row).getByRole("button", { exact: true, name: CONTROL_LABELS.keep_open }),
        `Keep open ${at}`,
        outline
      );

      if (phone) await outlineControl(page).tap();
      const branch = focusBranchControl(phone ? outlineSheet(page) : contentsPane(page));
      await expectSharedSquare(
        branch,
        `Focus branch ${at}`,
        "[data-contents-entry], a, button",
        branch.locator("xpath=ancestor::label")
      );
      for (const [press, checked] of [
        ["Enter", "true"],
        ["Space", "false"],
      ] as const) {
        await branch.focus();
        await page.keyboard.press(press);
        await expect(branch, `${press} ${at} did not turn Focus branch`).toHaveAttribute(
          "aria-checked",
          checked
        );
      }
      if (phone) {
        await setDefaultFont(page, 32);
        expect(
          await brokenWords(branch.locator("xpath=ancestor::label")),
          `Focus branch ${at} in a browser font of 32 px`
        ).toEqual([]);
        await assertPageFits(page);
        await setDefaultFont(page, 16);
        await page.keyboard.press("Escape");
      }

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
      await expect(
        issuePage(page).locator("[data-node-row]:focus"),
        `a press on a crumb ${at} took the focus off the outline's row`
      ).toHaveCount(1);

      await loadThreads(page, key, thread);
      await expect(openedRecord(page)).toBeVisible();
      const entry = recordEntry(page, thread);
      const around = "[data-thread-entry], [data-thread-box], a, button";
      await expectSharedSquare(
        entry.locator("[data-entry-reply]"),
        `an entry's Reply ${at}`,
        around
      );
      await expectSharedSquare(entry.locator("[data-entry-edit]"), `an entry's Edit ${at}`, around);

      await loadThreads(page, key, ask.id);
      await expectSharedSquare(
        recordEntry(page, ask.id).locator("[data-entry-reply]"),
        `an answered ask's Reply ${at}`,
        around
      );
      await assertPageFits(page);

      await loadThreads(page, key);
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

// SLOW(>=2s): a sign-in and a load of Threads, on which each of twelve agents' rows is read.
test("New thread's list of agents scrolls and presses none of its two-line rows together", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const sessions = Array.from({ length: 12 }, (_, at) =>
    listedSession(`session-${at}`, `Agent ${at}`)
  );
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
  } finally {
    await alice.close();
  }
});
