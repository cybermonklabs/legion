import type { Route } from "@playwright/test";
import { createAsk, createIssue, createProject, editArtifact, getAsk, getIssueDecisions } from "./api";
import { askNow, badgeOf, keptRewrite, pressMenuItem, rewriteRule, rewriteText } from "./ask-card";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { tabTo } from "./foundation-tooltip-driver";
import { readHeaderSurface, type HeaderReading, type HeaderScenario, type HeaderSurface } from "./foundation-state-driver";
import { expect, type Locator } from "./test";

const ASK_KEY = "features/ask-body/AskHeader.tsx::DrawnAskHeader";
const BASE_ASK_KEY = "features/ask-body/AskHeader.tsx::CardAskHeader";
const DECISION_KEY = "features/decision-card/DecisionCard.tsx::DecisionCard";
const QUESTION = "Does this header hold its place?";
const REWRITTEN = "Will this header hold its place?";
const OPTIONS = [{ label: "Keep" }, { label: "Change" }];
const WRITER = {
  actor: {
    kind: "session" as const,
    id: "header-states-writer",
    origin: { session_title: "Header states writer" },
  },
  as: "agent" as const,
};

async function expectAskOrder(header: Locator, width: number, state: string): Promise<void> {
  const label = `${ASK_KEY} ${state} ${width}px order`;
  const issue = header.locator('[data-place="issue"]');
  const link = issue.getByRole("link");
  await expect(link, `${label}: issue key and title`).toHaveText(/STAT-1 Header state issue/u);
  const mark = issue.locator("[data-status-mark]");
  await expect(mark, `${label}: issue status mark before key`).toHaveCount(1);
  const order = await header.evaluate((element) => {
    const issue = element.querySelector('[data-place="issue"]');
    const urgency = element.querySelector('[data-place="urgency"]');
    const status = element.querySelector('[data-place="status"]');
    const kind = element.querySelector('[data-place="kind"]');
    const mark = issue?.querySelector("[data-status-mark]");
    const key = issue?.querySelector(".tabular-nums");
    const precedes = (one: Element | null | undefined, two: Element | null | undefined) =>
      one != null &&
      two != null &&
      (one.compareDocumentPosition(two) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    const rect = (part: Element | null) => {
      if (part === null) throw new Error("Missing ordered ask header part");
      const box = part.getBoundingClientRect();
      return {
        x: box.x,
        y: box.y,
        right: box.right,
        bottom: box.bottom,
        width: box.width,
        height: box.height,
      };
    };
    if (!issue || !urgency || !status || !kind) throw new Error("Missing ask header places");
    return {
      dom: precedes(mark, key) && precedes(issue, urgency) && precedes(urgency, status),
      issue: rect(issue),
      urgency: rect(urgency),
      status: rect(status),
      kind: rect(kind),
      mark: rect(mark ?? null),
      key: rect(key ?? null),
      kindFont: Number.parseFloat(getComputedStyle(kind.firstElementChild ?? kind).fontSize),
      issueFont: Number.parseFloat(getComputedStyle(issue).fontSize),
    };
  });
  expect(order.dom, `${label}: issue mark, issue key/title, priority, record state`).toBe(true);
  for (const [first, second, name] of [
    [order.issue, order.urgency, "issue before priority"],
    [order.urgency, order.status, "priority before record state"],
  ] as const) {
    expect(
      first.bottom <= second.y + 1 || (Math.abs(first.y - second.y) <= 1 && first.right <= second.x + 1),
      `${label}: ${name}`
    ).toBe(true);
  }
  expect(
    Math.abs(order.kind.y - order.issue.y),
    `${label}: kind is on the first line`
  ).toBeLessThanOrEqual(1);
  expect(order.mark.right, `${label}: issue status mark is drawn before its key`).toBeLessThanOrEqual(
    order.key.x + 1
  );
  expect(order.kind.x, `${label}: kind is at the first line's right end`).toBeGreaterThanOrEqual(order.issue.right - 1);
  expect(order.kindFont, `${label}: kind is no larger than the other words`).toBeLessThanOrEqual(order.issueFont);
  await expect(header.locator('[data-place="urgency"]'), `${label}: issue priority`).toContainText("P1");
  await expect(header.locator('[data-place="status"] [data-status-subplace="record"]'), `${label}: ask record state`).toHaveText("Open");
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: ASK_KEY,
    completion: { mode: "mounted", anchor: ASK_KEY },
    baseKeys: [BASE_ASK_KEY],
    async mount(page, width, mode) {
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({ project: "STAT", title: "Header state issue", priority: 1, assignee: "alice", spec: "Header state fixture." });
      const ask = await createAsk(issue.key, { question: QUESTION, options: OPTIONS, urgency: "high" }, WRITER);
      await page.goto(`/issues/${issue.key}/conversation`);
      const root = page.locator(`[data-turn] [data-ask-card="${ask.id}"]`);
      await expect(root, `${ASK_KEY}: one card in the conversation turn`).toHaveCount(1);
      await expect(root, `${ASK_KEY} idle ${width}px seeded card`).toBeVisible();
      const header = root.locator("[data-ask-header] .design-card-header");
      const legacy = root.locator("[data-ask-card-end]");
      const base: HeaderSurface = {
        root,
        header: legacy,
        title: root.locator("[data-ask-question]"),
        firstControl: legacy.getByRole("button").first(),
        fields: [
          { id: "kind", place: "kind", locator: legacy.getByText("question", { exact: true }) },
          { id: "asker", place: "who", locator: legacy.locator('[data-ask-asker-name]:not([aria-hidden="true"])'), expected: WRITER.actor.origin.session_title },
          { id: "asked-at", place: "time", locator: legacy.locator("time") },
          { id: "record-state", place: "status", locator: legacy.locator("[data-ask-state-label]") },
          { id: "copy", place: "actions", locator: legacy.getByRole("button", { name: /copy/iu }).first() },
        ],
      };
      const surface: HeaderSurface = {
        root,
        header,
        title: root.locator("[data-ask-question]"),
        firstControl: header.locator('[data-place="issue"]').getByRole("link"),
        fields: [
          { id: "issue", place: "issue", locator: header.locator('[data-place="issue"]').getByRole("link") },
          { id: "priority", place: "urgency", locator: header.locator('[data-place="urgency"]') },
          { id: "kind", place: "kind", locator: header.locator('[data-place="kind"]') },
          { id: "asker", place: "who", locator: header.locator('[data-ask-asker-name]:not([aria-hidden="true"])'), expected: WRITER.actor.origin.session_title },
          { id: "asked-at", place: "time", locator: header.locator("time") },
          { id: "record-state", place: "status", locator: header.locator("[data-ask-state-label]") },
          { id: "copy", place: "actions", locator: root.getByRole("button", { name: /copy/iu }).first() },
        ],
      };
      if (mode === "base") return { ...base, base, aliases: { [ask.created_at]: "{ask-created-at}" } };
      await expectAskOrder(header, width, "idle");
      const form = root.locator(`[data-ask-answer-form="${ask.id}"]`);
      const box = form.getByRole("textbox");
      await box.fill("Which header should keep its place?");
      const send = form.getByRole("button", { name: /^(?:Ask back|Sending…)$/u });
      const badge = badgeOf(root);
      return {
        ...surface,
        base,
        aliases: { [ask.created_at]: "{ask-created-at}" },
        assertState: (state) => expectAskOrder(header, width, state),
        async rewrite(observe) {
          const invalid = rewriteRule(
            rewriteText(QUESTION, [{ label: "Wrong" }, { label: "Change" }])
          );
          await setModelRules([{ ...invalid, reply: { ...invalid.reply, held: true } }]);
          const rewriteUrl = `**/asks/${ask.id}/rewrites`;
          const postHeld = Promise.withResolvers<void>();
          const releasePost = Promise.withResolvers<void>();
          const postHandled = Promise.withResolvers<void>();
          let postStarted = false;
          const holdPost = async (route: Route) => {
            if (route.request().method() !== "POST" || postStarted) return route.continue();
            postStarted = true;
            postHeld.resolve();
            try {
              await releasePost.promise;
              await route.continue();
            } finally {
              postHandled.resolve();
            }
          };
          await page.route(rewriteUrl, holdPost);
          const started = page.waitForResponse((response) => response.url().endsWith(`/asks/${ask.id}/rewrites`) && response.request().method() === "POST");
          try {
            await pressMenuItem(root, "rewrite");
            await postHeld.promise;
            await expect(badge).toHaveText("Rewriting…");
            await expect(badge).toHaveRole("status");
            await expect(badge.getByRole("button")).toHaveCount(0);
            await observe("rewriting");
          } finally {
            releasePost.resolve();
            if (postStarted) await postHandled.promise;
            await page.unroute(rewriteUrl, holdPost);
          }
          expect((await started).ok(), `${ASK_KEY} rewriting ${width}px: real rewrite accepted`).toBe(true);
          await expect(badge).toHaveText("Rewriting…");
          await expect(badge).toHaveRole("status");
          await expect.poll(releaseModelCalls, { message: `${ASK_KEY} rewriting ${width}px: held model call` }).toBeGreaterThan(0);
          await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
          await observe("rewrite-failed");
          const valid = rewriteRule(await keptRewrite(ask.id, () => REWRITTEN));
          await setModelRules([{ ...valid, reply: { ...valid.reply, held: true } }]);
          await page.mouse.move(0, 0);
          await tabTo(page, badge, `${ASK_KEY} failed rewrite retry`);
          const failure = (await askNow(ask.id)).rewrite?.reason ?? "Dispatch did not apply the rewrite.";
          const failureTip = page.getByRole("tooltip");
          await expect(failureTip).toHaveText(`${failure} Try again (r)`);
          const failureTipId = await failureTip.getAttribute("id");
          if (failureTipId === null) throw new Error(`${ASK_KEY}: retry tooltip has no id`);
          await expect(badge).toHaveAttribute("aria-describedby", failureTipId);
          await page.keyboard.press("Enter");
          await expect(badge).toHaveText("Rewriting…");
          await expect.poll(releaseModelCalls, { message: `${ASK_KEY} rewritten ${width}px: retried model call` }).toBeGreaterThan(0);
          await expect.poll(async () => (await askNow(ask.id)).rewrite?.state).toBe("rewritten");
          await expect(badge).toHaveText("Rewritten");
          await expect(surface.title).toHaveText(REWRITTEN);
          await tabTo(page, badge, `${ASK_KEY} rewritten wording control`);
          await expect(badge).toHaveAttribute("aria-pressed", "false");
          const rewrittenTip = page.locator('[role="tooltip"][data-open]');
          await expect(rewrittenTip).toHaveText("Show the original wording (w)");
          await page.keyboard.press("Enter");
          await expect(surface.title).toHaveText(QUESTION);
          await expect(badge).toHaveText("Original");
          await expect(badge).toHaveAttribute("aria-pressed", "true");
          // Pressing a button closes its open tooltip; stepping off and back opens the new wording tooltip.
          await page.keyboard.press("Shift+Tab");
          await page.keyboard.press("Tab");
          await expect(badge).toBeFocused();
          const originalTip = page.locator('[role="tooltip"][data-open]');
          await expect(originalTip).toHaveText("Show the rewrite (w)");
          const originalTipId = await originalTip.getAttribute("id");
          expect(originalTipId).toBeTruthy();
          await expect(badge).toHaveAttribute("aria-describedby", originalTipId ?? "");
          await page.keyboard.press("w");
          await expect(surface.title).toHaveText(REWRITTEN);
          await expect(badge).toHaveText("Rewritten");
          await expect(badge).toHaveAttribute("aria-pressed", "false");
          await observe("rewritten");
          await box.fill("Which header should keep its place?");
        },
        write: {
          completion: "mounted",
          pattern: `**/issues/${issue.key}/comments`,
          method: "POST",
          start: () => send.click(),
          pending: async () => { await expect(send).toHaveAttribute("aria-disabled", "true"); },
          failed: async () => { await expect(form.getByRole("alert")).toContainText(/Could not send your clarification|foundation header write refused/iu); },
          retry: () => form.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            await expect(form.getByRole("alert")).toHaveCount(0);
            await expect(box).toHaveValue("");
            const read = await getAsk(ask.id);
            expect(read.ask.state, `${ASK_KEY} done ${width}px: Ask back leaves the ask open`).toBe("open");
            expect(
              read.replies?.map((reply) => reply.body),
              `${ASK_KEY} done ${width}px: real server stores exactly one retried question back`
            ).toEqual(["Which header should keep its place?"]);
          },
        },
      };
    },
  },
  {
    key: DECISION_KEY,
    completion: { mode: "mounted", anchor: DECISION_KEY },
    baseKeys: [],
    variantIds: ["author-on"],
    async mount(page, width, mode) {
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({ project: "STAT", title: "Header state decision", assignee: "alice", spec: ":::requirement{#header-statement}\nThe header keeps its place.\n:::\n" });
      await editArtifact(issue.primary_artifact_id, {
        ops: [{ op: "insert", after: "end", markdown: `:::decision{#header-decision shaped="dispatch://${issue.key}/spec#b-header-statement"}\n### Keep header geometry stable\n\nThe fixed header keeps each part in place.\n:::` }],
      }, WRITER);
      let authorReading: HeaderReading | undefined;
      if (mode === "head") {
        await page.goto(`/issues/${issue.key}/dashboard`);
        const authored = page.locator("[data-decision-card]").filter({
          has: page.getByRole("heading", { level: 3, name: "Keep header geometry stable", exact: true }),
        });
        await expect(authored).toBeVisible();
        const authorHeader = authored.locator(".design-card-header");
        const decision = ((await getIssueDecisions(issue.key)).entries ?? []).find(
          (entry) => entry.document?.block_id === "header-decision"
        );
        if (decision?.changed_at == null) throw new Error("The authored decision has no changed-at instant");
        await expect(authorHeader.locator("time")).toHaveAttribute("datetime", decision.changed_at);
        authorReading = await readHeaderSurface({
          root: authored,
          header: authorHeader,
          title: authored.getByRole("heading", { level: 3 }),
          firstControl: authorHeader.locator('a[href], button, [tabindex="0"]').first(),
          fields: [
            { id: "title", place: "issue", locator: authored.getByRole("heading", { level: 3 }), expected: "Keep header geometry stable" },
            { id: "kind", place: "kind", locator: authorHeader.locator('[data-place="kind"]'), expected: "Agent's decision" },
            { id: "author", place: "who", locator: authorHeader.locator('[data-place="who"]').getByText("Header states writer", { exact: true }), expected: "Header states writer" },
            { id: "changed-at", place: "time", locator: authorHeader.locator("time") },
            { id: "record-state", place: "status", locator: authorHeader.locator("[data-decision-state]"), expected: "Waiting for review" },
            { id: "keep", place: "actions", locator: authorHeader.getByRole("button", { name: "Keep", exact: true }), expected: "Keep" },
            { id: "change", place: "actions", locator: authorHeader.getByRole("button", { name: "Change", exact: true }), expected: "Change" },
          ],
        }, `${DECISION_KEY} author-on ${width}px`);
      }
      await page.goto(`/issues/${issue.key}/decisions`);
      const root = page.locator('[data-decision="header-decision"] [data-decision-card]');
      await expect(root, `${DECISION_KEY} idle ${width}px seeded decision`).toBeVisible();
      const title = root.getByRole("heading", { level: 3 });
      const header = root.locator(".design-card-header");
      const firstControl = title.getByRole("link");
      const base: HeaderSurface = {
        root, title, firstControl,
        header: title.locator(".."),
        fields: [
          { id: "title", place: "issue", locator: title },
          { id: "kind", place: "kind", locator: root.locator("h3 + p > span").first() },
          { id: "changed-at", place: "time", locator: root.locator("h3 + p time") },
        ],
      };
      const surface: HeaderSurface = {
        root, header, title, firstControl,
        fields: [
          { id: "title", place: "issue", locator: title },
          { id: "kind", place: "kind", locator: header.locator('[data-place="kind"]') },
          { id: "changed-at", place: "time", locator: header.locator("time") },
          { id: "record-state", place: "status", locator: header.locator("[data-decision-state]"), expected: /^(?:Waiting for review|.*Kept by alice)$/u },
        ],
      };
      if (mode === "base") return { ...base, base };
      const keep = root.getByRole("button", { name: "Keep", exact: true });
      await expect(keep, `${DECISION_KEY} idle ${width}px Keep`).toBeVisible();
      const changedAt = await header.locator("time").getAttribute("datetime");
      return {
        ...surface, base,
        variants: authorReading === undefined ? [] : [{ id: "author-on", reading: authorReading }],
        aliases: changedAt === null ? {} : { [changedAt]: "{decision-changed-at}" },
        write: {
          completion: "mounted",
          pattern: "**/artifacts/*/blocks/*/keep",
          method: "POST",
          start: () => keep.click(),
          pending: async () => { await expect(keep).toBeDisabled(); },
          failed: async () => { await expect(root.getByRole("alert")).toContainText("foundation header write refused"); },
          retry: () => keep.click(),
          done: async () => {
            await expect(keep).toHaveCount(0);
            await expect(root.locator("[data-decision-state]")).toContainText("Kept by alice");
            await expect(firstControl, `${DECISION_KEY} done ${width}px: persistent heading link is first control`).toBeVisible();
          },
        },
      };
    },
  },
];
