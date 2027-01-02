/** @stack real a measure of the order button in the Inbox drawer, never committed */
import { createComment, createIssue, createProject, requestApproval, withOpenedAsk } from "./api";
import { nextFrames } from "./frames";
import { drawer } from "./inbox-drawer";
import { asSession } from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const agent = { actor: { id: "e2e-measure", kind: "session" as const }, as: "agent" as const };

async function read(page: Page, control: Locator) {
  const rest = await control.evaluate((n) => {
    const c = getComputedStyle(n);
    const q = n.getBoundingClientRect();
    const svg = n.querySelector("svg")?.getBoundingClientRect();
    const range = document.createRange();
    const walker = document.createTreeWalker(n, NodeFilter.SHOW_TEXT);
    const text = walker.nextNode();
    let words: number[] | null = null;
    if (text !== null && n.tagName !== "SELECT") {
      range.selectNodeContents(text);
      const t = range.getBoundingClientRect();
      words = [t.x - q.x, t.width].map((v) => Math.round(v * 10) / 10);
    }
    const parent = n.parentElement?.getBoundingClientRect();
    return {
      background: c.backgroundColor,
      border: `${c.borderTopWidth} ${c.borderTopStyle} ${c.borderTopColor}`,
      box: [q.width, q.height].map((v) => Math.round(v * 10) / 10),
      color: c.color,
      corner: c.borderTopLeftRadius,
      font: `${c.fontSize} ${c.fontWeight}`,
      icon: svg === undefined ? null : [svg.x - q.x, svg.width, svg.height],
      name: n.getAttribute("aria-label"),
      padding: `${c.paddingLeft} ${c.paddingRight}`,
      parent: parent === undefined ? null : [parent.width, parent.height],
      place: [q.x, q.y].map((v) => Math.round(v * 10) / 10),
      role: n.getAttribute("role") ?? n.tagName,
      title: n.getAttribute("title"),
      words,
    };
  });
  const press = await control.evaluate((n) => {
    const q = n.getBoundingClientRect();
    const own = (x: number, y: number) => {
      const e = document.elementFromPoint(x, y);
      return e !== null && n.contains(e);
    };
    const x = q.x + q.width / 2;
    const y = q.y + q.height / 2;
    const reach = (dx: number, dy: number) => {
      let n = 0;
      while (n < 300 && own(x + dx * n, y + dy * n)) n += 1;
      return n;
    };
    return { high: reach(0, -1) + reach(0, 1) - 1, wide: reach(-1, 0) + reach(1, 0) - 1 };
  });
  await control.hover();
  for (let n = 0; n < 15; n += 1) await nextFrames(page);
  const hover = await control.evaluate((n) => {
    const c = getComputedStyle(n);
    return [c.backgroundColor, c.color];
  });
  await page.mouse.move(2, 2);
  await control.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  const focus = await control.evaluate((n) => {
    const c = getComputedStyle(n);
    return [
      document.activeElement === n,
      `${c.outlineStyle} ${c.outlineWidth} ${c.outlineColor} ${c.outlineOffset}`,
      c.boxShadow,
    ];
  });
  return { ...rest, focus, hover, press };
}

test("measure the order button in the drawer", async ({ browser }) => {
  test.setTimeout(600_000);
  await createProject({ key: "MEAS", name: "Measure" });
  const issue = await createIssue({
    project: "MEAS",
    spec: "# Lease\n\nNote one.\n\nNote two.\n",
    title: "Lease handover",
  });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The lease." }, agent)
  );
  for (let n = 1; n <= 4; n += 1) {
    await createComment(issue.key, { ask_id: ask.id, body: `Ask reply ${n}.` }, n % 2 ? {} : agent);
  }
  const root = await createComment(issue.key, { body: "How far back does a replay go?" });
  for (let n = 1; n <= 4; n += 1) {
    await createComment(issue.key, { body: `Reply ${n}.`, reply_to: root.id }, asSession());
  }
  for (const colorScheme of ["light", "dark"] as const) {
    for (const [width, hasTouch] of [
      [1440, false],
      [1440, true],
      [1024, true],
      [390, false],
      [390, true],
    ] as const) {
      const reader = await asUser(browser, "alice", {
        colorScheme,
        hasTouch,
        viewport: { height: 900, width },
      });
      try {
        const page = await reader.newPage();
        await page.goto("/settings");
        await openInboxDrawer(page);
        for (const [what, card] of [
          ["ask", drawer(page).locator("article[data-ask-card]").first()],
          ["thread", drawer(page).locator("[data-inbox-thread-card]").first()],
        ] as const) {
          const order = card.locator("[data-thread-order]").first();
          await expect(order, `${what} at ${width} px`).toBeVisible();
          await order.scrollIntoViewIfNeeded();
          const line = await card
            .locator("[data-thread-head]")
            .first()
            .evaluate((n) => {
              const own = n.getBoundingClientRect().height;
              const around = n.parentElement?.getBoundingClientRect().height ?? 0;
              return [own, n.parentElement?.childElementCount === 1 ? around : null];
            });
          const seen = { ...(await read(page, order)), line };
          console.log(
            `ORDER before / ${what} ${colorScheme} ${width} touch=${hasTouch} ${JSON.stringify(seen)}`
          );
        }
      } finally {
        await reader.close();
      }
    }
  }
});
