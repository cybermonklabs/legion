/** @stack real the issue, an agent's comment placed under it, an agent's comment with no place and the daemon's thread are written through the API, and each reply sent from the history in Details is read back from the server */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createComment, createIssue, createMessage, createProject, getMessage } from "./api";
import { historyViewport } from "./history-scroll";
import { asSession } from "./inbox-threads";
import { marginShell, viewportAt } from "./issue-page";
import { focusInside, onScreen } from "./issue-page-i";
import { clearOfBox } from "./issue-page-l";
import { daemonOf, historyItem, historyPanel } from "./issue-page-m";
import { DOCKED_DETAILS_WIDTH } from "./issue-page-option";
import { commentWithBody } from "./margin-helpers";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const PROJECT = "CORE";

async function seedIssue(): Promise<string> {
  await createProject({ key: PROJECT, name: "The history's replies" });
  const { key } = await createIssue({
    project: PROJECT,
    title: "The history in Details offers Reply on the agents' turns",
  });
  return key;
}

function treeTab(page: Page): Locator {
  return page.getByTestId("tree-tab");
}

function treeRow(page: Page, id: string): Locator {
  return treeTab(page).locator(`[data-tree-row="comment/${id}"]`);
}

async function openWholeHistory(page: Page): Promise<void> {
  const control = page.getByTestId("issue-details-control");
  await expect(control, "the head draws no Details control").toBeVisible();
  const docked = (page.viewportSize()?.width ?? 0) >= DOCKED_DETAILS_WIDTH;
  if (!docked && !(await marginShell(page).isVisible())) await control.click();
  await expect(marginShell(page), "Details is not open").toBeVisible();
  await marginShell(page)
    .getByRole("button", { exact: true, name: CONTROL_LABELS.show_history })
    .click();
  await expect(historyPanel(page), "Show the history drew no whole history").toBeVisible();
}

async function replyToMessage(key: string, turn: string, words: string): Promise<string> {
  const read = async () =>
    ((await getMessage(key, turn)).replies ?? []).find(
      (one) => one.body === words && one.in_reply_to === turn
    )?.id;
  await expect
    .poll(read, { message: `Dispatch holds no reply "${words}" to message ${turn}` })
    .toBeDefined();
  const id = await read();
  if (id === undefined) throw new Error(`Dispatch holds no reply "${words}" to message ${turn}`);
  return id;
}

for (const width of [390, 1440]) {
  // SLOW(>=2s): an agent's comment seeded, Details opened on its whole history, and the reply written in the tree read back from the server.
  test(`at ${width} px Reply on an agent's comment in the history, ${width === 1440 ? "by keyboard" : "pressed"}, opens a focused row under its row in the tree, and Enter stores the reply under that comment`, async ({
    page,
  }) => {
    const key = await seedIssue();
    const agentWords = "Status: the plan is drafted and waits on its review.";
    const agent = await comment(key, `dispatch://${key}`, agentWords, true);
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
    await expect(treeRow(page, agent), "the tree draws no row of the agent's comment").toHaveCount(
      1
    );

    await openWholeHistory(page);
    const turn = historyItem(page, agent);
    await expect(turn, "the history draws no turn of the agent's comment").toHaveCount(1);
    const press = turn.locator(`[data-history-reply="${agent}"]`);
    if (width === 1440) {
      await press.focus();
      await page.keyboard.press("Enter");
    } else {
      await press.click();
    }

    const line = treeTab(page).locator("[data-tree-line]");
    await expect(line, "Reply opened no row in the tree").toHaveCount(1);
    await expect(line).toHaveAttribute("data-tree-parent", `comment/${agent}`);
    const field = line.getByRole("textbox").first();
    await expect(field, "the new row holds no caret").toBeFocused();
    if (width === 390) {
      await expect(marginShell(page), "Reply left Details over the tree").toBeHidden();
    }

    const words = "A reply to the agent's comment, from the history.";
    await field.pressSequentially(words);
    await field.press("Enter");
    const reply = await commentWithBody(key, undefined, words);
    expect(reply.reply_to, "the reply is not stored under the agent's comment").toBe(agent);
    const replyRow = treeRow(page, reply.id);
    await expect(replyRow, "the tree draws no row of the reply").toHaveCount(1);
    await expect(replyRow).toHaveAttribute("data-tree-parent", `comment/${agent}`);
    await expect(line, "Enter opened no next row under the agent's comment").toHaveCount(1);
    await expect(line).toHaveAttribute("data-tree-parent", `comment/${agent}`);
    if (width === 1440) {
      await expect(
        historyPanel(page).locator(`[data-history-entry="thread:${agent}"]`),
        "the history still draws the thread a person wrote in"
      ).toHaveCount(0);
    }

    await page.keyboard.press("Escape");
    await expect(line, "Escape left the empty row open").toHaveCount(0);
    await expect
      .poll(() => focusInside(replyRow), { message: "the focus is not on the reply's row" })
      .toBe(true);
    await expect
      .poll(() => clearOfBox(replyRow), { message: "the reply's row is off screen" })
      .toBe(true);
  });
}

