// The four edges of each parent's press area in a done title, by touch, in half pixels from the key's own box. LABEL, DIST, ENGINE, WIDTHS, LIMIT, DATA. Writes edges-<label>-<engine>-<width>.json.
import { readFileSync, writeFileSync } from "node:fs";
import { end, open, origin, ROW } from "./rig2.mjs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8")); const E = process.env.ENGINE ?? "chromium"; const rows = whole.filter((i) => i.parent && (i.progress?.children || i.progress?.tasks)).slice(0, Number(process.env.LIMIT ?? 100));
for (const width of (process.env.WIDTHS ?? "390").split(",").map(Number)) {
  const { context, errors, page } = await open(width); let chunk = []; const all = {}; await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: chunk }));
  for (let at = 0; at < rows.length; at += 50) {
    chunk = rows.slice(at, at + 50); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(1500); let foot = false;
    for (let y = 0; y < 4200; y += 300) {
      for (const g of await page.evaluate(([row, seen]) => {
        let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; const view = b.getBoundingClientRect(); const top = b.querySelector("thead").getBoundingClientRect().bottom; const low = Math.min(view.bottom, innerHeight); const out = [];
        for (const tr of document.querySelectorAll(row)) {
          const key = tr.dataset.issueRow; const r = tr.getBoundingClientRect(); if (seen.includes(key) || r.top < top || r.bottom > low) continue; const link = tr.querySelector("[data-issue-link]"); const box = link.closest("[title]"); const a = box.querySelector("a:not([data-issue-link])"); if (!a) continue; const k = a.getBoundingClientRect(); const c = box.getBoundingClientRect();
          const on = (x, y) => document.elementFromPoint(x, y)?.closest("a") === a; const edge = (y) => { const hit = []; for (let x = -10; x <= k.width + 20; x += 0.5) if (on(k.left + x, y)) hit.push(x); return hit.length ? [hit[0], hit.at(-1) - k.width].map((v) => Math.round(v * 2) / 2).join(" ") : "none"; };
          const col = []; for (let y = -24; y <= k.height + 24; y += 0.5) if (on(k.left + k.width / 2, k.top + y)) col.push(y); out.push({ key, above: edge(k.top - 4), onKey: edge(k.top + k.height / 2), below: edge(k.bottom + 2), tall: `${col[0]} ${col.at(-1)}`, beyond: on(c.right + 3, k.top + k.height / 2) });
        }
        return out;
      }, [ROW, Object.keys(all)])) all[g.key] = g;
      if (foot) break; foot = await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollTop = top; return b.scrollTop < top - 1; }, [ROW, y + 300]); await page.waitForTimeout(80);
    }
  }
  writeFileSync(`edges-${process.env.LABEL}-${E}-${width}.json`, JSON.stringify(all)); const n = (f) => { const m = new Map(); for (const g of Object.values(all)) m.set(g[f], (m.get(g[f]) ?? 0) + 1); return [...m].sort((p, q) => q[1] - p[1]).slice(0, 4).map(([v, c]) => `${v} (${c})`).join(", "); };
  console.log(`@@ ${process.env.LABEL} ${E} ${width}: ${Object.keys(all).length} rows; above the key, left and right edge ${n("above")}; on the key ${n("onKey")}; below it ${n("below")}; top and end at its middle ${n("tall")}; 3 px past the title's box ${n("beyond")}; errors ${errors.length}`); await context.close();
}
await end();
