// The Legion section's screenshots: one example issue's journey through Legion, as Dispatch shows
// it, written to `docs/site/public/media/legion/<id>.png` and embedded as
// `![<alt>](/legion/media/legion/<id>.png)`. The seed files the walkthrough's two example issues and
// hands the first to Legion; each shot's `prepare` then makes the next move the Legion daemon, its
// agents or the human makes (`journey.ts`), so the shots follow the issue in order, then the
// controller's daily report, which takes the project's next key.
import type { Page } from "@playwright/test";

import { expect } from "../harness";
import type { ShotSet } from "../shot-runner";
import {
  accept,
  admit,
  answerDecision,
  approve,
  closeOnChecks,
  DELIVERY_DATE,
  enterVerifying,
  file,
  handOver,
  linkPullRequest,
  markRequirements,
  PHASE_STATUSES,
  postDailyReport,
  requestSpecApproval,
  SAVED_CART,
  seedProject,
  setStatus,
  statusOf,
  type Tracked,
  writeDesign,
} from "./journey";

interface LegionJourney extends Tracked {
  /** The approval ask the architect opens, once it has. */
  approval?: string;
  /** The project's daily report issue, once the controller has posted to it. */
  report?: string;
}

/** Files both of the walkthrough's issues, with the requirements each one's spec marks, so the
 *  daily report issue the controller creates takes a key no video shows, and hands the first one
 *  over. */
async function seed(): Promise<LegionJourney> {
  await seedProject(["SHOP-1"]);
  const issue = await file(SAVED_CART);
  const next = await file(DELIVERY_DATE);
  if (issue.key !== "SHOP-1" || next.key !== "SHOP-2") {
    throw new Error(`legion shots: the seed made ${issue.key} and ${next.key}`);
  }
  await markRequirements(issue, SAVED_CART);
  await markRequirements(next, DELIVERY_DATE);
  await handOver(issue);
  return { ...issue };
}

const conversation = (journey: LegionJourney) => `/issues/${journey.key}/conversation`;
/** The issue's event history: what the Conversation leaves out now that it lists conversations. */
const activity = (journey: LegionJourney) => `/issues/${journey.key}/activity`;
const turns = (page: Page) => page.getByRole("list", { name: "Conversation turns" });
/** Waits for the issue's own title in the header. An `h1` on an issue page is not the title alone:
 *  the shell shows a loading skeleton `h1` before the issue arrives, and a rendered document whose
 *  text opens on a top-level heading puts that heading on the page as a second one. Naming the
 *  title and scoping to the header picks the heading the page is identified by, and waits for its
 *  text rather than for whichever `h1` renders first. */
async function titled(page: Page, title: string): Promise<void> {
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
}
/** The Conversation opens scrolled to what is new since the viewer's last read; this brings the
 *  issue's header, with its status, back to the top of the screen above the newest turns. */
async function headerOnTop(page: Page): Promise<void> {
  await page.getByTestId("issue-header").evaluate((header) => header.scrollIntoView());
  await expect(page.getByTestId("issue-header")).toBeInViewport({ ratio: 1 });
}

/** The issue sidebar's Review group, drawn with what it holds: it says "Loading…" until what
 *  stands above it has settled (`IssueSidebarGroups.tsx`'s `useSettledAboveIt`). */
async function reviewGroupSettled(page: Page): Promise<void> {
  await expect(page.locator('[data-issue-sidebar] [data-testid="issue-review"]')).toBeVisible();
  await expect(page.locator("[data-issue-sidebar] [data-approval-loading]")).toHaveCount(0);
}

/** Brings the header to the top, then waits for the pull request Legion's implementer linked, as
 *  the header links it (`HeaderPullRequest`): its address, named by its repository and number,
 *  whole on the screen. */
async function pullRequestInHeader(page: Page): Promise<void> {
  await headerOnTop(page);
  const header = page.getByTestId("issue-header");
  const link = header.locator('[data-header-pull-request] a[href^="https://"]');
  await expect(link).toHaveAttribute("href", SAVED_CART.pullRequest.url);
  await expect(link).toContainText(`acme/storefront#${SAVED_CART.pullRequest.number}`);
  await expect(link).toBeInViewport({ ratio: 1 });
}

