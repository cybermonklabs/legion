import type { Page } from "@playwright/test";

import { dispatchApi, expect } from "../harness";
import {
  accept,
  admit,
  closeOnChecks,
  DELIVERY_DATE,
  decisionAnswered,
  file,
  finish,
  linkPullRequest,
  markRequirements,
  requestSpecApproval,
  SAVED_CART,
  seedProject,
  statusOf,
  type Tracked,
  writeDesign,
} from "../legion/journey";
import { highlight, linger, pointTo, ring, type Walkthrough } from "../recording";

interface Seeded {
  readonly done: Tracked;
  readonly next: Tracked;
}

async function seed(): Promise<Seeded> {
  await seedProject(["SHOP-1", "SHOP-2"]);
  const done = await file(SAVED_CART);
  await markRequirements(done, SAVED_CART);
  await finish(done, SAVED_CART);
  const next = await file(DELIVERY_DATE);
  await markRequirements(next, DELIVERY_DATE);
  if (done.key !== "SHOP-1" || next.key !== "SHOP-2") {
    throw new Error(`legion-issue-journey: the seed made ${done.key} and ${next.key}`);
  }
  return { done, next };
}

const header = (page: Page) => page.getByTestId("issue-header");
const turns = (page: Page) => page.getByRole("list", { name: "Conversation turns" });
const row = (page: Page, text: string) =>
  page.locator("[data-inbox-row]").filter({ hasText: text });
const DECISION = "Where should the delivery dates come from?";

async function openConversation(page: Page, issue: Tracked): Promise<void> {
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(turns(page)).toBeVisible();
  await header(page).evaluate((element) => element.scrollIntoView());
  await expect(header(page)).toBeInViewport({ ratio: 1 });
}

