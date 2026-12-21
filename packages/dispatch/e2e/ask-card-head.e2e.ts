/** @stack real Priority controls and card writes reach the server and are read back. */
import {
  answerAsk,
  createComment,
  createIssue,
  getAsk,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { keptRewrite, rewriteRule, seedProject, seedSurface } from "./ask-card";
import { checkLiveDecision } from "./ask-card-head-fixes-layout";
import { HEAD_WIDTHS, openCardHead, STUB_HEAD_SURFACES } from "./ask-card-head-surfaces";
import { setModelRules } from "./fake-model-helpers";
import { drawer } from "./inbox-drawer";
import { inboxPane, selectRow } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";

const widths = [1440, 1024, 390] as const;
const agent = {
  actor: { id: "e2e-head-controls", kind: "session" as const },
  as: "agent" as const,
};
test.use({ screenshot: "off" });

// SLOW(>=2s): opens the synchronized decision editor at three widths.
test(
  "row 13: the Inbox decision draws the byline above the live editor's question @phone",
  ({ page }, info) => checkLiveDecision(page, info)
);

async function inboxCard(page: Page, id: string, rowId = id): Promise<Locator> {
  await page.goto("/?assignee=everyone");
  await expect(page.locator(`[data-inbox-row="${rowId}"]`)).toBeVisible();
  await selectRow(page, rowId);
  const card = inboxPane(page).locator(`[data-ask-card="${id}"]`).first();
  await expect(card).toBeVisible();
  return card;
}

async function position(part: Locator): Promise<number> {
  await expect(part).toBeVisible();
  // The part is already visible; the box records its drawn position.
  const box = await part.boundingBox();
  if (box === null) throw new Error("the visible card part had no box");
  return box.y;
}

// SLOW(>=2s): seeds five shapes and opens their priority menus at three widths.
test("priority shows and is pressable on every card @phone", async ({ page }) => {
  test.setTimeout(300_000);
  await seedProject();
  const question = await seedSurface("reading pane", { title: "Priority on a question" });
  const decision = await seedSurface("decision block", { title: "Priority on a decision" });
  const answered = await seedSurface("decision block", {
    title: "Priority on an answered decision",
  });
  await answerAsk(
    answered.askId,
    { expected_edited_at: null, selected: ["Run it first"] },
    { login: "alice" }
  );
  await createComment(
    answered.issueKey,
    { ask_id: answered.askId, body: "The decision is ready." },
    agent
  );
  await patchIssue(answered.issueKey, { priority: 0, status: "done" });
  const thread = await seedSurface("reply thread", { title: "Priority on a thread" });
  const approvalIssue = await createIssue({
    assignee: "alice",
    project: "DEMO",
    spec: "# Approval\n\nThe review is ready.\n",
    title: "Priority on an approval",
  });
  const approval = withOpenedAsk(
    await requestApproval(
      approvalIssue.primary_artifact_id,
      { summary: "Review the document" },
      agent
    )
  );
  for (const key of [question.issueKey, decision.issueKey, thread.issueKey, approvalIssue.key]) {
    await patchIssue(key, { priority: 1 });
  }

  for (const width of widths) {
    await page.setViewportSize({ width, height: 900 });
    for (const item of [
      { id: question.askId, key: question.issueKey, kind: "question", where: "inbox" },
      { id: decision.askId, key: decision.issueKey, kind: "decision", where: "inbox" },
      { id: approval.ask.id, key: approvalIssue.key, kind: "approval", where: "inbox" },
      {
        id: answered.askId,
        key: answered.issueKey,
        kind: "answered decision on a done P0 issue",
        where: "reply",
      },
      { id: thread.askId, key: thread.issueKey, kind: "reply thread", where: "reply" },
    ] as const) {
      const frame = await inboxCard(
        page,
        item.id,
        item.where === "reply" ? `reply:${item.id}` : item.id
      );
      const priority = frame.locator("[data-ask-head-priority] button").first();
      await expect(priority, `${item.kind} at ${width}: priority`).toBeVisible();
      await expect(priority, `${item.kind} at ${width}: priority is available`).not.toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await expect(priority).toBeEnabled();
      if (item.kind === "answered decision on a done P0 issue")
        await expect(priority).toContainText("P0");
      await priority.click();
      await expect(
        page.getByRole("listbox", { name: `Priority of ${item.key}` }),
        `${item.kind} at ${width}: menu`
      ).toBeVisible();
      await page.keyboard.press("Escape");
    }
  }
});

// SLOW(>=2s): each case exercises a failed and a successful rewrite and a refused answer.
for (const surface of STUB_HEAD_SURFACES) {
  for (const width of HEAD_WIDTHS) {
    test(`card states keep the question and first control in place on ${surface} at ${width} @phone`, async ({
      page,
    }) => {
      test.setTimeout(120_000);
      await seedProject();
      const source =
        surface === "block" ? "decision block" : surface === "margin" ? "margin" : "reading pane";
      const seed = await seedSurface(source, {
        title: `Fixed head state on ${surface} at ${width}`,
      });
      await patchIssue(seed.issueKey, { priority: 1, status: "in_progress" });
      const frame = await openCardHead(
        page,
        { block: seed, margin: seed, question: seed },
        surface,
        width
      );
      const card = frame
        .locator(`[data-ask-card="${seed.askId}"]`)
        .or(frame.and(page.locator(`[data-ask-card="${seed.askId}"]`)))
        .first();
      const question =
        surface === "block"
          ? frame.locator("[data-proof-block-content]").first()
          : frame.locator("[data-ask-question]").first();
      const firstControl = frame.locator("[data-ask-option]").first();
      const badge = frame.locator("[data-ask-rewrite]").first();
      const resting = { question: await position(question), control: await position(firstControl) };
      const kept = async (state: string, expected = resting) => {
        expect(
          Math.abs((await position(question)) - expected.question),
          `${surface} ${width}px ${state}: question`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs((await position(firstControl)) - expected.control),
          `${surface} ${width}px ${state}: first control`
        ).toBeLessThanOrEqual(1);
      };
      const broken: { options: { label: string }[] } = JSON.parse(await keptRewrite(seed.askId));
      const second = broken.options[1];
      if (second === undefined) throw new Error("the kept rewrite has no second option");
      second.label = "A different option";
      await setModelRules([rewriteRule(JSON.stringify(broken), { delayMs: 2500 })]);
      await firstControl.focus();
      await page.keyboard.press("r");
      await expect(badge).toHaveText("Rewriting…");
      await kept("rewriting");
      await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
      await kept("rewrite failed");
      await setModelRules([
        rewriteRule(await keptRewrite(seed.askId, (text) => text), { delayMs: 2500 }),
      ]);
      await badge.click();
      await expect(badge).toHaveText("Rewriting…");
      await kept("retrying");
      await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
      await kept("rewritten");

      const sent = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      await page.route(`**/api/v1/asks/${seed.askId}/answer`, async (route) => {
        sent.resolve();
        await release.promise;
        await route.fulfill({
          json: { code: "CONFLICT", error: "The answer was refused" },
          status: 409,
        });
      });
      await firstControl.click();
      await kept("option picked");
      const answer = card.locator("[data-ask-action]");
      let beforeAnswer = resting;
      if (surface === "drawer") {
        // At 390 px the click driver scrolls Answer into view before pressing it. Prove that
        // this changes both viewport coordinates by just the drawer's scroll, then check
        // that sending and receiving a refusal cause no further movement.
        const panel = drawer(page);
        const before = await panel.evaluate((element) => element.scrollTop);
        await answer.click({ trial: true });
        const scrolled = (await panel.evaluate((element) => element.scrollTop)) - before;
        beforeAnswer = {
          control: resting.control - scrolled,
          question: resting.question - scrolled,
        };
        await kept("Answer scrolled into view", beforeAnswer);
      }
      await answer.click();
      await sent.promise;
      await kept("answer pending", beforeAnswer);
      release.resolve();
      await expect(frame.getByRole("alert")).toBeVisible();
      await kept("answer refused", beforeAnswer);
      expect((await getAsk(seed.askId)).ask.state).toBe("open");
    });
  }
}
