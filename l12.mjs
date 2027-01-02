// Point 12: every done issue with a count, 50 at a time: does a title that goes on say so? LABEL, DIST, ENGINE, WIDTHS, MOST (rows).
import { readFileSync, writeFileSync } from "node:fs";
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8"));
const both = whole.filter((i) => i.progress?.children || i.progress?.tasks).slice(0, Number(process.env.MOST ?? 600));
const long = whole.filter((i) => i.parent && !i.progress?.children && !i.progress?.tasks).sort((a, b) => b.key.length - a.key.length || b.title.length - a.title.length).slice(0, 50);
const rename = (i) => (process.env.PARENT === "long" && i.parent ? { ...i, parent: typeof i.parent === "string" ? i.parent.replace(/^[A-Z]+-/, "WAREHOUSES-") : { ...i.parent, key: i.parent.key?.replace(/^[A-Z]+-/, "WAREHOUSES-") } } : i);
// CLAIMS=<done>/<total> gives each row that many claim steps, which no stored answer has.
const claims = (i) => { const [done, total] = (process.env.CLAIMS ?? "").split("/").map(Number); return total ? { ...i, progress: { children: null, tasks: null, ...i.progress, claim_steps: { done, total } } } : i; };
const rows = [...both, ...long].map(claims).map(rename).map((i) => (process.env.KEYS === "long" ? { ...i, key: i.key.replace(/^INFRA-/, "WAREHOUSES-") } : i));
for (const width of (process.env.WIDTHS ?? "390,1440").split(",").map(Number)) {
  const { context, errors, page } = await open(width, process.env.CLOCK);
  if (process.env.SHORT === "1") await page.addInitScript(() => { const cut = () => { for (const n of document.querySelectorAll("[data-testid^=issue-progress-]")) { const w = document.createTreeWalker(n, NodeFilter.SHOW_TEXT); while (w.nextNode()) { const t = w.currentNode.data; const next = t.replace(/\s*(children|child|tasks|task)\b/, ""); if (next !== t) w.currentNode.data = next; } } }; new MutationObserver(cut).observe(document, { childList: true, subtree: true }); });
  let chunk = [];
  await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: chunk }));
  const seen = new Map();
  for (let at = 0; at < rows.length; at += 50) {
    chunk = rows.slice(at, at + 50);
    await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`);
    await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(700);
    for (let y = 0; y < 4000; y += 350) {
      for (const r of await page.evaluate((row) => [...document.querySelectorAll(row)].map((tr) => {
        const a = tr.querySelector("[data-issue-link]"); const box = a.closest("[title]"); const clip = box.getBoundingClientRect(); const r = document.createRange(); r.selectNodeContents(a);
        const line = parseFloat(getComputedStyle(a).lineHeight);
        const on = [...r.getClientRects()].filter((x) => x.width > 0.5).map((x) => ({ l: Math.floor((x.top - clip.top + 2) / line), w: x.width, r: x.right }));
        const extras = [...box.querySelectorAll("a:not([data-issue-link]), [data-testid^=issue-progress-]")].map((n) => { const b = n.getBoundingClientRect(); return { t: n.textContent.trim(), b: [b.left, b.right, b.top, b.bottom], cut: b.bottom > clip.bottom + 1 || b.top < clip.top - 1 || b.right > clip.right + 1, left: b.left, right: b.right }; });
        const seenParts = extras.filter((e) => !e.cut); const hits = (p, q) => Math.min(p[1], q[1]) - Math.max(p[0], q[0]) > 1 && Math.min(p[3], q[3]) - Math.max(p[2], q[2]) > 3 ? Math.round(Math.min(p[1], q[1]) - Math.max(p[0], q[0])) : 0;
        const words = [...r.getClientRects()].filter((x) => x.width > 0.5 && x.top < clip.bottom - 2).map((x) => [x.left, x.right, x.top, x.bottom]);
        const over = [...seenParts.flatMap((e) => words.map((w) => hits(e.b, w))), ...seenParts.flatMap((e, n) => seenParts.slice(n + 1).map((f) => hits(e.b, f.b)))].filter(Boolean); const beyond = seenParts.map((e) => Math.round(Math.max(clip.left - e.b[0], e.b[1] - clip.right))).filter((n) => n > 1);
        const firstSeen = Math.min(...seenParts.filter((e) => e.b[2] >= clip.top + line - 4).map((e) => e.left), clip.right); const end2 = Math.max(0, ...on.filter((x) => x.l === 1).map((x) => x.r)); const gap = extras.some((e) => e.cut) ? Math.round(firstSeen - Math.min(end2, firstSeen)) : 0; const spare = extras.filter((e) => e.cut).map((e) => Math.round(e.right - e.left));
        const second = on.filter((x) => x.l === 1); const start = Math.min(...extras.filter((e) => !e.cut).map((e) => e.left));
        return { key: tr.dataset.issueRow, h: Math.round(tr.getBoundingClientRect().height), goesOn: Math.max(...on.map((x) => x.l)) > 1, second: second.length > 0, secondWidth: Math.round(second.reduce((s, x) => s + x.w, 0)), room: Math.round(start - clip.left), over, beyond, gap, spare, cut: extras.filter((e) => e.cut).map((e) => e.t), extras: extras.map((e) => e.t) };
      }), ROW)) seen.set(r.key, r);
      if (!(await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollTop = top; return b.scrollTop >= top - 1; }, [ROW, y + 350]))) break;
      await page.waitForTimeout(90);
    }
  }
  const all = [...seen.values()]; const silent = all.filter((r) => r.goesOn && !r.second); const cut = all.filter((r) => r.cut.length);
  console.log(`@@ ${process.env.LABEL} ${width}: ${all.length} of ${rows.length} rows, ${all.filter((r) => r.goesOn).length} titles go on; WITHOUT A SIGN ${silent.length} ${silent.slice(0, 6).map((r) => `${r.key}(${r.extras.join("/")}, room ${r.room})`).join(" ")}; least room for the second line ${Math.min(...all.filter((r) => r.goesOn && r.extras.length && Number.isFinite(r.room)).map((r) => r.room))} px; counts or keys cut ${cut.length} ${cut.slice(0, 6).map((r) => `${r.key}(${r.extras.join("/")} cut ${r.cut.join("/")})`).join(" ")}; DRAWN OVER EACH OTHER ${all.filter((r) => r.over.length).length} ${all.filter((r) => r.over.length).slice(0, 4).map((r) => `${r.key}(${r.extras.join("/")} by ${r.over.join("/")} px)`).join(" ")}; beyond the cell ${all.filter((r) => r.beyond.length).length}; where a count is hidden and the title goes on, px between its words and the next part: most ${Math.max(0, ...cut.filter((r) => r.goesOn).map((r) => r.gap))}, over 60 px in ${cut.filter((r) => r.goesOn && r.gap > 60).length} ${cut.filter((r) => r.goesOn && r.gap > 60).slice(0, 4).map((r) => r.key + ":" + r.gap).join(" ")}; hidden although a count would fit ${cut.filter((r) => r.gap > Math.min(...r.spare) + 8).length} ${cut.filter((r) => r.gap > Math.min(...r.spare) + 8).slice(0, 5).map((r) => `${r.key}(${r.cut.join("/")} ${r.spare.join("/")} px, free ${r.gap}${r.goesOn ? ", title goes on" : ""})`).join(" ")}; heights ${[...new Set(all.map((r) => r.h))]}; errors ${errors.length}`);
  writeFileSync(`l12-${process.env.LABEL}-${width}.json`, JSON.stringify(all));
  if (cut.length) { chunk = rows.filter((i) => cut.slice(0, 12).some((r) => r.key === i.key)); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor(); await page.waitForTimeout(1500); await picture(page, `l12-${process.env.LABEL}-${width}-cut`); }
  const worst = [...silent, ...[...all].filter((r) => r.goesOn && r.extras.length).sort((a, b) => a.room - b.room)].slice(0, 8).map((r) => r.key);
  chunk = rows.filter((i) => worst.includes(i.key)); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor(); await page.waitForTimeout(1500);
  await picture(page, `l12-${process.env.LABEL}-${width}`);
  await context.close();
}
await end();