for (const width of [390, 1440]) {
  // SLOW(>=2s): the daemon's thread seeded, Details opened on its whole history, and the reply sent from it read back from the server.
  test(`at ${width} px Reply on a turn of the daemon's thread in the history opens a box under the thread in Details, and the reply it sends is drawn under that turn with the focus, wholly in Details' view, and no row in the tree`, async ({
    page,
  }) => {
    const key = await seedIssue();
    const daemon = await createMessage(
      key,
      { body: "The planner's session was replaced; its claim moves to the new one." },
      daemonOf(PROJECT)
    );
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);

    await openWholeHistory(page);
    const turn = historyItem(page, daemon.id);
    await expect(turn, "the history draws no turn of the daemon's thread").toHaveCount(1);
    await turn.locator(`[data-history-reply="${daemon.id}"]`).click();

    const thread = historyPanel(page).locator(`[data-history-entry="thread:${daemon.id}"]`);
    const box = thread.locator(`[data-history-reply-box="${daemon.id}"]`);
    await expect(box, "Reply opened no box under the daemon's thread").toBeVisible();
    const field = box.getByRole("textbox").first();
    await expect(field, "the box holds no caret").toBeFocused();
    const words = "A reply to the daemon's turn, from the history.";
    await field.fill(words);
    await field.press("ControlOrMeta+Enter");

    const sent = await replyToMessage(key, daemon.id, words);
    const reply = thread.locator(`[data-history-item="${sent}"]`);
    await expect(reply, "the reply is not drawn under the daemon's turn").toHaveCount(1);
    await expect(box, "the box stayed open after the send").toHaveCount(0);
    await expect(marginShell(page), "the send shut Details").toBeVisible();
    await expect
      .poll(() => focusInside(reply), { message: "the focus is not on the reply in the history" })
      .toBe(true);
    await expect
      .poll(
        async () => {
          const drawn = await reply.boundingBox();
          const view = await historyViewport(page);
          return drawn !== null && drawn.y >= view.top && drawn.y + drawn.height <= view.bottom;
        },
        { message: "the reply in the history is not wholly in Details' view" }
      )
      .toBe(true);
    await expect(
      treeTab(page).getByText(words),
      "the tree draws a row of the reply to the daemon's turn"
    ).toHaveCount(0);
  });
}

for (const width of [390, 1440]) {
  // SLOW(>=2s): an agent's comment with no place in the tree seeded, Details opened on its whole history, and the reply sent from it read back from the server and in Threads.
  test(`at ${width} px Reply on an agent's comment the tree does not draw opens a box under its thread, and the reply it sends moves the thread to Threads, where the reply takes the focus`, async ({
    page,
  }) => {
    const key = await seedIssue();
    const status = await createComment(
      key,
      { body: "Status: the plan is drafted and waits on its review." },
      asSession()
    );
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
    await expect(treeRow(page, status.id), "the tree draws the agent's comment").toHaveCount(0);

    await openWholeHistory(page);
    const turn = historyItem(page, status.id);
    await expect(turn, "the history draws no turn of the agent's comment").toHaveCount(1);
    const press = turn.locator(`[data-history-reply="${status.id}"]`);
    await press.click();
    const thread = historyPanel(page).locator(`[data-history-entry="thread:${status.id}"]`);
    const box = thread.locator(`[data-history-reply-box="${status.id}"]`);
    await expect(box, "Reply opened no box under the agent's thread").toBeVisible();
    const field = box.getByRole("textbox").first();
    await expect(field, "the box holds no caret").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(box, "Escape left the box open").toHaveCount(0);
    await expect(press, "Escape did not give the focus back to Reply").toBeFocused();

    await press.click();
    await expect(field, "the box holds no caret").toBeFocused();
    const words = "A reply to the agent's status, from the history.";
    await field.fill(words);
    await field.press("ControlOrMeta+Enter");

    const reply = await commentWithBody(key, undefined, words);
    expect(reply.reply_to, "the reply is not stored under the agent's comment").toBe(status.id);
    await expect
      .poll(() => new URL(page.url()).pathname, { message: "the page did not open Threads" })
      .toBe(`/issues/${key}/threads/${status.id}`);
    const landed = page.locator(`[data-issue-threads] [data-inbox-thread-turn="${reply.id}"]`);
    await expect(landed, "Threads draws no reply in the agent's thread").toBeVisible();
    await expect(landed, "the focus is not on the reply in Threads").toBeFocused();
    await expect
      .poll(() => onScreen(landed), { message: "the reply in Threads is off screen" })
      .toBe(true);
    await expect(
      historyItem(page, status.id),
      "the history still holds the thread the reply moved to Threads"
    ).toHaveCount(0);
  });
}
