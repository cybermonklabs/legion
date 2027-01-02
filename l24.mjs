// Who takes a press around a parent's key in a done title, by touch: the issue (I), the parent (P) or neither (.). 1 px steps from 14 px left of the key to 6 px right of its left edge, 4 by 3 px over the rest of the title's box. The same points of each row on every build: the first build writes the anchors. LABEL, DIST, ENGINE, WIDTHS, DATA.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { end, open, origin, ROW } from "./rig2.mjs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8")); const E = process.env.ENGINE ?? "chromium";
const counted = whole.filter((i) => i.parent && (i.progress?.children || i.progress?.tasks)); const plain = whole.filter((i) => i.parent && !i.progress?.children && !i.progress?.tasks).slice(0, 100); const rows = [...counted, ...plain].slice(0, Number(process.env.LIMIT ?? 1e9));
for (const width of (process.env.WIDTHS ?? "390").split(",").map(Number)) {
  const t = Date.now(); const file = `l24-anchors-${E}-${width}.json`; const anchors = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {}; const first = !existsSync(file);
  const { context, errors, page } = await open(width); let chunk = []; const all = {};
  await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: chunk }));
  for (let at = 0; at < rows.length; at += 50) {
    chunk = rows.slice(at, at + 50); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(700); let foot = false;
    for (let y = 0; y < 4200; y += 300) {
      const got = await page.evaluate(([row, seen, anchors]) => {
        let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; const view = b.getBoundingClientRect(); const top = b.querySelector("thead").getBoundingClientRect().bottom; const low = Math.min(view.bottom, innerHeight); const out = [];
        for (const tr of document.querySelectorAll(row)) {
          const key = tr.dataset.issueRow; if (seen.includes(key)) continue; const r = tr.getBoundingClientRect(); if (r.top < top || r.bottom > low) continue; const link = tr.querySelector("[data-issue-link]"); const box = link.closest("[title]"); const a = box.querySelector("a:not([data-issue-link])"); if (!a) continue; const c = box.getBoundingClientRect(); const k = a.getBoundingClientRect();
          const o = anchors[key] ?? { l: Math.floor(c.left - r.left), r: Math.ceil(c.right - r.left), t: Math.floor(c.top - r.top), b: Math.ceil(c.bottom - r.top), k: Math.floor(k.left - r.left) };
          const who = (x, y) => { const at = document.elementFromPoint(r.left + x, r.top + y)?.closest("a"); return at === a ? "P" : at === link ? "I" : "."; }; const fine = []; const coarse = [];
          for (let y = o.t + 0.5; y < o.b; y += 1) { let s = ""; for (let x = o.k - 13.5; x < o.k + 6; x += 1) s += who(x, y); fine.push(s); }
          for (let y = o.t + 1.5; y < o.b; y += 3) { let s = ""; for (let x = o.l + 1.5; x < o.r; x += 4) s += who(x, y); coarse.push(s); }
          const words = []; const walk = document.createTreeWalker(box, NodeFilter.SHOW_TEXT); for (let n = walk.nextNode(); n; n = walk.nextNode()) { if (!n.data.trim()) continue; const range = document.createRange(); range.selectNodeContents(n); const kind = a.contains(n) ? "K" : n.parentElement.closest("[data-testid^=issue-progress-]") ? "C" : link.contains(n) ? "T" : "O"; for (const q of range.getClientRects()) words.push([kind, q.left - r.left, q.top - r.top, q.right - r.left, q.bottom - r.top].map((v) => typeof v === "number" ? Math.round(v * 100) / 100 : v)); }
          const kw = words.find((q) => q[0] === "K"); const tw = words.find((q) => q[0] === "T"); const cx = (kw[1] + kw[3]) / 2; const line = (tw[2] + tw[4]) / 2;
          let middle = ""; for (let x = kw[1] + 1; x < kw[3]; x += 2) middle += who(x, line); let column = ""; for (let y = o.t - 3.75; y < o.b + 8; y += 0.5) column += who(cx, y); let onKey = ""; for (let y = kw[2] + 1; y < kw[4]; y += 3) for (let x = kw[1] + 0.5; x < kw[3]; x += 2) onKey += who(x, y);
          out.push({ key, o, centre: who(cx, line), middle, column, onKey, parent: a.textContent.trim().length, box: [c.left - r.left, c.top - r.top, c.right - r.left, c.bottom - r.top], at: [k.left - r.left, k.right - r.left], fine, coarse, words });
        }
        return out;
      }, [ROW, Object.keys(all), anchors]);
      for (const g of got) { all[g.key] = g; if (first) anchors[g.key] = g.o; }
      if (foot) break; foot = await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollTop = top; return b.scrollTop < top - 1; }, [ROW, y + 300]); await page.waitForTimeout(80);
    }
  }
  if (first) writeFileSync(file, JSON.stringify(anchors)); writeFileSync(`l24-${process.env.LABEL}-${E}-${width}.json`, JSON.stringify(all));
  console.log(`@@ ${process.env.LABEL} ${E} ${width}: ${Object.keys(all).length} of ${rows.length} rows in ${Math.round((Date.now() - t) / 1000)} s; errors ${errors.length}`); await context.close();
}
await end();
