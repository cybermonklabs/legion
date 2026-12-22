/** @stack real Priority controls and card writes reach the server and are read back. */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  getAsk,
  patchIssue,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { keptRewrite, OPTIONS, rewriteRule, seedProject, seedSurface } from "./ask-card";
import { cardHeadDetailLiveChecks } from "./ask-card-head-fixes-detail";
import { cardHeadLayoutChecks, checkLiveDecision } from "./ask-card-head-fixes-layout";
import {
  auditCardHead,
  DOCUMENT_HEAD_SURFACES,
  expectHeadKind,
  expectHeadOrder,
  HEAD_WIDTHS,
  openCardHead,
  STUB_HEAD_SURFACES,
  seedCardHeads,
} from "./ask-card-head-surfaces";
import { setModelRules } from "./fake-model-helpers";
import { drawer } from "./inbox-drawer";
import { inboxPane, selectRow } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectNothingLater, watchLoad } from "./traffic";

const widths = [1440, 1024, 390] as const;
const agent = {
  actor: { id: "e2e-head-controls", kind: "session" as const },
  as: "agent" as const,
};
test.use({ screenshot: "off" });

// SLOW(>=2s): opens the synchronized decision editor at three widths.
test("row 13: the Inbox decision draws the byline above the live editor's question @phone", ({
  page,
}, info) => checkLiveDecision(page, info));

const layout = cardHeadLayoutChecks();
test.describe("card head layout in documents", () => {
  // Control: move priority to the right end of the issue line.
  test("row 3: priority and urgency stand side by side in the margin and ask block @phone", ({
    page,
  }, info) => layout.documentPriority(page, info));
  // Control: repeat the kind in the byline.
  test("row 13: the document margin and ask block draw their kind once @phone", ({ page }, info) =>
    layout.documentKinds(page, info));
});

const detail = cardHeadDetailLiveChecks();
test("c-fixes 21: Answer and Change answer in Decisions write to Dispatch @phone", async ({
  page,
}) => {
  test.slow();
  await detail.writeDecisionAnswers(page);
});

async function inboxCard(page: Page, id: string, rowId = id): Promise<Locator> {
  await page.goto("/?assignee=everyone");
  await expect(page.locator(`[data-inbox-row="${rowId}"]`)).toBeVisible();
  await selectRow(page, rowId);
  const card = inboxPane(page).locator(`[data-ask-card="${id}"]`).first();
  await expect(card).toBeVisible();
  return card;
}

/** Count each ask read, including each member of a reference-read batch. */
function askHostReads(traffic: ApiRequests, ids: ReadonlySet<string>, listPath: string) {
  const individual: string[] = [];
  const batched: string[] = [];
  const lists: string[] = [];
  const openLists: string[] = [];
  const threadedLists: string[] = [];
  for (const { method, path } of traffic.requests) {
    if (method !== "GET") continue;
    const { pathname, searchParams } = new URL(path, "http://ask-card.test");
    const batch = pathname === "/api/v1/reference-reads";
    for (const read of batch ? searchParams.getAll("read") : [pathname]) {
      const id = /^\/api\/v1\/asks\/([^/?]+)(?:\?|$)/.exec(read)?.[1];
      if (id !== undefined && ids.has(id)) (batch ? batched : individual).push(id);
    }
    if (pathname === listPath) {
      const state = searchParams.get("state");
      const thread = searchParams.get("thread");
      if (state === "all") lists.push(thread ?? "bare");
      if (state === "open") openLists.push(thread ?? "bare");
      if (thread !== null) threadedLists.push(thread);
    }
  }
  return { batched, individual, lists, openLists, threadedLists };
}

