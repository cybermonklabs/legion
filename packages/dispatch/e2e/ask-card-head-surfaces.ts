import { expect, type Locator, type Page } from "@playwright/test";

import { INBOX_SPLIT_WIDTH } from "../web/src/features/shell/useDialog";
import { patchIssue } from "./api";
import { type Seeded, seedProject, seedSurface } from "./ask-card";
import { expectDesignAudits } from "./design-audits";
import { openDrawerRow, peekTrigger } from "./inbox-drawer";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { settledState } from "./settled";
import { scrollFullyIntoView } from "./unclipped";

export const HEAD_WIDTHS = [1440, 1024, 390] as const;
export type HeadSurface =
  | "inbox"
  | "drawer"
  | "conversation"
  | "dashboard"
  | "threads"
  | "decisions"
  | "margin"
  | "block";
export const STUB_HEAD_SURFACES: readonly HeadSurface[] = [
  "inbox",
  "drawer",
  "conversation",
  "dashboard",
  "threads",
  "decisions",
];
export const DOCUMENT_HEAD_SURFACES: readonly HeadSurface[] = ["margin", "block"];
export type HeadScene = { block: Seeded; margin: Seeded; question: Seeded };

export async function seedCardHeads(): Promise<HeadScene> {
  await seedProject();
  const question = await seedSurface("reading pane", { title: "The card head keeps its issue" });
  const margin = await seedSurface("margin", { title: "The review margin keeps its issue" });
  const block = await seedSurface("decision block", { title: "The decision keeps its issue" });
  for (const seed of [question, margin, block]) {
    await patchIssue(seed.issueKey, { priority: 1, status: "in_progress" });
  }
  return { block, margin, question };
}

/** A composed issue can also draw this ask in its review margin. */
export function dashboardAskRow(
  askId: string,
  kind: "question" | "approval" | "thread" = "question"
): string {
  return `[data-testid="dashboard-item-${kind}-${askId}"]`;
}

/** Read the drawn parts in one browser turn, even if the host is still restoring scroll. */
export function headOrderBoxes(frame: Locator) {
  return frame.evaluate((root) => {
    const box = (part: string) => {
      const element = root.querySelector(`[data-ask-head-${part}]`);
      if (element === null) return null;
      const { x, y, width, height } = element.getBoundingClientRect();
      if (width === 0 || height === 0) throw new Error(`The head's ${part} has no drawn box`);
      return { x, y, width, height };
    };
    const priority = box("priority");
    const urgency = box("urgency");
    const status = box("status");
    if (priority === null || urgency === null || status === null) {
      throw new Error("The head has no priority, urgency or status box");
    }
    return { issue: box("issue"), priority, status, urgency };
  });
}

/** Opens the host itself; the phone's reading-view scope includes its issue strip. */
export async function openCardHead(
  page: Page,
  scene: HeadScene,
  surface: HeadSurface,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ width, height: 900 });
  const seed =
    surface === "margin" ? scene.margin : surface === "block" ? scene.block : scene.question;
  const selector = `[data-ask-card="${seed.askId}"]`;
  const card = page.locator(selector).filter({ visible: true }).first();
  switch (surface) {
    case "inbox":
      await page.goto("/?assignee=everyone");
      await expect(page.locator(`[data-inbox-row="${seed.askId}"]`)).toBeVisible();
      await selectRow(page, seed.askId);
      await expect(card).toBeVisible();
      return width < INBOX_SPLIT_WIDTH ? readingView(page) : inboxPane(page);
    case "drawer": {
      await page.goto(`/issues/${seed.issueKey}`);
      await peekTrigger(page).click();
      const row = await openDrawerRow(page, seed.askId);
      await expect(card).toBeVisible();
      return row;
    }
    case "conversation": {
      await page.goto(`/issues/${seed.issueKey}/conversation`);
      const own = page.locator(`[data-turn="ask:${seed.askId}"]`).locator(selector);
      await expect(own).toBeVisible();
      return own;
    }
    case "dashboard": {
      await page.goto(`/issues/${seed.issueKey}/dashboard`);
      const own = page.locator(dashboardAskRow(seed.askId)).locator(selector);
      await expect(own).toBeVisible();
      return own;
    }
    case "threads": {
      await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
      const own = page.locator(`[data-thread-record="${seed.askId}"]`).locator(selector);
      await expect(own).toBeVisible();
      return own;
    }
    case "decisions": {
      await page.goto(`/issues/${seed.issueKey}/decisions?issue_page=new`);
      const own = page.locator(`[data-row-ask-card="${seed.askId}"]`).locator(selector);
      await expect(own).toBeVisible();
      return own;
    }
    case "margin": {
      await page.goto(`/issues/${seed.issueKey}/spec`);
      const toggle = page
        .getByTestId("margin-sheet")
        .getByRole("button", { name: /^Open review panel/ });
      const state = await settledState("review margin", [
        ["open", card],
        ["closed", toggle],
      ]);
      if (state === "closed") await toggle.click();
      break;
    }
    case "block":
      await page.goto(`/issues/${seed.issueKey}/spec`);
      await expect(card).toBeVisible();
      return page.locator('[data-proof-block-type="ask"]').filter({ has: card }).first();
  }
  await expect(card, `${surface} at ${width}: the question's card`).toBeVisible();
  return card;
}

