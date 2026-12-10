// Answering an agent's ask from the Inbox, and where the answer lands. Rebuild it with the command
// in docs/site/media/README.md. Each narration line was written to its measured clip and starts
// at the cue it names, once that moment is on screen.
import { sessionIds } from "@legion/dispatch-e2e/session-ids";
import type { Page } from "@playwright/test";

import { type DispatchWorkspace, dispatchApi, expect, seedDispatchWorkspace } from "../harness";
import { highlight, linger, pointTo, ring, scrollBy, type Walkthrough } from "../recording";

const ISSUE_TITLE = "Retry failed webhook deliveries";
/** The key the seed's issue gets, which the narration names as the Inbox shows it. */
const ISSUE_KEY = "CORE-8";
/** The spec alice files: what is wrong, and the requirements the fix must meet. The Spec tab marks
 *  each requirement on its own block of the document (`web/src/features/doc/requirement-marks.tsx`),
 *  and a spec that marks none shows no mark at all, which a capture refuses. */
const SPEC =
  `# ${ISSUE_TITLE}\n\n` +
  "When a customer's endpoint answers with an error, the delivery is dropped. Retry it with " +
  "backoff, and tell the endpoint's owner when it keeps failing.\n\n" +
  "## Requirements\n\n" +
  ":::requirement{#r1}\n" +
  "A delivery the customer's endpoint answers with an error is tried again with backoff rather " +
  "than dropped.\n:::\n\n" +
  ":::requirement{#r2}\n" +
  "The endpoint's owner is told when deliveries to it keep failing.\n:::\n";
const REQUIREMENTS = 2;
/** The Planner's two decisions, written into the spec one after the other. The Inbox lists the
 *  newer first, so the retry limit is the one answered on camera, and the alert channel is the
 *  next question on the same spec, whose link opens it. */
const ALERT_CHANNEL =
  ':::ask{#alert-channel urgency="med" multiple="false"}\n' +
  "Where should the endpoint's owner hear about failures?\n\n" +
  "- Email: to the address on the account\n" +
  "- Dashboard: a banner on the endpoint's page\n:::\n";
const RETRY_LIMIT =
  ':::ask{#retry-limit urgency="high" multiple="false"}\n' +
  "How many times should a failed delivery be retried?\n\n" +
  "- Three times: over about an hour, then alert the owner\n" +
  "- Until it succeeds: backing off up to a day between tries\n:::\n";
const NOTE = "An hour rides out a deploy or a restart; past that, the owner should know.";

interface Seeded extends DispatchWorkspace {
  readonly webhooks: string;
}

async function seed(): Promise<Seeded> {
  const workspace = await seedDispatchWorkspace();
  const api = await dispatchApi();
  const planner = {
    actor: { id: sessionIds.planner, kind: "session", origin: { session_title: "Planner" } },
    as: "agent",
  } as const;
  const issue = await api.createIssue({ project: "CORE", spec: SPEC, title: ISSUE_TITLE });
  if (issue.key !== ISSUE_KEY) {
    throw new Error(`answer-an-ask: the narration names ${ISSUE_KEY}, the seed made ${issue.key}`);
  }
  // The Spec tab reads the requirements out of the block index, which the accepted write fills.
  await expect
    .poll(async () => (await api.getIssueCoverage(issue.key)).requirements?.length ?? 0)
    .toBe(REQUIREMENTS);
  await api.patchIssue(issue.key, { priority: 1, status: "in_progress" });
  for (const [count, block] of [ALERT_CHANNEL, RETRY_LIMIT].entries()) {
    await api.editArtifact(
      issue.primary_artifact_id,
      { ops: [{ after: "end", markdown: block, op: "insert" }] },
      planner
    );
    // Each block becomes an ask once the document service settles the edit; waiting for it
    // before the next edit gives the two asks the order the Inbox lists them in.
    await expect
      .poll(async () => (await api.getIssue(issue.key)).open_asks?.length ?? 0, { timeout: 15_000 })
      .toBe(count + 1);
  }
  const asks = (await api.getIssue(issue.key)).open_asks ?? [];
  if (asks.some((ask) => ask.author.kind !== "session" || ask.author.id !== sessionIds.planner)) {
    throw new Error(`answer-an-ask: the decisions are not the Planner's: ${JSON.stringify(asks)}`);
  }
  return { ...workspace, webhooks: issue.key };
}