const legion: ShotSet<LegionJourney> = {
  set: "legion",
  seed,
  // The issues have no comment threads on their specs, so the margin says so.
  allowEmpty: ["Margin review empty state"],
  shots: [
    {
      id: "handover",
      alt: "An issue handed to Legion: the label picker open on its header with legion selected, and the status Todo.",
      route: (journey) => `/issues/${journey.key}`,
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await titled(page, SAVED_CART.title);
        await reviewGroupSettled(page);
      },
      steps: async (page) => {
        await page.getByRole("button", { name: "Edit labels" }).click();
        await expect(page.getByRole("option", { exact: true, name: "legion" })).toHaveAttribute(
          "aria-selected",
          "true"
        );
      },
    },
    {
      id: "admitted",
      alt: "The issue after admission, on its Activity tab: status In progress in the header, the issue's architect under Claimed by in the sidebar, and the architect's claim in the activity.",
      route: activity,
      viewport: "desktop",
      theme: "light",
      prepare: admit,
      ready: async (page, journey) => {
        await titled(page, SAVED_CART.title);
        await expect(statusOf(page)).toHaveAttribute("data-issue-status", "in_progress");
        // The claim is a property of the issue, so the sidebar's People group draws it, not the
        // header (`IssueSidebarGroups.tsx`); the Activity tab records who made it.
        const architect = `${journey.key} architect`;
        const claim = page.locator('[data-issue-sidebar] [data-sidebar-row="Claimed by"]');
        const activityList = page.getByRole("list", { name: "Issue activity" });
        const claimed = activityList.getByRole("listitem").filter({ hasText: "claimed the issue" });
        for (const fact of [claim, claimed]) {
          await expect(fact).toContainText(architect);
          await expect(fact).toBeInViewport();
        }
        await expect(statusOf(page)).toBeInViewport();
        await reviewGroupSettled(page);
      },
    },
    {
      id: "decision-block",
      alt: "The spec's design with an open ask block: the architect's question, its recommendation, and two options to answer.",
      route: (journey) => `/issues/${journey.key}/spec`,
      viewport: "desktop",
      theme: "light",
      prepare: (journey) => writeDesign(journey, SAVED_CART),
      ready: async (page) => {
        const block = page.locator('[data-dispatch-ask-block="cart-storage"]');
        await expect(block.locator("article[data-testid^=ask-]")).toBeVisible();
        await expect(page.getByRole("status", { name: "connected" })).toBeVisible();
        await reviewGroupSettled(page);
      },
      steps: async (page) => {
        await page
          .locator('[data-dispatch-ask-block="cart-storage"]')
          .evaluate((block) => block.scrollIntoView({ block: "center" }));
      },
    },
    {
      id: "spec-approval",
      alt: "The architect's request to approve the spec, selected in the Inbox's reading column: its card holds the summary and the version it asks about, with Approve and Request changes below the document.",
      // The column shows the selected question, and an approval request has no card in the
      // list: `?item=` selects its row (`buildInboxPath`), as a link to it would.
      route: (journey) => {
        if (journey.approval === undefined) throw new Error("the spec approval was not requested");
        return `/?item=${journey.approval}`;
      },
      viewport: "desktop",
      theme: "light",
      prepare: async (journey) => {
        await answerDecision(journey, SAVED_CART);
        journey.approval = await requestSpecApproval(journey, SAVED_CART);
      },
      ready: async (page, journey) => {
        await expect(page.locator(`[data-inbox-row="${journey.approval}"]`)).toHaveAttribute(
          "data-inbox-selected",
          "true"
        );
        // The request's card holds its question, the version it asks about, and under them the
        // box and the answer controls, pinned at the column's foot (`ReadingPane.tsx`'s
        // `ApprovalBody`).
        const pane = page.getByTestId("inbox-pane");
        const card = pane.locator(`[data-ask-card="${journey.approval}"]`);
        const question = card.getByTestId("pane-approval-question");
        await expect(question).toContainText(SAVED_CART.approvalSummary);
        await expect(question).toBeInViewport();
        const version = card.getByRole("region", { name: /^Document version / });
        await expect(version).toContainText("Save a cart for later");
        await expect(version).toBeInViewport();
        const controls = card.locator("[data-ask-box-controls]").first();
        for (const name of ["Approve", "Request changes"]) {
          const control = controls.getByRole("button", { exact: true, name });
          await expect(control).toBeInViewport({ ratio: 1 });
        }
        await expect(card.getByRole("textbox", { exact: true, name: "Reason" })).toBeVisible();
      },
    },
    {
      id: "status-events",
      alt: "The issue after the phases ran: Retro in its header, and its Activity tab newest first: the Legion daemon's status updates, the architect's acceptance, one update from the implementer, and alice's approval of the spec.",
      route: activity,
      viewport: "desktop",
      theme: "light",
      prepare: async (journey) => {
        if (journey.approval === undefined) throw new Error("the spec approval was not requested");
        await approve(journey.approval);
        await linkPullRequest(journey, SAVED_CART);
        for (const status of PHASE_STATUSES) await setStatus(journey, status);
        await accept(journey, SAVED_CART);
      },
      ready: async (page) => {
        await titled(page, SAVED_CART.title);
        await expect(page.getByRole("list", { name: "Issue activity" })).toContainText(
          "updated the issue"
        );
        await reviewGroupSettled(page);
      },
      steps: headerOnTop,
    },
    {
      id: "pull-request",
      alt: "The issue header, with the pull request Legion opened linked in it as acme/storefront#42.",
      route: (journey) => `/issues/${journey.key}`,
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await titled(page, SAVED_CART.title);
      },
      steps: pullRequestInHeader,
      element: (page) => page.getByTestId("issue-header"),
    },
    {
      id: "signed-off",
      alt: "The issue closed as Done, with the architect's acceptance on it.",
      route: conversation,
      viewport: "desktop",
      theme: "light",
      prepare: async (journey) => {
        await enterVerifying(journey);
        await closeOnChecks(journey);
      },
      ready: async (page) => {
        await expect(turns(page)).toContainText("Signed off.");
        await expect(statusOf(page)).toHaveAttribute("data-issue-status", "done");
        await reviewGroupSettled(page);
      },
      steps: headerOnTop,
    },
    {
      id: "daily-report",
      alt: "The project's Legion daily report issue, parked in Icebox, with the controller's report for the day: the issue Legion finished and its pull request, nothing running, and the free slots.",
      route: (journey) => `/issues/${journey.report}/conversation`,
      viewport: "desktop",
      theme: "light",
      prepare: async (journey) => {
        journey.report = (await postDailyReport([{ example: SAVED_CART, issue: journey }])).key;
      },
      ready: async (page) => {
        await titled(page, "Legion daily report");
        await expect(statusOf(page)).toHaveAttribute("data-issue-status", "icebox");
        await expect(turns(page)).toContainText("Finished:");
        await reviewGroupSettled(page);
      },
    },
  ],
};

export default legion;
