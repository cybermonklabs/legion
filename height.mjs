// height.mjs: where table and pager end, what scrolls, and what a tick on the last row in view does. LABEL, DIST, LISTS, SIZES; PRIORITY names the one of the list `priority`, DOCUMENT the address of the one of `document`.
import { end, measure, open, origin, picture, ROW } from "./rig2.mjs";
const label = process.env.LABEL;
const sizes = (process.env.SIZES ?? "1440x900,1280x720,390x844").split(",").map((one) => one.split("x").map(Number));
const LISTS = { done: "/projects/INFRA/issues?view=done", open: "/projects/INFRA/issues", priorities: "/priorities", none: "/priorities?tab=none", backlog: "/priorities?tab=backlog", priority: `/priorities/${process.env.PRIORITY}`, document: `${process.env.DOCUMENT}?v=1` };
const lists = (process.env.LISTS ?? "done,open,priorities,document").split(",");
const look = (page, row) => page.evaluate((row) => {
  const rect = (node) => { if (!node) return null; const r = node.getBoundingClientRect(); return { bottom: Math.round(r.bottom * 10) / 10, left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top * 10) / 10 }; };
  const first = document.querySelector(row);
  let box = first.closest("table").parentElement;
  while (box !== document.body && !/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
  const bar = [...document.querySelectorAll('[aria-label="Selected issues"]')].find((n) => n.getBoundingClientRect().height > 0);
  const next = [...document.querySelectorAll("button")].find((b) => /^Next/.test(b.innerText.trim()) && b.getBoundingClientRect().height > 0);
  const edge = box.getBoundingClientRect();
  const head = box.querySelector("thead").getBoundingClientRect();
  const rows = [...document.querySelectorAll(row)].map((one) => ({ key: one.dataset.issueRow, ...rect(one) }));
  const root = document.scrollingElement;
  return { bar: rect(bar), box: rect(box), boxScroll: [box.scrollTop, box.clientHeight, box.scrollHeight], page: [Math.round(root.scrollTop), root.clientHeight, root.scrollHeight], pager: rect(next), rows, whole: rows.filter((r) => r.top >= head.bottom - 1 && r.bottom <= Math.min(edge.bottom, root.clientHeight) + 1) };
}, row);
const say = (v) => `table ${v.box.top} to ${v.box.bottom}, pager ends ${v.pager?.bottom}, whole rows ${v.whole.length}; page scrolls ${v.page[2] > v.page[1]} (${v.page[1]}/${v.page[2]}), table scrolls ${v.boxScroll[2] > v.boxScroll[1]}`;
for (const list of lists)
  for (const [width, height] of sizes) {
    const { context, errors, page } = await open(width, process.env.CLOCK);
    await page.setViewportSize({ height, width });
    if (list === "document")
      await page.route(/\/versions\/1(\?|$)/, async (route) => {
        const answer = await route.fetch();
        const body = await answer.json();
        const { markdown_tree: _, ...rest } = body;
        await route.fulfill({ json: { ...rest, markdown: "# A table of issues\n\ndispatch://issues?project=INFRA&status=todo\n\nThe end of the document.\n" }, status: 200 });
      });
    await page.goto(`${origin}${LISTS[list]}`);
    const row = list === "priorities" ? "tr[data-priority-row]" : ROW;
    try { await page.locator(row).first().waitFor({ timeout: 40_000 }); } catch { console.log(`@@ ${label} ${list} ${width}x${height}: no row: ${(await page.locator("main").innerText()).slice(0, 200)}`); await context.close(); continue; }
    await page.waitForTimeout(3500);
    const before = await look(page, row);
    console.log(`@@ ${label} ${list} ${width}x${height}: ${say(before)}; pill ${await page.getByTestId("connection-pill").count()}; errors ${errors.length}`);
    await picture(page, `height-${label}-${list}-${width}`);
    if (list === "open" && before.whole.length) {
      const last = before.whole.at(-1);
      await page.getByRole("checkbox", { exact: true, name: `Select ${last.key}` }).click();
      await page.waitForTimeout(900);
      const ticked = await look(page, row);
      const at = ticked.rows.find(({ key }) => key === last.key);
      const moved = before.whole.map(({ key, top }) => [key, top, ticked.rows.find((r) => r.key === key)?.top]).filter(([, a, b]) => a !== b);
      const over = (a, b) => a && b && a.top < b.bottom - 0.5 && a.bottom > b.top + 0.5 && a.left < b.right && a.right > b.left;
      const seen = ticked.rows.map((r) => ({ ...r, bottom: Math.min(r.bottom, ticked.box.bottom), top: Math.max(r.top, ticked.box.top) })).filter((r) => r.bottom > r.top);
      console.log(`     tick ${last.key} (${last.top} to ${last.bottom}): now ${at?.top} to ${at?.bottom}, in sight ${!!at && at.bottom <= ticked.box.bottom + 1 && at.top >= ticked.box.top}; ${say(ticked)}; bar ${JSON.stringify(ticked.bar)}, covers rows ${seen.filter((r) => over(ticked.bar, r)).map(({ key }) => key).join(" ") || "none"}, covers pager ${!!over(ticked.bar, ticked.pager)}; rows moved ${moved.length} ${JSON.stringify(moved.slice(0, 2))}; table scrolled ${before.boxScroll[0]} to ${ticked.boxScroll[0]}`);
      await picture(page, `height-${label}-${list}-${width}-ticked`);
      await page.evaluate(() => document.scrollingElement.scrollTo(0, 1e6));
      await page.waitForTimeout(400);
      const low = await look(page, row);
      const lowSeen = low.rows.map((r) => ({ ...r, bottom: Math.min(r.bottom, low.box.bottom), top: Math.max(r.top, low.box.top) })).filter((r) => r.bottom > r.top);
      console.log(`     page at its end: table ends ${low.box.bottom}, pager ${low.pager?.bottom}, bar from ${low.bar?.top}, covers rows ${lowSeen.filter((r) => over(low.bar, r)).map(({ key }) => key).join(" ") || "none"}, covers pager ${!!over(low.bar, low.pager)}`);
      await page.evaluate(() => document.scrollingElement.scrollTo(0, 0));
      await page.getByRole("button", { name: "Clear selection" }).first().click();
      await page.waitForTimeout(900);
      const after = await look(page, row);
      console.log(`     cleared: ${say(after)}; same as before ${JSON.stringify([after.box, after.pager]) === JSON.stringify([before.box, before.pager])}; bar ${JSON.stringify(after.bar)}`);
    }
    await context.close();
  }
await end();
