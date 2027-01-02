// What each cell of each row shows, per engine: visible lines of text, their place, the row's height. LABEL, DIST, ENGINE, VIEW, WIDTHS. Writes cells-<label>-<view>-<width>.json.
import { writeFileSync } from "node:fs";
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const { LABEL, VIEWS = "done,open", WIDTHS = "1440,390" } = process.env;
for (const view of VIEWS.split(",")) for (const width of WIDTHS.split(",").map(Number)) {
  const { context, errors, page } = await open(width, process.env.CLOCK);
  page.on("console", (m) => { if (m.type() === "error") errors.push(`console: ${m.text().slice(0, 120)}`); });
  await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : "?view=list"}`);
  await page.locator(ROW).first().waitFor({ timeout: 50_000 });
  await page.waitForTimeout(6000);
  const dump = () => page.evaluate((row) => {
    const names = [...document.querySelectorAll("thead tr:last-child th")].map((n, i) => n.innerText.trim().split("\n")[0] || `#${i}`);
    const box = (() => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; return b; })();
    const shown = (cell, origin) => {
      const lines = new Map(); let hidden = "";
      const walk = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      while (walk.nextNode()) {
        const t = walk.currentNode; if (!t.data.trim() || t.parentElement.closest(".sr-only")) continue;
        const clips = []; for (let n = t.parentElement; n && n !== cell.parentElement; n = n.parentElement) if (getComputedStyle(n).overflow !== "visible") clips.push(n.getBoundingClientRect());
        const r = document.createRange(); r.selectNodeContents(t); let any = false;
        for (const q of r.getClientRects()) {
          let [l, tp, rt, b] = [q.left, q.top, q.right, q.bottom];
          for (const c of clips) { l = Math.max(l, c.left); tp = Math.max(tp, c.top); rt = Math.min(rt, c.right); b = Math.min(b, c.bottom); }
          if (rt - l > 2 && b - tp > q.height * 0.5) { any = true; const y = Math.round((q.top + q.bottom) / 2 - origin.top); const key = [...lines.keys()].find((k) => Math.abs(k - y) <= 4) ?? y; lines.set(key, Math.max(lines.get(key) ?? 0, Math.round(rt - l))); }
        }
        if (!any) hidden += `${t.data.trim().slice(0, 24)}|`;
      }
      return { hidden, lines: [...lines.keys()].sort((a, b) => a - b), widths: [...lines.entries()].sort((a, b) => a[0] - b[0]).map((e) => e[1]) };
    };
    const e = box.getBoundingClientRect(); const head = box.querySelector("thead").getBoundingClientRect();
    const pager = [...document.querySelectorAll("button")].find((b) => /Next/.test(b.innerText))?.getBoundingClientRect();
    return {
      box: [Math.round(e.top), Math.round(e.bottom), box.scrollWidth, box.clientWidth, box.scrollHeight], head: Math.round(head.height), pager: pager && [Math.round(pager.top), Math.round(pager.bottom)], page: [innerWidth, document.documentElement.scrollWidth, innerHeight, document.documentElement.scrollHeight],
      cols: names.map((n, i) => [n, Math.round(document.querySelectorAll("thead tr:last-child th")[i].getBoundingClientRect().width)]),
      rows: [...document.querySelectorAll(row)].map((tr) => { const r = tr.getBoundingClientRect(); return { key: tr.dataset.issueRow, h: Math.round(r.height * 10) / 10, cells: Object.fromEntries([...tr.querySelectorAll(":scope > td, :scope > th")].map((c, i) => [names[i], shown(c, r)])) }; }),
    };
  }, ROW);
  const at = await dump();
  writeFileSync(`cells-${LABEL}-${view}-${width}.json`, JSON.stringify(at));
  const t = at.rows.map((r) => r.cells.Title); const hs = {}; for (const r of at.rows) hs[r.h] = (hs[r.h] ?? 0) + 1;
  console.log(`@@ ${LABEL} ${view} ${width}: ${at.rows.length} rows, heights ${JSON.stringify(hs)}; titles with no visible line or hidden title text ${t.filter((c) => c.hidden).length}; keys over one line ${at.rows.filter((r) => r.cells.Key.lines.length > 1).length}; box ${at.box}; head ${at.head}; pager ${at.pager}; page ${at.page}; errors ${errors.length} ${errors.slice(0, 2).join(" / ")}`);
  await picture(page, `wk-${LABEL}-${view}-${width}`);
  const side = await page.evaluate((row) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollLeft = 99999; b.scrollTop = 300; return new Promise((d) => setTimeout(() => { const e = b.getBoundingClientRect(); const head = b.querySelector("thead").getBoundingClientRect(); const ths = [...b.querySelectorAll("thead tr:last-child th")].filter((n) => getComputedStyle(n).position === "sticky" && getComputedStyle(n).left !== "auto").map((n) => `${n.innerText.trim().split("\n")[0]}@${Math.round(n.getBoundingClientRect().left - e.left)}`); const tr = [...b.querySelectorAll(row)].find((n) => n.getBoundingClientRect().top > head.bottom); const tds = [...tr.querySelectorAll(":scope > td, :scope > th")].filter((n) => getComputedStyle(n).position === "sticky").map((n) => Math.round(n.getBoundingClientRect().left - e.left)); d({ left: b.scrollLeft, top: b.scrollTop, head: Math.round(head.top - e.top), ths, tds }); }, 700)); }, ROW);
  console.log(`   scrolled: ${JSON.stringify(side)}`);
  await picture(page, `wk-${LABEL}-${view}-${width}-side`);
  await context.close();
}
await end();
