// Production's Done, page after page, in the order of the page: rows, rows without a title, titles whole, titles cut with and without the sign. ENGINE, PAGES, WIDTHS, QUERY.
import { end, open, origin, picture } from "./rigp.mjs";
const ROW = "tr[data-issue-row]"; const E = process.env.ENGINE ?? "webkit"; const PAGES = Number(process.env.PAGES ?? 6); const Q = process.env.QUERY ?? "";
const look = (page) => page.evaluate((row) => [...document.querySelectorAll(row)].map((tr) => {
  const a = tr.querySelector("[data-issue-link]"); const box = a.closest("[title]") ?? a.parentElement; const clip = box.getBoundingClientRect(); const line = parseFloat(getComputedStyle(a).lineHeight) || 20; const r = document.createRange(); r.selectNodeContents(a);
  const on = [...r.getClientRects()].filter((x) => x.width > 0.5).map((x) => ({ l: Math.floor((x.top - clip.top + 2) / line), w: x.width, in: x.top < clip.bottom - 3 && x.bottom > clip.top + 3 }));
  const last = Math.max(...on.map((x) => x.l)); const extras = [...box.querySelectorAll("a:not([data-issue-link]), [data-testid^=issue-progress-]")].map((n) => { const b = n.getBoundingClientRect(); return { b: [b.left, b.right, b.top, b.bottom], cut: b.bottom > clip.bottom + 1 || b.top < clip.top - 1 }; });
  const words = [...r.getClientRects()].filter((x) => x.width > 0.5 && x.top < clip.bottom - 2).map((x) => [x.left, x.right, x.top, x.bottom]); const hits = (p, q) => Math.min(p[1], q[1]) - Math.max(p[0], q[0]) > 1 && Math.min(p[3], q[3]) - Math.max(p[2], q[2]) > 3;
  return { key: tr.dataset.issueRow, h: Math.round(tr.getBoundingClientRect().height), none: !on.some((x) => x.in), noFirst: !on.some((x) => x.in && x.l === 0), goesOn: last > 1, sign: on.some((x) => x.in && x.l === 1), two: last === 1, over: extras.some((e) => !e.cut && words.some((w) => hits(e.b, w))), clampable: getComputedStyle(box).webkitLineClamp, hidden: extras.filter((e) => e.cut).length, facts: [...tr.querySelectorAll("td")].map((c) => c.innerText.trim()).filter((t) => /^\d+$/.test(t)).length };
}), ROW);
for (const width of (process.env.WIDTHS ?? "390,1440").split(",").map(Number)) {
  const { context, errors, page } = await open(width); await page.goto(`${origin}/projects/INFRA/issues?view=done${Q}`); await page.locator(ROW).first().waitFor({ timeout: 45_000 }); await page.waitForTimeout(3500);
  const all = new Map(); let pages = 0;
  for (let n = 0; n < PAGES; n += 1) {
    if (n === 0) await picture(page, `p4-${E}-${width}${Q ? "-title" : ""}`);
    const before = all.size; let foot = false;
    for (let y = 0; y < 5600; y += 320) { for (const r of await look(page)) all.set(r.key, r); if (foot) break; foot = await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (b && !(/auto|scroll/.test(getComputedStyle(b).overflowY) && b.scrollHeight > b.clientHeight + 1)) b = b.parentElement; b ??= document.scrollingElement; b.scrollTop = top; return b.scrollTop < top - 1; }, [ROW, y + 320]); await page.waitForTimeout(110); }
    pages += 1; if (all.size === before) { console.log(`   page ${n + 1} gave no new row`); break; }
    const first = await page.evaluate((row) => document.querySelector(row).dataset.issueRow, ROW); const next = page.getByRole("button", { name: /^Next/ }).first(); if (n + 1 < PAGES) { await page.evaluate(() => scrollTo(0, 1e6)); await next.click(); await page.waitForFunction(([row, was]) => { const t = document.querySelector(row); return t && t.dataset.issueRow !== was; }, [ROW, first], { timeout: 30_000 }).catch(() => {}); await page.waitForTimeout(1800); await page.evaluate(() => scrollTo(0, 0)); }
  }
  const rows = [...all.values()]; const k = (f) => { const l = rows.filter(f); return `${l.length}${l.length ? ` ${l.slice(0, 8).map((r) => r.key).join(" ")}` : ""}`; };
  console.log(`@@ ${E} ${width}${Q}: rows ${rows.length} on ${pages} pages; no title drawn ${k((r) => r.none)}; empty first line ${k((r) => r.noFirst)}; whole ${rows.filter((r) => !r.goesOn).length} (${rows.filter((r) => r.two).length} on two lines); cut with the sign ${rows.filter((r) => r.goesOn && r.sign).length}; CUT WITHOUT THE SIGN ${k((r) => r.goesOn && !r.sign)}; something drawn over the title ${k((r) => r.over)}; counts or keys hidden ${rows.filter((r) => r.hidden).length}; clamp ${[...new Set(rows.map((r) => r.clampable))]}; heights ${[...new Set(rows.map((r) => r.h))].sort((a, b) => a - b).join("/")}; page errors ${errors.length}`);
  await context.close();
}
await end();
