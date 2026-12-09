// The Dispatch screenshots `shots.ts` takes against the docs harness, from the seeded example
// workspace. The set writes `docs/site/public/media/dispatch/<id>.png`, which a page embeds as
// `![<alt>](/legion/media/dispatch/<id>.png)`. A section's own set lives in
// `<section>/shots.config.ts` (the Legion section's: `legion/shots.config.ts`).
import type { Locator, Page } from "@playwright/test";

import { type DispatchWorkspace, dispatchApi, expect, seedDispatchWorkspace } from "./harness";
import type { ShotSet } from "./shot-runner";

async function inboxPaneReady(page: Page): Promise<void> {
  await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
  await expect(page.getByTestId("inbox-list")).toBeVisible();
  await expect(page.getByTestId("inbox-pane")).toBeVisible();
  await expect(page.locator('[data-inbox-selected="true"]')).toHaveCount(1);
  await expect(page.getByRole("button", { name: /^P1 \(1\)/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /^Later \(1\)/ })).toBeVisible();
}

const inboxDrawer = (page: Page) => page.getByRole("dialog", { name: "Inbox" });

/** The Inbox drawer, open over the project's issues, under the Inbox page's priority bands. Each
 *  row opens as its question's card at a press, one row at a time; every other row stays a short
 *  row. */
async function inboxDrawerReady(page: Page): Promise<Locator> {
  await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("i");
  const drawer = inboxDrawer(page);
  await expect(drawer.getByRole("button", { name: /^P1 \(1\)/ })).toBeVisible();
  return drawer;
}

/** The row of the spec's ask block, which the Inbox shots are of. */
function signInRow(page: Page | Locator): Locator {
  return page.locator("[data-inbox-row]").filter({ hasText: "Which sign-in path?" });
}

/** The spec is live in the editor with its ask block hosted and the margin filled. */
async function specReady(page: Page, seeded: DispatchWorkspace): Promise<void> {
  const editor = page.getByRole("textbox", { name: "Document editor" });
  await expect(editor).toContainText("Local testing workflow");
  await expect(page.getByRole("status", { name: "connected" })).toBeVisible();
  await expect(
    editor.locator("[data-dispatch-ask-block] article[data-testid^=ask-]")
  ).toBeVisible();
  await expect(
    page.locator(`[data-margin-item="${seeded.marginThread.commentId}"]`).filter({ visible: true })
  ).toBeVisible();
}

/** The issue sidebar's Review group, drawn with what it holds: it says "Loading…" until what
 *  stands above it has settled (`IssueSidebarGroups.tsx`'s `useSettledAboveIt`). */
async function reviewGroupSettled(page: Page): Promise<void> {
  await expect(page.locator('[data-issue-sidebar] [data-testid="issue-review"]')).toBeVisible();
  await expect(page.locator("[data-issue-sidebar] [data-approval-loading]")).toHaveCount(0);
}

const spec = (seeded: DispatchWorkspace) => `/issues/${seeded.issues.workflow}/spec`;

