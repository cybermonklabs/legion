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
  approval?: string;
  report?: string;
}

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
const activity = (journey: LegionJourney) => `/issues/${journey.key}/activity`;
const turns = (page: Page) => page.getByRole("list", { name: "Conversation turns" });
async function titled(page: Page, title: string): Promise<void> {
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
}
async function headerOnTop(page: Page): Promise<void> {
  await page.getByTestId("issue-header").evaluate((header) => header.scrollIntoView());
  await expect(page.getByTestId("issue-header")).toBeInViewport({ ratio: 1 });
}

async function pullRequestInDetails(page: Page): Promise<void> {
  const header = page.getByTestId("issue-header");
  const details = header.getByRole("button", { exact: true, name: "Details" });
  await expect(details).toHaveAttribute("aria-expanded", "false");
  await details.click();
  await expect(details).toHaveAttribute("aria-expanded", "true");
  const link = header.getByTestId("issue-details").getByText(`#${SAVED_CART.pullRequest.number}`);
  await link.scrollIntoViewIfNeeded();
  await expect(link).toBeInViewport({ ratio: 1 });
}

const legion: ShotSet<LegionJourney> = {
  set: "legion",
  seed,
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
      alt: "The issue after admission: status In progress, claimed by the issue's architect, with the claim on its Activity tab.",
      route: activity,
      viewport: "desktop",
      theme: "light",
      prepare: admit,
      ready: async (page) => {
        await expect(page.getByTestId("issue-header")).toContainText("SHOP-1 architect");
        await expect(page.getByRole("list", { name: "Issue activity" })).toContainText(
          "claimed the issue"
        );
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
      },
      steps: async (page) => {
        await page
          .locator('[data-dispatch-ask-block="cart-storage"]')
          .evaluate((block) => block.scrollIntoView({ block: "center" }));
      },
    },
    {
      id: "spec-approval",
      alt: "The architect's request to approve the spec, selected in the Inbox's reading column: the version it asks about, with Approve and Request changes in the card's foot at the bottom of the column.",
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
        const pane = page.getByTestId("inbox-pane");
        await expect(page.locator(`[data-inbox-row="${journey.approval}"]`)).toHaveAttribute(
          "data-inbox-selected",
          "true"
        );
        const foot = pane.locator("[data-held-foot]").first();
        await expect(foot.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
        await expect(
          foot.getByRole("button", { exact: true, name: "Request changes" })
        ).toBeVisible();
        await expect(pane.getByRole("region", { name: /^Document version / })).toBeVisible();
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
      },
      steps: headerOnTop,
    },
    {
      id: "pull-request",
      alt: "The issue header with its Details open, and the pull request Legion opened linked there as #42.",
      route: (journey) => `/issues/${journey.key}`,
      viewport: "desktop",
      theme: "light",
      ready: async (page) => {
        await titled(page, SAVED_CART.title);
      },
      steps: pullRequestInDetails,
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
      },
    },
  ],
};

export default legion;