for (const surface of [
  { name: "isolated hosts", width: 1024 },
  { name: "desktop composition", width: 1440 },
] as const) {
  // SLOW(>=2s): measure complete loads of both Dashboards and Decisions, plus the desktop control.
  test(`issue ask cards use their list without reading each ask: ${surface.name}`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await seedProject();
    const seed = await seedSurface("reading pane", { title: "One list for issue ask cards" });
    const another = await createAsk(
      seed.issueKey,
      { question: "Another question for this issue", options: [...OPTIONS] },
      agent
    );
    const ids = new Set([seed.askId, another.id]);
    const listPath = `/api/v1/issues/${seed.issueKey}/asks`;
    const traffic = await watchLoad(page);
    await page.setViewportSize({ width: surface.width, height: 900 });
    const margin = page.getByTestId("margin-sheet");
    // Activity has the same review margin but no ask cards of its own.
    await page.goto(`/issues/${seed.issueKey}/activity`);
    if (surface.width === 1024) {
      const openMargin = margin.getByRole("button", { name: /^Open review panel/ });
      await expectNothingLater(page, traffic, () => expect(openMargin).toBeVisible());
      const closed = askHostReads(traffic, ids, listPath);
      expect(closed.individual, "the closed review sheet sends no individual ask read").toEqual([]);
      expect(closed.batched, "the closed review sheet sends no batched ask read").toEqual([]);
      await openMargin.press("Enter");
      await expect(margin).toHaveAttribute("data-expanded", "true");
    }
    await expectNothingLater(page, traffic, async () => {
      for (const id of ids) {
        const card = margin.locator(`[data-ask-card="${id}"]`);
        await expect(card).toBeVisible();
        await card.scrollIntoViewIfNeeded();
      }
    });
    const control = askHostReads(traffic, ids, listPath);
    expect(control.individual, "the companion margin batches its ask reads").toEqual([]);
    expect([...control.batched].sort(), "the open margin must exercise both asks").toEqual(
      [...ids].sort()
    );
    expect(control.lists).not.toContain("1");
    const marginMembers = control.batched;

    for (const route of ["dashboard", "dashboard?issue_page=new", "decisions?issue_page=new"]) {
      const dashboard = route.startsWith("dashboard");
      const composed = surface.width === 1440 && route === "dashboard";
      traffic.reset();
      await page.goto(`/issues/${seed.issueKey}/${route}`);
      await expectNothingLater(page, traffic, async () => {
        for (const id of ids) {
          const host = dashboard
            ? page.getByTestId(`dashboard-item-question-${id}`)
            : page.locator(`[data-row-ask-card="${id}"]`);
          const card = host.locator(`[data-ask-card="${id}"]`);
          await expect(card, route).toBeVisible();
          await card.scrollIntoViewIfNeeded();
          await expect(card.getByRole("button", { name: /^Snooze / })).toBeEnabled();
          if (composed) await expect(margin.locator(`[data-ask-card="${id}"]`)).toBeVisible();
        }
      });
      const reads = askHostReads(traffic, ids, listPath);
      expect(reads.individual, route).toEqual([]);
      if (composed) {
        // The companion margin may batch its own reads, without adding any member or duplicate.
        expect(new Set(reads.batched).size, route).toBe(reads.batched.length);
        expect(
          reads.batched.filter((id) => !marginMembers.includes(id)),
          route
        ).toEqual([]);
      } else {
        expect(reads.batched, route).toEqual([]);
      }
      if (dashboard) {
        expect(reads.openLists, route).toEqual(["bare"]);
        expect(reads.threadedLists, route).toEqual([]);
        expect(reads.lists, route).toContain("bare");
      } else {
        expect(
          reads.lists.filter((shape) => shape === "1"),
          route
        ).toEqual(["1"]);
      }
    }
  });
}

test("issue thread lists show the viewer's saved snooze", async ({ page }) => {
  await seedProject();
  const seed = await seedSurface("reading pane", { title: "A saved snooze on an issue thread" });
  await snoozeAsk(seed.askId, "9999-12-31T00:00:00Z", { login: "alice" });
  const individual: string[] = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (request.method() === "GET" && pathname === `/api/v1/asks/${seed.askId}`) {
      individual.push(pathname);
    }
  });
  for (const surface of ["conversation", "threads"] as const) {
    const card = await openCardHead(
      page,
      { block: seed, margin: seed, question: seed },
      surface,
      1440
    );
    await expect(card.locator("[data-ask-snoozed]")).toHaveText("Snoozed until you clear it");
    await expect(card.getByRole("button", { name: /^Un-snooze / })).toBeEnabled();
    expect(individual, surface).toEqual([]);
  }
});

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
      { id: decision.askId, key: decision.issueKey, kind: "decision", where: "block" },
      { id: decision.askId, key: decision.issueKey, kind: "decision", where: "inbox" },
      { id: approval.ask.id, key: approvalIssue.key, kind: "approval", where: "inbox" },
      {
        id: answered.askId,
        key: answered.issueKey,
        kind: "answered decision on a done P0 issue",
        where: "thread",
      },
      {
        id: answered.askId,
        key: answered.issueKey,
        kind: "answered decision on a done P0 issue",
        where: "reply",
      },
      { id: thread.askId, key: thread.issueKey, kind: "reply thread", where: "reply" },
    ] as const) {
      let frame: Locator;
      if (item.where === "inbox" || item.where === "reply") {
        frame = await inboxCard(
          page,
          item.id,
          item.where === "reply" ? `reply:${item.id}` : item.id
        );
      } else {
        const path = item.where === "block" ? "spec" : `threads/${item.id}?issue_page=new`;
        await page.goto(`/issues/${item.key}/${path}`);
        frame = page.locator(`[data-ask-card="${item.id}"]`).filter({ visible: true }).first();
        await expect(frame, `${item.kind} at ${width}: card`).toBeVisible();
        if (item.where === "block") {
          frame = page.locator('[data-proof-block-type="ask"]').filter({ has: frame }).first();
        }
      }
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
for (const surface of [...STUB_HEAD_SURFACES, ...DOCUMENT_HEAD_SURFACES]) {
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

// SLOW(>=2s): the editor's live socket is needed by the two document hosts.
test("document card heads keep their order and kind at each width @phone", async ({ page }) => {
  test.setTimeout(300_000);
  const scene = await seedCardHeads();
  for (const width of HEAD_WIDTHS) {
    for (const surface of DOCUMENT_HEAD_SURFACES) {
      const frame = await openCardHead(page, scene, surface, width);
      await expectHeadOrder(frame, scene, surface, width);
      await expectHeadKind(frame, surface, width);
    }
  }
});

// SLOW(>=2s): the editor's live socket is needed by the two document hosts.
test("document card heads pass the design audits @phone", async ({ page }) => {
  test.setTimeout(300_000);
  const scene = await seedCardHeads();
  for (const width of HEAD_WIDTHS) {
    for (const surface of DOCUMENT_HEAD_SURFACES) {
      const frame = await openCardHead(page, scene, surface, width);
      await auditCardHead(page, frame, surface, width);
    }
  }
});
