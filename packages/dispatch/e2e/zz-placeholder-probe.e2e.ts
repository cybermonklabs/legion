/** @stack real probe, not for the branch: whether a short approval's document that arrives after the reader scrolled moves the words in view */
import { createComment, createIssue, createProject, requestApproval, withOpenedAsk } from "./api";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { expect, test } from "./test";

const agent = { actor: { id: "e2e-foot", kind: "session" as const }, as: "agent" as const };
const reader = { login: "alice" };
const WORDS =
  "The mirror keeps the lease while it retries, and the ledger reads the lease before each write, so a refused lease never reaches the ledger twice.";
const SHORT_SPEC = ["# Lease handover", "", `Step 1: ${WORDS}`, ""].join("\n");
const SUMMARY = Array.from({ length: 6 }, (_, n) => `Point ${n + 1}: ${WORDS}`).join("\n\n");

for (const [width, height] of [
  [1440, 600],
  [390, 844],
] as const) {
  test(`probe: the arriving document and the words in view at ${width} x ${height}`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await createProject({ key: "FOOT", name: "Foot" });
    const issue = await createIssue({ project: "FOOT", spec: SHORT_SPEC, title: "Lease handover" });
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: SUMMARY }, agent)
    );
    for (let place = 1; place <= 3; place++) {
      await createComment(
        issue.key,
        { ask_id: ask.id, body: `Reply ${place}: about the lease window.` },
        place % 2 === 1 ? reader : agent
      );
    }
    const gate = Promise.withResolvers<void>();
    await page.route(/\/api\/v1\/artifacts\/[^/]+\/versions\/\d+(?:\?|$)/, async (route) => {
      await gate.promise;
      await route.continue();
    });
    await page.setViewportSize({ height, width });
    await page.goto("/?assignee=everyone");
    await selectRow(page, ask.id);
    const frame = width >= 1024 ? inboxPane(page) : readingView(page);
    const card = frame.locator("article[data-ask-card]").first();
    await expect(card).toBeVisible();
    const loading = card.getByRole("status", { name: /^Opening / });
    await expect(loading, "the placeholder").toBeVisible();
    const scroller = frame.getByTestId("inbox-pane-scroller");
    const place = await scroller.boundingBox();
    if (place === null) throw new Error("no scroller");
    await page.mouse.move(place.x + place.width / 2, place.y + place.height / 2);
    await page.mouse.wheel(0, 3000);
    await page.waitForTimeout(500);
    await expect(card.getByText(/^Step 1:/), "the document not drawn yet").toHaveCount(0);
    const before = await scroller.evaluate((column) => {
      const edge = column.getBoundingClientRect();
      const words = [...column.querySelectorAll<HTMLElement>("p")].filter((one) => {
        const box = one.getBoundingClientRect();
        return box.top >= edge.top && box.bottom <= edge.bottom && /^Point \d+/.test(one.textContent ?? "");
      });
      const seen = words.at(-1) ?? null;
      seen?.setAttribute("data-probe-seen", "");
      const placeholder =
        column.querySelector<HTMLElement>('[role="status"][aria-label^="Opening "]') ??
        [...column.querySelectorAll<HTMLElement>("p[aria-busy]")].find((one) => /Loading version/.test(one.textContent ?? "")) ??
        null;
      const floor = column.querySelector<HTMLElement>("[data-approval-held]");
      return {
        client: column.clientHeight,
        placeholder: placeholder?.offsetHeight ?? -1,
        placeholderIs: placeholder?.textContent?.slice(0, 20) ?? placeholder?.getAttribute("aria-label") ?? "none",
        floor: floor?.style.minHeight ?? "none",
        floorH: floor?.offsetHeight ?? -1,
        scroll: column.scrollHeight,
        scrollTop: column.scrollTop,
        seen: seen?.textContent?.slice(0, 9) ?? "none",
        top: seen?.getBoundingClientRect().top ?? Number.NaN,
      };
    });
    console.log(`PROBE ${width} before ${JSON.stringify(before)}`);
    gate.resolve();
    await expect(card.getByText(/^Step 1:/).first(), "the document drawn").toBeVisible();
    await page.waitForTimeout(1500);
    const after = await scroller.evaluate((column) => {
      const seen = column.querySelector<HTMLElement>("[data-probe-seen]");
      return {
        client: column.clientHeight,
        scroll: column.scrollHeight,
        scrollTop: column.scrollTop,
        top: seen?.getBoundingClientRect().top ?? Number.NaN,
      };
    });
    console.log(`PROBE ${width} after ${JSON.stringify(after)} moved ${after.top - before.top}`);
  });
}
