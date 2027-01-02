// Point 13: which columns stay on a sideways scroll, at each width; keys' lines and rows' heights. KEYS=long renames to WAREHOUSES-. LABEL, DIST, ENGINE, WIDTHS, VIEWS.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const long = process.env.KEYS === "long"; const widths = (process.env.WIDTHS ?? "390,600,639,640,700,720,740,760,780,800,820,840,860,880,900,920,940,960,980,1000,1020,1100,1279,1280,1440").split(",").map(Number);
for (const view of (process.env.VIEWS ?? "open,done").split(",")) {
  const { context, errors, page } = await open(1440, process.env.CLOCK);
  if (long) await page.route(/\/api\/v[12]\/issues\?.*(open=true|status=done)/, async (route) => { const got = await route.fetch(); let text = await got.text(); if (route.request().url().includes("limit=1&")) return route.fulfill({ body: text, contentType: "application/json" }); const all = JSON.parse(text); const list = (Array.isArray(all) ? all : all.items).slice(0, 60); const out = JSON.parse(JSON.stringify(list).replace(/"key":"INFRA-/g, '"key":"WAREHOUSES-')); return route.fulfill({ json: Array.isArray(all) ? out : { ...all, items: out } }); });
  await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : ""}`);
  await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3500);
  if (process.env.HIDE) { await page.getByRole("button", { name: /^Columns/ }).first().click(); await page.waitForTimeout(600); const c = page.getByRole("checkbox", { name: process.env.HIDE, exact: true }).or(page.getByRole("menuitemcheckbox", { name: process.env.HIDE, exact: true })).or(page.getByRole("switch", { name: process.env.HIDE, exact: true })).first(); if (await c.count()) await c.click({ force: true }); else console.log("   NO SUCH COLUMN", await page.getByRole("dialog").last().innerText().catch(() => "")); await page.waitForTimeout(300); await page.keyboard.press("Escape"); await page.waitForTimeout(500); console.log(`   heads: ${await page.evaluate(() => [...document.querySelectorAll("thead tr:last-child th")].map((n) => n.innerText.trim().split("\n")[0]).join(", "))}`); }
  const lines = [];
  for (const width of widths) {
    await page.setViewportSize({ height: 900, width }); await page.waitForTimeout(700);
    const got = await page.evaluate(async (row) => {
      const wait = () => new Promise((d) => requestAnimationFrame(() => requestAnimationFrame(d)));
      let box = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
      box.scrollLeft = 0; await wait();
      const tr = document.querySelector(row); const key = () => tr.querySelector("[data-issue-key], a[aria-label]").getBoundingClientRect().left; const title = () => tr.querySelector("[data-issue-link]").getBoundingClientRect().left;
      const was = [key(), title()]; const cells = [...document.querySelectorAll(row)].map((r) => { const a = r.querySelector("a[aria-label]"); const n = document.createRange(); n.selectNodeContents(a); const tops = [...new Set([...n.getClientRects()].filter((x) => x.width > 0.5).map((x) => Math.round(x.top / 4)))]; const cell = a.closest("td, th").getBoundingClientRect(); const b = a.getBoundingClientRect(); return { k: r.dataset.issueRow, h: Math.round(r.getBoundingClientRect().height), n: tops.length, out: b.right > cell.right + 0.5 }; });
      const room = box.scrollWidth - box.clientWidth; box.scrollLeft = 200; await wait(); const moved = box.scrollLeft; const now = [key(), title()]; const seen = box.clientWidth; const edge = box.getBoundingClientRect();
      const titleCell = tr.querySelector("[data-issue-link]").closest("td, th").getBoundingClientRect(); const keyCell = tr.querySelector("a[aria-label]").closest("td, th").getBoundingClientRect();
      box.scrollLeft = 0;
      return { moved, room, keyStays: Math.abs(now[0] - was[0]) < 2, titleStays: Math.abs(now[1] - was[1]) < 2, cells, keyW: Math.round(keyCell.width), titleW: Math.round(titleCell.width), covers: Math.round((100 * (titleCell.right - edge.left)) / seen) };
    }, ROW);
    const broken = got.cells.filter((c) => c.n > 1); const h = [...new Set(got.cells.map((c) => c.h))].sort((a, b) => a - b);
    lines.push(`${String(width).padStart(5)} px: ${got.moved < 2 ? "no sideways scroll" : `key ${got.keyStays ? "stays" : "GOES"}, title ${got.titleStays ? "stays" : "GOES"}`}; key col ${got.keyW}, title col ${got.titleW}, both cover ${got.covers}%; keys in two lines ${broken.length} of ${got.cells.length}${broken.some((c) => c.n > 2) ? " MORE THAN TWO" : ""}${got.cells.some((c) => c.out) ? " KEY OUTSIDE ITS CELL" : ""}; rows ${h.join("/")} px`);
    if ((process.env.SHOT ?? "").split(",").includes(String(width))) await picture(page, `l13-${process.env.LABEL}-${view}-${long ? "long-" : ""}${width}`);
  }
  console.log(`@@ ${process.env.LABEL} ${view}${long ? ", WAREHOUSES keys" : ""}, errors ${errors.length}\n${lines.join("\n")}`);
  await context.close();
}
await end();