const row = (page: Page, question: string) =>
  page.locator("[data-inbox-row]").filter({ hasText: question });
const retryRow = (page: Page) => row(page, "How many times should a failed delivery be retried?");
const alertRow = (page: Page) =>
  row(page, "Where should the endpoint's owner hear about failures?");
/** The Inbox's count of what waits on the viewer: its Blocked on you control in the row of
 *  controls, found by its role and its accessible name, the words of the banner it replaced
 *  (`Blocked on you: 2 items, oldest 3m`), which also carries the count the control draws. */
const blockedOnYou = (page: Page, count = "\\d+") =>
  page.getByRole("button", { name: new RegExp(`^Blocked on you: ${count} items?\\b`) });
/** The next question's issue link, which opens the spec both questions are written in. */
const specLink = (page: Page) =>
  alertRow(page).getByRole("link", { name: `${ISSUE_KEY} ${ISSUE_TITLE}` });
/** Below 1280 px, the frame's width included, the Inbox's short row only names its question:
 *  the reading view the row opens in place of the list draws the question's spec, and its
 *  decision block's card in it. */
const readingView = (page: Page) => page.getByTestId("inbox-reading-view");
const answeredBlock = (page: Page) => page.locator('[data-dispatch-ask-block="retry-limit"]');

async function blockedOnYouCount(page: Page): Promise<number> {
  const name = await blockedOnYou(page).getAttribute("aria-label");
  const count = Number(/^Blocked on you: (\d+)/.exec(name ?? "")?.[1]);
  if (!Number.isInteger(count)) throw new Error(`answer-an-ask: no count in "${name}"`);
  return count;
}

/** The spec page's left margin, level with where the Inbox's click on the issue link left the
 *  pointer: nothing there takes a hover as the page scrolls under it. */
const MARGIN = { x: 6, y: 249 } as const;

