// The parent's key in Done on a phone, by touch: taps above, on and below its words open the parent; taps on the title beside it open the issue. LABEL, DIST, ENGINE, WIDTHS.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
import { readFileSync } from "node:fs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8"));
const key = (i) => (typeof i.parent === "string" ? i.parent : i.parent?.key);
const some = [...whole.filter((i) => i.parent && !i.progress?.children && !i.progress?.tasks).slice(0, 4), ...whole.filter((i) => i.parent && (i.progress?.children || i.progress?.tasks)).slice(0, 4)];
const long = (i) => (process.env.PARENT === "long" ? { ...i, parent: typeof i.parent === "string" ? i.parent.replace(/^[A-Z]+-/, "WAREHOUSES-") : { ...i.parent, key: key(i).replace(/^[A-Z]+-/, "WAREHOUSES-") } } : i);
const rows = some.map(long);
for (const width of (process.env.WIDTHS ?? "390").split(",").map(Number)) {
  const { context, errors, page } = await open(width);
  await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: rows }));
  const go = async () => { await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(700); };
  await go();
  const spots = await page.evaluate((row) => [...document.querySelectorAll(row)].slice(0, 7).filter((tr) => { const t = tr.getBoundingClientRect(); return tr.contains(document.elementFromPoint(t.left + 60, t.bottom - 3)); }).map((tr) => {
    const link = tr.querySelector("[data-issue-link]"); const box = link.closest("[title]"); const a = box.querySelector("a:not([data-issue-link])"); if (!a) return;
    const r = document.createRange(); r.selectNodeContents(a); const w = r.getBoundingClientRect(); const x = w.left + w.width / 2; const mid = w.top + w.height / 2; const owns = (px, y) => { const at = document.elementFromPoint(px, y)?.closest("a"); return at === a ? "parent" : at === link ? "title" : at ? "other" : "none"; };
    let up = 0; while (up < 40 && owns(x, mid - up - 0.5) === "parent") up += 0.5; let down = 0; while (down < 40 && owns(x, mid + down + 0.5) === "parent") down += 0.5; let left = 0; while (left < 60 && owns(w.left - left - 0.5, mid) === "parent") left += 0.5; let right = 0; while (right < 60 && owns(w.right + right + 0.5, mid) === "parent") right += 0.5;
    const t = document.createRange(); t.selectNodeContents(link); const clip = box.getBoundingClientRect(); const line = parseFloat(getComputedStyle(link).lineHeight); const drawn = [...t.getClientRects()].filter((q) => q.width > 1 && q.top < clip.bottom - 2); const second = drawn.find((q) => Math.floor((q.top - clip.top + 2) / line) === 1);
    return { issue: tr.dataset.issueRow, parent: a.textContent.trim(), words: [Math.round(w.top), Math.round(w.bottom)], wordsH: Math.round(w.height * 10) / 10, x, top: w.top, bottom: w.bottom, area: up + down, up, down, left, right, cutText: a.scrollWidth > a.clientWidth + 1, first: drawn[0] && [drawn[0].left + 20, drawn[0].top + drawn[0].height / 2], above: drawn[0] && drawn[0].right > x + 2 && drawn[0].left < x - 2 ? [x, clip.top + line / 2] : undefined, reaches: [Math.round((mid - up - clip.top) * 10) / 10, Math.round((mid + down - clip.top) * 10) / 10], second: second && [second.left + second.width / 2, second.top + second.height / 2], counts: [...box.querySelectorAll("[data-testid^=issue-progress-]")].map((n) => n.textContent.trim()).join("/") };
  }).filter(Boolean), ROW);
  console.log(`@@ ${process.env.LABEL} ${width}: height of the press area ${[...new Set(spots.map((s) => s.area))].join("/")} px, from ${[...new Set(spots.map((s) => s.reaches.join(" to ")))].join("; ")} px of the cell, ${[...new Set(spots.map((s) => `${s.up} up ${s.down} down ${s.left} left ${s.right} right`))].slice(0, 3).join("; ")}; a parent's key cut ${spots.filter((s) => s.cutText).length} of ${spots.length}`);
  const bad = []; let taps = 0;
  const tap = async (s, what, x, y, want) => { await page.touchscreen.tap(x, y); await page.waitForTimeout(700); const at = /issues\/([A-Z0-9]+-\d+)|\/([A-Z0-9]+-\d+)(?:[/?#]|$)/.exec(page.url().replace(origin, "")); const got = at ? at[1] ?? at[2] : `nothing opened (${page.url().replace(origin, "").slice(0, 50)})`; taps += 1; if (got !== want) bad.push(`${s.issue}, ${what}: ${got}, want ${want}`); await go(); };
  for (const s of spots.slice(0, Number(process.env.ROWS ?? 4)).concat(spots.filter((s) => s.counts).slice(0, 2))) { await tap(s, "6 px above the words", s.x, s.top - 6, s.parent); await tap(s, "on the words", s.x, (s.top + s.bottom) / 2, s.parent); await tap(s, "6 px below the words", s.x, s.bottom + 6, s.parent); if (s.above) await tap(s, "the middle of line 1, straight above the key", ...s.above, s.issue); if (s.second) await tap(s, "the title's second line", ...s.second, s.issue); await tap(s, "the title's first line", ...s.first, s.issue); }
  console.log(`   ${taps} taps, wrong ${bad.length}${bad.map((b) => `\n      ${b}`).join("")}; errors ${errors.length} ${[...new Set(errors)].map((e) => e.slice(0, 160)).join(" || ")}`);
  await picture(page, `l20-${process.env.LABEL}-${width}`); await context.close();
}
await end();
