// Done's title, its first line above the parent's key: which link takes a press there? Each px of the drawn words at the middle and at the lower quarter of line 1, and of line 2. LABEL, DIST, ENGINE, WIDTHS, TOUCH.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
import { readFileSync } from "node:fs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8"));
const rows = [...whole.filter((i) => i.parent && !i.progress?.children && !i.progress?.tasks).slice(0, 25), ...whole.filter((i) => i.parent && (i.progress?.children || i.progress?.tasks)).slice(0, 25)];
for (const width of (process.env.WIDTHS ?? "390,1440").split(",").map(Number)) {
  const { context, errors, page } = await open(width);
  await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: rows }));
  const go = async () => { await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(700); };
  await go();
  const got = await page.evaluate((row) => [...document.querySelectorAll(row)].map((tr) => {
    const link = tr.querySelector("[data-issue-link]"); const box = link.closest("[title]"); const a = box.querySelector("a:not([data-issue-link])"); if (!a || tr.getBoundingClientRect().bottom > innerHeight - 90) return;
    const clip = box.getBoundingClientRect(); const line = parseFloat(getComputedStyle(link).lineHeight); const r = document.createRange(); r.selectNodeContents(link);
    const drawn = [...r.getClientRects()].filter((q) => q.width > 1).map((q) => ({ l: Math.floor((q.top - clip.top + 2) / line), left: q.left, right: Math.min(q.right, clip.right) }));
    const count = (n, part) => { let all = 0; let parent = 0; let spot; for (const q of drawn.filter((d) => d.l === n)) for (let x = Math.ceil(q.left); x < q.right; x += 1) { const y = clip.top + line * (n + part); const at = document.elementFromPoint(x, y)?.closest("a"); all += 1; if (at === a) { parent += 1; spot ??= [x + 10, y]; } } return { all, parent, spot }; };
    const k = document.createRange(); k.selectNodeContents(a); const kb = k.getBoundingClientRect();
    return { issue: tr.dataset.issueRow, parent: a.textContent.trim(), keyTop: Math.round(kb.top - clip.top), keyW: Math.round(kb.width), middle1: count(0, 0.5), low1: count(0, 0.75), middle2: count(1, 0.5) };
  }).filter(Boolean), ROW);
  const sum = (k) => { const hit = got.filter((g) => g[k].parent > 0); return `${hit.length} of ${got.length} rows, ${hit.length ? `${Math.min(...hit.map((g) => g[k].parent))}-${Math.max(...hit.map((g) => g[k].parent))} px of ${Math.max(...got.map((g) => g[k].all))}` : "0 px"}`; };
  console.log(`@@ ${process.env.LABEL} ${width}: words of the TITLE that open the PARENT: line 1 middle ${sum("middle1")}; line 1 lower quarter ${sum("low1")}; line 2 middle ${sum("middle2")}; the key starts ${[...new Set(got.map((g) => g.keyTop))]} px down, ${[...new Set(got.map((g) => g.keyW))]} px wide`);
  const one = got.find((g) => g.middle1.spot); if (one) { const phone = width < 600; if (phone) await page.touchscreen.tap(...one.middle1.spot); else await page.mouse.click(...one.middle1.spot); await page.waitForTimeout(900); console.log(`   ${phone ? "a tap" : "a click"} on the middle of ${one.issue}'s first line, above ${one.parent}, opens ${page.url().replace(origin, "").slice(0, 60)}`); }
  console.log(`   errors ${errors.length}`); await context.close();
}
await end();
