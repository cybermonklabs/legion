// Handing an issue to Legion and getting it back ready to merge: a finished issue first, then the
// next one handed over, its questions and spec approval answered in the Inbox, and its status
// following the phases to the merge. Rebuild it with the command in docs/site/media/README.md. Each
// narration line was written to its measured clip and starts at the cue it names, once that moment
// is on screen.
import type { Page } from "@playwright/test";

import { expect } from "../harness";
import {
  accept,
  admit,
  DELIVERY_DATE,
  decisionAnswered,
  file,
  finish,
  linkPullRequest,
  markRequirements,
  PHASE_STATUSES,
  requestSpecApproval,
  SAVED_CART,
  seedProject,
  setStatus,
  statusOf,
  type Tracked,
  writeDesign,
} from "../legion/journey";
import { highlight, linger, pointTo, ring, scrollBy, type Walkthrough } from "../recording";

interface Seeded {
  /** The issue Legion has already taken to done. */
  readonly done: Tracked;
  /** The issue handed over on camera. */
  readonly next: Tracked;
}

/** A finished issue for the video to open on, and the next one, filed and not yet handed over.
 *  Each spec marks its requirements, as the human who files it states them. */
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

/** Opens an issue's Conversation with its header, and so its status, at the top of the screen:
 *  the tab opens scrolled to what is new since the viewer last read it. */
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
        { at: "merge", text: "and the merge closed it." },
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
        await linger(page, 1.8);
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
        // The title is not the page's only `h1`: the shell's loading skeleton is one, and so is
        // the rendered spec's own top-level heading. Name the title and scope it to the header.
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
        // The daemon admits it, and its architect claims it: the open page hears both.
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
      // Approving the spec answers the last ask waiting on the viewer.
      allowEmpty: ["Inbox empty state"],
      open: async (page, seeded) => {
        await writeDesign(seeded.next, DELIVERY_DATE);
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        // From 1024 px, the frame's width, the Inbox's short row names its question alone; the
        // reading column beside the list draws the question's card.
        await expect(row(page, DECISION)).toBeInViewport({ ratio: 1 });
      },
      act: async (page, seeded, cue) => {
        await linger(page, 0.5);
        const question = row(page, DECISION).getByText(DECISION);
        await highlight(page, question);
        cue("question");
        await linger(page, 1.2);
        // The row opens the design in the reading column, the decision's card in it. The decision
        // offers options and none is picked, so its action reads Ask back until the pick.
        await question.click();
        const view = page.getByTestId("inbox-pane");
        const carrier = view.getByRole("radio", { name: /^Carrier/ });
        await expect(carrier).toBeInViewport({ ratio: 1 });
        await expect(view.getByRole("button", { exact: true, name: "Ask back" })).toBeVisible();
        await highlight(page, carrier);
        await carrier.check();
        cue("pick");
        const answer = view.getByRole("button", { exact: true, name: "Answer" });
        // At the frame's 896 px the column draws its Answer under the window's edge: the reader
        // scrolls the column, under the pointer the pick left in it, until Answer is in view.
        const below = await answer.evaluate(
          (button) => button.getBoundingClientRect().bottom - window.innerHeight
        );
        if (below > -48) await scrollBy(page, below + 48);
        await pointTo(page, answer);
        await answer.click();
        // The last question waiting on the viewer answered, the list beside the column is empty.
        const clear = page.getByText("Nothing needs you");
        await expect(clear).toBeVisible();
        await ring(page, clear);
        cue("answered");
        await linger(page, 1.7);
        // The answer is held on the ask, which reads answered; the one version it writes changes
        // only the block's state, answerer and time, and the architect then asks for approval.
        await decisionAnswered(seeded.next, DELIVERY_DATE);
        const approval = await requestSpecApproval(seeded.next, DELIVERY_DATE);
        const request = page.locator(`[data-inbox-row="${approval}"]`);
        const summary = request.getByText(DELIVERY_DATE.approvalSummary, { exact: false });
        await expect(summary).toBeVisible();
        cue("approval");
        await highlight(page, summary);
        await linger(page, 1.5);
        // The request's row opens in the reading column, whose Approve approves the spec. The
        // ring moves with the pointer at each step, so none is left over a column that replaced
        // its target.
        await summary.click();
        const approve = view.getByRole("button", { exact: true, name: "Approve" });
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
      id: "phases",
      narration: [{ at: "phases", text: "The status follows each phase, with no click from you." }],
      open: async (page, seeded) => {
        await linkPullRequest(seeded.next, DELIVERY_DATE);
        await page.goto(`/issues/${seeded.next.key}`);
        // The pull request is a row of the header's Details, which is closed until the reader
        // opens it.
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
        // The daemon's status writes as the phases run; the open page hears each one. Nothing is
        // pointed at or ringed: the pointer stays off screen, so no one is seen setting a status.
        // (The Conversation would show each write as the daemon's activity line, but it follows
        // its newest turn and scrolls the header, and the status with it, off screen.)
        for (const [index, status] of PHASE_STATUSES.entries()) {
          await setStatus(seeded.next, status);
          await expect(pill).toHaveAttribute("data-issue-status", status);
          if (index === 0) cue("phases");
          await linger(page, 1.1);
        }
        // The architect's acceptance, the last of the default steps, moves the issue to retro.
        await accept(seeded.next, DELIVERY_DATE);
        await expect(pill).toHaveAttribute("data-issue-status", "retro");
        await linger(page, 1.7);
      },
    },
  ],
};

export default legionIssueJourney;