const legionIssueJourney: Walkthrough<Seeded> = {
  title: "Hand an issue to Legion",
  seed,
  pronounce: { Todo: "to-do" },
  sections: [
    {
      id: "done",
      narration: [
        { at: 0.3, text: "Legion took this issue to done:" },
        { at: "signoff", text: "its architect accepted the change," },
        { at: "merge", text: "and it closed when its checks passed." },
      ],
      open: async (page, seeded) => {
        await openConversation(page, seeded.done);
        await expect(statusOf(page)).toHaveAttribute("data-issue-status", "done");
        await expect(turns(page)).toContainText("Signed off.");
      },
      act: async (page, _seeded, cue) => {
        await linger(page, 0.6);
        await highlight(page, statusOf(page));
        cue("status");
        await linger(page, 1.2);
        await highlight(page, turns(page).getByText(/^Signed off\./));
        cue("signoff");
        await linger(page, 2);
        await highlight(page, statusOf(page));
        cue("merge");
        await linger(page, 3);
      },
    },
    {
      id: "handover",
      narration: [
        { at: 0.3, text: "To hand Legion an issue," },
        { at: "label", text: "add the legion label" },
        { at: "todo", text: "and set it to Todo." },
        { at: "admitted", text: "Legion admits it and claims it." },
      ],
      open: async (page, seeded) => {
        await page.goto(`/issues/${seeded.next.key}`);
        await expect(
          header(page).getByRole("heading", { level: 1, name: DELIVERY_DATE.title })
        ).toBeVisible();
      },
      act: async (page, seeded, cue) => {
        await linger(page, 0.7);
        const labels = page.getByRole("button", { name: "Edit labels" });
        await pointTo(page, labels);
        await labels.click();
        const legion = page.getByRole("option", { exact: true, name: "legion" });
        await pointTo(page, legion);
        cue("label");
        await legion.click();
        await expect(legion).toHaveAttribute("aria-selected", "true");
        await linger(page, 0.4);
        await pointTo(page, labels);
        await labels.click();
        await expect(header(page).getByText("legion", { exact: true })).toBeVisible();
        const status = statusOf(page);
        await pointTo(page, status);
        await status.click();
        const todo = page.getByRole("option", { exact: true, name: "Todo" });
        await pointTo(page, todo);
        await todo.click();
        cue("todo");
        await expect(status).toHaveAttribute("data-issue-status", "todo");
        await linger(page, 1.8);
        await admit(seeded.next);
        await expect(status).toHaveAttribute("data-issue-status", "in_progress");
        const claim = header(page).getByText(`${seeded.next.key} architect`);
        await expect(claim).toBeVisible();
        cue("admitted");
        await ring(page, claim);
        await linger(page, 2);
      },
    },
    {
      id: "inbox",
      narration: [
        { at: 0.3, text: "The architect's questions come to your Inbox." },
        { at: "pick", text: "Pick an answer," },
        { at: "answered", text: "and once every one is answered," },
        { at: "approval", text: "it asks you to approve the spec." },
        { at: "approve", text: "Approve it," },
        { at: "clear", text: "and it's clear." },
      ],
      allowEmpty: ["Inbox empty state"],
      open: async (page, seeded) => {
        await writeDesign(seeded.next, DELIVERY_DATE);
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        await expect(row(page, DECISION)).toBeInViewport({ ratio: 1 });
      },
      act: async (page, seeded, cue) => {
        await linger(page, 0.5);
        const question = row(page, DECISION).getByText(DECISION);
        await highlight(page, question);
        cue("question");
        await linger(page, 1.2);
        await question.click();
        const view = page.getByTestId("inbox-pane");
        const carrier = view.getByRole("radio", { name: /^Carrier/ });
        await expect(carrier).toBeInViewport({ ratio: 1 });
        await expect(view.getByRole("button", { exact: true, name: "Ask back" })).toBeVisible();
        await highlight(page, carrier);
        await carrier.check();
        cue("pick");
        const answer = view.getByRole("button", { exact: true, name: "Answer" });
        await pointTo(page, answer);
        await answer.click();
        const clear = page.getByText("Nothing needs you");
        await expect(clear).toBeVisible();
        await ring(page, clear);
        cue("answered");
        await linger(page, 1.7);
        await decisionAnswered(seeded.next, DELIVERY_DATE);
        const { getArtifactText } = await dispatchApi();
        await expect
          .poll(async () => (await getArtifactText(seeded.next.spec)).unsettled)
          .toBe(false);
        const approval = await requestSpecApproval(seeded.next, DELIVERY_DATE);
        const request = page.locator(`[data-inbox-row="${approval}"]`);
        const summary = request.getByText(DELIVERY_DATE.approvalSummary, { exact: false });
        await expect(summary).toBeVisible();
        cue("approval");
        await highlight(page, summary);
        await linger(page, 1.5);
        await summary.click();
        const readingRow = page.locator(`[data-inbox-reading-row="${approval}"]`);
        const more = readingRow.getByRole("button", { exact: true, name: "More" });
        await pointTo(page, more);
        await more.click();
        const approve = readingRow
          .locator("[data-inbox-more-menu]")
          .getByRole("button", { exact: true, name: "Approve" });
        await highlight(page, approve);
        cue("approve");
        await approve.click();
        await expect(request).toHaveCount(0);
        await expect(clear).toBeVisible();
        await highlight(page, clear);
        await linger(page, 0.4);
        cue("clear");
        await linger(page, 1.6);
      },
    },
    {
      id: "close",
      narration: [{ at: "closed", text: "It closes when its checks pass, with no click from you." }],
      open: async (page, seeded) => {
        await linkPullRequest(seeded.next, DELIVERY_DATE);
        await page.goto(`/issues/${seeded.next.key}`);
        const details = header(page).getByRole("button", { exact: true, name: "Details" });
        await expect(details).toHaveAttribute("aria-expanded", "false");
        await details.click();
        await expect(details).toHaveAttribute("aria-expanded", "true");
        await expect(
          header(page)
            .getByTestId("issue-details")
            .getByText(`#${DELIVERY_DATE.pullRequest.number}`)
        ).toBeVisible();
        await expect(page.getByRole("heading", { name: "Acceptance criteria" })).toBeVisible();
      },
      act: async (page, seeded, cue) => {
        await linger(page, 0.4);
        const pill = statusOf(page);
        await accept(seeded.next, DELIVERY_DATE);
        await expect(pill).toHaveAttribute("data-issue-status", "in_progress");
        await linger(page, 0.8);
        await closeOnChecks(seeded.next);
        await expect(pill).toHaveAttribute("data-issue-status", "done");
        cue("closed");
        await linger(page, 4.2);
      },
    },
  ],
};

export default legionIssueJourney;