async function box(locator: Locator) {
  await expect(locator).toBeVisible();
  // The locator is already visible; the box is the geometry being measured.
  const measured = await locator.boundingBox();
  if (measured === null) throw new Error("A visible head place had no box");
  return measured;
}

function before(
  a: { x: number; y: number; height: number },
  b: { x: number; y: number; height: number }
): boolean {
  const overlaps = a.y < b.y + b.height && b.y < a.y + a.height;
  return overlaps ? a.x < b.x : a.y < b.y;
}

export async function expectHeadOrder(
  frame: Locator,
  scene: HeadScene,
  surface: HeadSurface,
  width: number
): Promise<void> {
  const named = `${surface} at ${width} px`;
  const issue = frame.locator("[data-ask-head-issue]").filter({ visible: true });
  const priority = frame.locator("[data-ask-head-priority]").filter({ visible: true });
  const urgency = frame.locator("[data-ask-head-urgency]").filter({ visible: true });
  const status = frame.locator("[data-ask-head-status]").filter({ visible: true });
  for (const part of [priority, urgency, status]) await expect(part, named).toHaveCount(1);
  if (surface !== "threads") await expect(issue, named).toHaveCount(1);
  const measured = await headOrderBoxes(frame);
  if (surface === "threads") {
    await expect(issue, `${named}: the page already names the issue`).toHaveCount(0);
  } else {
    const seed =
      surface === "margin" ? scene.margin : surface === "block" ? scene.block : scene.question;
    await expect(issue, named).toContainText(seed.issueKey);
    expect(
      measured.issue !== null && before(measured.issue, measured.priority),
      `${named}: issue before priority`
    ).toBe(true);
  }
  expect(before(measured.priority, measured.urgency), `${named}: priority before urgency`).toBe(
    true
  );
  expect(before(measured.urgency, measured.status), `${named}: urgency before status`).toBe(true);
  const order = await frame
    .locator(
      "[data-ask-head-issue], [data-ask-head-priority], [data-ask-head-urgency], [data-ask-head-status], [data-ask-kind]"
    )
    .filter({ visible: true })
    .evaluateAll((elements) =>
      elements.map((element) => {
        if (element.hasAttribute("data-ask-head-issue")) return "issue";
        if (element.hasAttribute("data-ask-head-priority")) return "priority";
        if (element.hasAttribute("data-ask-head-urgency")) return "urgency";
        if (element.hasAttribute("data-ask-head-status")) return "status";
        return "kind";
      })
    );
  expect(order, `${named}: reading order`).toEqual(
    surface === "threads"
      ? ["priority", "urgency", "status", "kind"]
      : ["issue", "priority", "urgency", "status", "kind"]
  );
}

export async function expectHeadKind(
  frame: Locator,
  surface: HeadSurface,
  width: number
): Promise<void> {
  const named = `${surface} at ${width} px`;
  const head = frame.locator("[data-ask-card-head]").filter({ visible: true });
  const kind = head.locator("[data-ask-kind]").filter({ visible: true });
  await expect(head, named).toHaveCount(1);
  await expect(kind, named).toHaveCount(1);
  const [headBox, kindBox] = await Promise.all([box(head), box(kind)]);
  expect(kindBox.y, `${named}: kind is in the head`).toBeGreaterThanOrEqual(headBox.y);
  expect(
    kindBox.y + kindBox.height,
    `${named}: kind is on the first head line`
  ).toBeLessThanOrEqual(headBox.y + Math.min(headBox.height, 44));
  const padding = await head.evaluate((element) =>
    Number.parseFloat(getComputedStyle(element).paddingRight)
  );
  expect(
    Math.abs(kindBox.x + kindBox.width - (headBox.x + headBox.width - padding)),
    `${named}: kind's right edge`
  ).toBeLessThanOrEqual(1);
  const priority = frame
    .locator("[data-ask-head-priority] button")
    .filter({ visible: true })
    .first();
  const [kindSize, headSize] = await Promise.all([
    kind.evaluate((element) => Number.parseFloat(getComputedStyle(element).fontSize)),
    priority.evaluate((element) => Number.parseFloat(getComputedStyle(element).fontSize)),
  ]);
  expect(kindSize, `${named}: kind type`).toBeLessThanOrEqual(headSize);
}

export async function auditCardHead(
  page: Page,
  frame: Locator,
  surface: HeadSurface,
  width: number
): Promise<void> {
  const head = frame.locator("[data-ask-card-head]").filter({ visible: true });
  await expect(head, `${surface} at ${width}: the head to audit`).toHaveCount(1);
  // Bring the sampled controls clear of the sticky issue chrome. Visibility in the DOM
  // does not mean the Dashboard card is on screen below its summary.
  if (surface === "dashboard" || surface === "conversation") {
    await scrollFullyIntoView(head);
  }
  await expectDesignAudits(page, head, surface);
  if (surface === "inbox" && width === 390) {
    await expectDesignAudits(page, "[data-inbox-reading-bar]", "the phone reading strip");
  }
}