const dispatch: ShotSet<DispatchWorkspace> = {
  set: "dispatch",
  seed: seedDispatchWorkspace,
  shots: [
    {
      id: "inbox",
      alt: "The Dispatch Inbox in two columns: the list of open questions and unread threads on the left, grouped by priority, and on the right the selected question's card, holding the spec the question was written in, open at the question's section.",
      route: "/",
      viewport: "desktop",
      theme: "light",
      ready: inboxPaneReady,
      steps: async (page, seeded) => {
        // The age is the one part of a short row that is neither the owner link nor a control,
        // so the click reaches the row itself (`e2e/inbox-pane.ts`'s `selectRow`).
        const row = signInRow(page);
        await row.locator("time").first().click();
        await expect(row).toHaveAttribute("data-inbox-selected", "true");
        await expect(row).toBeInViewport();
        const askId = await row.getAttribute("data-inbox-row");
        const { listIssueAsks } = await dispatchApi();
        const asks = await listIssueAsks(seeded.issues.workflow);
        const blockId = asks.find((ask) => ask.id === askId)?.block_id;
        if (!blockId) {
          throw new Error(`the sign-in row ${askId} names no block of ${seeded.issues.workflow}`);
        }
        // The question's card stands around the live document its block is in, and that block
        // draws no card of its own (`ReadingPane.tsx`'s `DecisionBody`). The card with no
        // document in it is the fall-back this shot is not of.
        const card = page.getByTestId("inbox-pane").locator(`[data-ask-card="${askId}"]`);
        await expect(card.locator("[data-ask-question]")).toContainText("Which sign-in path?");
        const source = card.getByRole("article", { exact: true, name: "Document" });
        await expect(source).toHaveAttribute("data-document-drawn", "true");
        await expect(
          source.getByRole("heading", { level: 1, name: "Local testing workflow" })
        ).toBeVisible();
        const block = source.locator(`[data-dispatch-ask-block="${blockId}"]`);
        await expect(block).toContainText("Which sign-in path?");
        await expect(block).toBeInViewport();
      },
    },
    {
      id: "ask-card",
      alt: "An ask card in the Inbox drawer, its row opened: the question, its two options and Other, the answer field, and Answer.",
      route: "/projects/CORE/issues",
      viewport: "desktop",
      // The drawer opens one row at a time as its question's card, and the other rows stay short
      // rows; the Inbox page draws a question's card in its reading column or view instead. This
      // shot is of the drawer's open row.
      size: { height: 900, width: 1024 },
      theme: "light",
      ready: async (page) => {
        const drawer = await inboxDrawerReady(page);
        await expect(signInRow(drawer)).toBeVisible();
      },
      steps: async (page) => {
        const drawer = inboxDrawer(page);
        const askId = await signInRow(drawer).getAttribute("data-inbox-row");
        const row = drawer.locator(`[data-inbox-row="${askId}"]`);
        const card = row.locator(`article[data-ask-card="${askId}"]`);
        // A press on the row's own age opens it, and a press on a row already open closes it
        // (`e2e/inbox-drawer.ts`'s `openDrawerRow`).
        if (!(await card.isVisible())) await row.locator("time").first().click();
        // The spec's block asks it at urgency high (`e2e/workspace.ts`'s `workflowSpec`).
        await expect(card).toHaveAccessibleName("Urgency: High");
        await expect(card.locator("[data-ask-question]")).toContainText("Which sign-in path?");
        for (const option of [/^Cookie/, /^Header/, /^Other$/]) {
          await expect(card.getByRole("radio", { name: option })).toBeVisible();
        }
        await expect(card.getByRole("textbox", { exact: true, name: "Your answer" })).toBeVisible();
        await expect(card.getByRole("button", { exact: true, name: "Answer" })).toBeVisible();
      },
      element: (page) => signInRow(inboxDrawer(page)),
    },
    {
      id: "issue-spec",
      alt: "An issue's spec in the editor, with an ask block in the document and a comment thread in the margin.",
      route: spec,
      viewport: "desktop",
      theme: "light",
      ready: async (page, seeded) => {
        await specReady(page, seeded);
        await reviewGroupSettled(page);
      },
    },
    {
      id: "margin-thread",
      alt: "A comment thread anchored on highlighted spec text, open in the margin beside the document with its reply.",
      route: (seeded) =>
        `/issues/${seeded.issues.workflow}/comments/${seeded.marginThread.commentId}`,
      viewport: "desktop",
      theme: "light",
      ready: specReady,
      steps: async (page) => {
        await expect(
          page.getByText("Yes: one of each, plus an ask on the Runbook document.")
        ).toBeVisible();
      },
    },
    {
      id: "board",
      alt: "A project's Board: one column per lifecycle status, with Icebox and Done folded into rails.",
      route: "/projects/CORE/issues",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(page.getByRole("button", { name: "Board" })).toBeVisible();
      },
      steps: async (page, seeded) => {
        await page.getByRole("button", { name: "Board" }).click();
        const board = page.getByRole("region", { name: "Project board" });
        await expect(
          board.getByRole("article").filter({ hasText: "Local testing workflow" })
        ).toBeVisible();
        await expect(page.getByRole("region", { name: "Done (collapsed)" })).toBeVisible();
        await expect(page.getByRole("region", { name: "In progress" })).toContainText(
          seeded.issues.workflow
        );
      },
    },
    {
      id: "agents",
      alt: "The Agents page: live sessions in the four groups it reads them by, one opened to show the conversation with it.",
      route: "/agents",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const agents = page.getByRole("region", { name: "Agents" });
        // Every group is open when the page loads, so the whole seed is listed: the three
        // sessions with Dispatch activity under `Active`, the one it has never heard from under
        // `Idle`, and the one unseen for twenty minutes under `Quiet`
        // (packages/dispatch/web/src/features/agents/agent-groups.ts). The list is windowed and a
        // closed group's rows leave the page, so what is counted here is the rows drawn.
        await expect
          .poll(async () =>
            (await agents.locator("article:not([hidden]) h2").allTextContents()).sort()
          )
          .toEqual(["Archivist", "Observer", "Planner", "Reviewer", "Tester"]);
      },
      steps: async (page) => {
        const planner = page
          .getByRole("region", { name: "Agents" })
          .locator("article")
          .filter({ has: page.getByRole("heading", { level: 2, name: "Planner" }) });
        await planner.getByRole("button", { exact: true, name: "Planner" }).click();
        await expect(
          planner.getByRole("list", { name: "Conversation with Planner" })
        ).toContainText("Half-way; the seed is next.");
      },
    },
    {
      id: "broadcast",
      alt: "Broadcasting from the Agents page: two sessions ticked and a message in the composer, ready to send.",
      route: "/agents",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(
          page.getByRole("checkbox", { name: "Select Planner for broadcast" })
        ).toBeVisible();
      },
      steps: async (page) => {
        for (const title of ["Tester", "Planner"]) {
          await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
        }
        const composer = page.getByRole("region", { name: "Broadcast" });
        await composer
          .getByRole("textbox", { name: "Broadcast message" })
          .fill("Pause and post your status on your issue.");
        await expect(composer.getByRole("button", { name: "Send to 2" })).toBeEnabled();
      },
    },
    {
      id: "broadcast-result",
      alt: "A sent broadcast: every recipient in the order it was sent, with the one reply so far.",
      route: (seeded) => `/agents/broadcasts/${seeded.broadcast.id}`,
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const broadcast = page.getByRole("region", { name: "Broadcast" });
        await expect(broadcast.getByText("1 of 3 answered")).toBeVisible();
        await expect(broadcast.getByText("Standing down; build is green.")).toBeVisible();
      },
    },
    {
      id: "palette",
      alt: "The command palette, opened with Ctrl+K, searching the workspace.",
      route: (seeded) => `/issues/${seeded.issues.workflow}/spec`,
      viewport: "desktop",
      theme: "light",
      ready: async (page, seeded) => {
        await specReady(page, seeded);
        await reviewGroupSettled(page);
      },
      steps: async (page) => {
        await page.locator("body").focus();
        await page.keyboard.press("Control+k");
        const dialog = page.getByRole("dialog", { name: "Search" });
        await page.getByRole("combobox", { name: "Search" }).fill("runbook");
        await expect(dialog.getByRole("option", { name: /^doc / }).first()).toBeVisible();
        await expect(dialog.getByText("Searching…")).toHaveCount(0);
      },
    },
    {
      id: "shortcuts",
      alt: "The keyboard shortcuts overlay, opened with ?, over the Inbox's two columns, listing the keys for the page you are on.",
      route: "/",
      viewport: "desktop",
      theme: "light",
      ready: inboxPaneReady,
      steps: async (page) => {
        await page.locator("body").focus();
        await page.keyboard.press("?");
        const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
        await expect(help.getByRole("region", { name: "Inbox" })).toBeVisible();
      },
    },
    {
      id: "delivery-measures",
      alt: "The Delivery page's measures panel: six target cards over a strip of headline numbers.",
      route: "/delivery?mode=list&from=2026-08-30T00%3A00%3A00Z&to=2026-09-27T20%3A00%3A00Z",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        const kpis = page.getByLabel("KPI targets");
        await expect(kpis).toBeVisible();
        await expect(kpis.locator('[data-kpi="Deploys a day"]')).toContainText("5 deploys");
      },
      element: (page) => page.getByLabel("KPI targets").locator(".."),
    },
    {
      id: "pipeline",
      alt: "The Pipeline page: six timing cards over the slowest-jobs and failing-jobs tables.",
      // The e2e seed's pinned day (e2e/delivery-seed.ts PIPELINE_AT), so the fixture's runs are
      // the seven days shown.
      route: "/pipeline?at=2026-10-02T12%3A00%3A00Z",
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await expect(page.locator('[data-metric="staging_e2e"]')).toContainText("55m");
        await expect(page.locator('[data-failing-job="build / unit"]')).toBeVisible();
      },
    },
  ],
};

export default dispatch;
