import { sessionIds } from "@legion/dispatch-e2e/session-ids";
import type { Page } from "@playwright/test";

import { type DispatchWorkspace, dispatchApi, expect, seedDispatchWorkspace } from "../harness";
import { highlight, linger, pointTo, ring, scrollBy, type Walkthrough } from "../recording";

const ISSUE_TITLE = "Retry failed webhook deliveries";
const ISSUE_KEY = "CORE-8";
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
const blockedOnYou = (page: Page, count = "\\d+") =>
  page.getByRole("button", { name: new RegExp(`^Blocked on you: ${count} items?\\b`) });
const specLink = (page: Page) =>
  alertRow(page).getByRole("link", { name: `${ISSUE_KEY} ${ISSUE_TITLE}` });
const readingView = (page: Page) => page.getByTestId("inbox-reading-view");
const answeredBlock = (page: Page) => page.locator('[data-dispatch-ask-block="retry-limit"]');

async function blockedOnYouCount(page: Page): Promise<number> {
  const name = await blockedOnYou(page).getAttribute("aria-label");
  const count = Number(/^Blocked on you: (\d+)/.exec(name ?? "")?.[1]);
  if (!Number.isInteger(count)) throw new Error(`answer-an-ask: no count in "${name}"`);
  return count;
}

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
        await expect(blockedOnYou(page)).toBeInViewport({ ratio: 1 });
        await expect(
          retryRow(page).getByText("How many times should a failed delivery be retried?")
        ).toBeInViewport({ ratio: 1 });
      },
      act: async (page, _seeded, cue) => {
        const countBefore = await blockedOnYouCount(page);
        await linger(page, 1.5);
        const question = retryRow(page).getByText(
          "How many times should a failed delivery be retried?"
        );
        await pointTo(page, question);
        await linger(page, 1.7);
        await question.click();
        const card = readingView(page).locator('[data-dispatch-ask-block="retry-limit"]');
        await expect(card).toBeVisible();
        const scroller = readingView(page).getByTestId("inbox-pane-scroller");
        await pointTo(page, scroller);
        const [view, box] = await Promise.all([scroller.boundingBox(), card.boundingBox()]);
        if (view === null || box === null) throw new Error("the question's card is not rendered");
        if (box.y > view.y + 8) await scrollBy(page, box.y - view.y - 8);
        await pointTo(page, card.getByRole("button", { exact: true, name: "Planner" }));
        cue("asker");
        await linger(page, 1.45);
        const askBack = card.getByRole("button", { exact: true, name: "Ask back" });
        await pointTo(page, askBack);
        cue("ask-back");
        await linger(page, 2.3);
        const three = card.getByRole("radio", { name: /^Three times/ });
        await pointTo(page, three);
        cue("pick");
        await three.check();
        const answer = card.getByRole("button", { exact: true, name: "Answer" });
        await expect(answer).toBeVisible();
        const note = card.getByLabel("Your answer");
        await pointTo(page, note);
        await note.click();
        await note.pressSequentially(NOTE, { delay: 40 });
        await pointTo(page, answer);
        cue("answer");
        await answer.click();
        await expect(answeredBlock(page)).toContainText("Answered by alice");
        const back = page.getByRole("button", { name: "Back to the Inbox list" });
        await pointTo(page, back);
        await back.click();
        await expect(retryRow(page)).toHaveCount(0);
        await expect(blockedOnYou(page, String(countBefore - 1))).toBeVisible();
        await ring(page, blockedOnYou(page));
        await linger(page, 1.5);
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
        await page.mouse.move(MARGIN.x, MARGIN.y);
        await linger(page, 0.5);
        const box = await block.boundingBox();
        const viewport = page.viewportSize();
        if (box === null || viewport === null) throw new Error("the decision is not rendered");
        const below = box.y + box.height - (viewport.height - 100);
        if (below > 0) await scrollBy(page, below);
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
        await linger(page, 1);
      },
    },
  ],
};

export default answerAnAsk;