const answerAnAsk: Walkthrough<Seeded> = {
  title: "Answer an ask",
  seed,
  sections: [
    {
      id: "inbox",
      narration: [
        { at: 0.4, text: "Your Inbox holds the questions agents are waiting on you to answer." },
        { at: "asker", text: "This one is the Planner's." },
        { at: "ask-back", text: "Unclear? Ask back." },
        { at: "pick", text: "Pick an option, and give your reason in a note." },
        { at: "answer", text: "Answer, and it leaves your Inbox." },
        { at: "open", text: `${ISSUE_KEY}'s spec keeps your answer.` },
        { at: "click", text: "Open it from here." },
      ],
      open: async (page) => {
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        // The payoff is the first frame: the count, the heading and the Planner's question.
        await expect(blockedOnYou(page)).toBeInViewport({ ratio: 1 });
        await expect(
          retryRow(page).getByText("How many times should a failed delivery be retried?")
        ).toBeInViewport({ ratio: 1 });
      },
      act: async (page, _seeded, cue) => {
        const countBefore = await blockedOnYouCount(page);
        await linger(page, 1.5);
        // The pointer moves to the question as the first line names it, and its click opens the
        // reading view on the question's spec.
        const question = retryRow(page).getByText(
          "How many times should a failed delivery be retried?"
        );
        await pointTo(page, question);
        await linger(page, 1.7);
        await question.click();
        const card = readingView(page).locator('[data-dispatch-ask-block="retry-limit"]');
        await expect(card).toBeVisible();
        // The pointer moves onto the spec's own scroll box, which scrolls under the wheel, and
        // one visible scroll brings the question's card to its top.
        const scroller = readingView(page).getByTestId("inbox-pane-scroller");
        await pointTo(page, scroller);
        const [view, box] = await Promise.all([scroller.boundingBox(), card.boundingBox()]);
        if (view === null || box === null) throw new Error("the question's card is not rendered");
        if (box.y > view.y + 8) await scrollBy(page, box.y - view.y - 8);
        await pointTo(page, card.getByRole("button", { exact: true, name: "Planner" }));
        cue("asker");
        await linger(page, 1.45);
        // Until an option is picked the card's action asks back in one press: the pointer rests
        // on it as the line names it.
        const askBack = card.getByRole("button", { exact: true, name: "Ask back" });
        await pointTo(page, askBack);
        cue("ask-back");
        await linger(page, 2.3);
        const three = card.getByRole("radio", { name: /^Three times/ });
        await pointTo(page, three);
        cue("pick");
        await three.check();
        // The pick turns the action into Answer, and the box into the answer's note.
        const answer = card.getByRole("button", { exact: true, name: "Answer" });
        await expect(answer).toBeVisible();
        const note = card.getByLabel("Your answer");
        await pointTo(page, note);
        await note.click();
        await note.pressSequentially(NOTE, { delay: 40 });
        // The pointer reaches Answer as the typing ends, and the line names Answer as it is
        // clicked.
        await pointTo(page, answer);
        cue("answer");
        await answer.click();
        // The view moves on to the next question; the pointer takes it back to the list, where
        // the question is gone and the Inbox's own count, one lower, is ringed.
        await expect(answeredBlock(page)).toContainText("Answered by alice");
        const back = page.getByRole("button", { name: "Back to the Inbox list" });
        await pointTo(page, back);
        await back.click();
        await expect(retryRow(page)).toHaveCount(0);
        await expect(blockedOnYou(page, String(countBefore - 1))).toBeVisible();
        await ring(page, blockedOnYou(page));
        await linger(page, 1.5);
        // The ring moves to the next question's issue link, which opens the same spec, as its
        // line names the spec; the pointer goes to the link as the next line says to open it, and
        // the click ends the clip, so the next section opens on the loaded spec rather than on
        // its loading skeleton.
        cue("open");
        const open = specLink(page);
        await ring(page, open);
        await linger(page, 2.8);
        cue("click");
        await pointTo(page, open);
        await linger(page, 0.6);
        await open.click();
      },
    },
    {
      id: "spec",
      narration: [
        { at: "block", text: "The decision block keeps the option you picked," },
        { at: "note", text: "your reason," },
        { at: "who", text: "and who answered." },
      ],
      open: async (page, seeded) => {
        await page.goto("/");
        await specLink(page).click();
        await page.waitForURL(new RegExp(`/issues/${seeded.webhooks}`));
        await expect(answeredBlock(page)).toContainText("Answered by alice");
        await linger(page, 0.6);
      },
      act: async (page, _seeded, cue) => {
        const block = answeredBlock(page);
        // The pointer leaves the content for the margin before the page scrolls under it, so
        // nothing hovers.
        await page.mouse.move(MARGIN.x, MARGIN.y);
        await linger(page, 0.5);
        // One visible scroll brings the whole answered block above the review sheet's handle.
        const box = await block.boundingBox();
        const viewport = page.viewportSize();
        if (box === null || viewport === null) throw new Error("the decision is not rendered");
        const below = box.y + box.height - (viewport.height - 100);
        if (below > 0) await scrollBy(page, below);
        // The ring follows the line: the block, the option, the reason, then who answered. Each
        // next ring starts gliding as the words before it end.
        await highlight(page, block);
        cue("block");
        await linger(page, 0.8);
        await highlight(page, block.locator('ul[aria-label="Options"] li[data-selected="true"]'));
        await linger(page, 1.25);
        await highlight(page, block.getByText(NOTE, { exact: true }));
        cue("note");
        await linger(page, 0.4);
        await highlight(page, block.getByText(/Answered by alice/));
        cue("who");
        // The clip ends just after the line.
        await linger(page, 1);
      },
    },
  ],
};

export default answerAnAsk;
