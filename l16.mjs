// A phone held sideways, 844 x 390, touch: can each choice of Open's panel Filter and of Done's menu Created by be reached? LABEL, DIST, ENGINE=webkit.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const reach = (page, rootSel, itemSel) => page.evaluate(async ([rootSel, itemSel]) => {
  const roots = [...document.querySelectorAll(rootSel)].filter((n) => n.getBoundingClientRect().height > 0); const root = roots.at(-1); if (!root) return { none: rootSel };
  const box = root.getBoundingClientRect(); const items = [...root.querySelectorAll(itemSel)].filter((n) => n.getClientRects().length); const not = []; const moved = new Set(); const small = [];
  const say = (n) => (n.getAttribute("aria-label") || n.innerText || n.placeholder || n.tagName).replace(/\s+/g, " ").trim().slice(0, 40);
  for (const n of items) {
    const hidden = []; for (let p = n.parentElement; p; p = p.parentElement) hidden.push([p, p.scrollTop]);
    n.scrollIntoView({ block: "nearest" }); await new Promise((d) => requestAnimationFrame(d));
    for (const [p, top] of hidden) if (p.scrollTop !== top && !/auto|scroll/.test(getComputedStyle(p).overflowY) && p !== document.documentElement && p !== document.body) moved.add(p.className.slice?.(0, 40) ?? p.tagName);
    const r = n.getBoundingClientRect(); const at = document.elementFromPoint(r.left + Math.min(r.width / 2, 60), r.top + r.height / 2);
    const label = n.closest("label"); if (!(at && (n.contains(at) || at.contains(n) && root.contains(at) || label?.contains(at))) || r.bottom > innerHeight + 1 || r.top < -1) not.push(`${say(n)} at ${Math.round(r.top)}-${Math.round(r.bottom)}, hit ${at ? at.tagName + "." + String(at.className).slice(0, 30) : "nothing"}`);
    if (r.height < 24) small.push(say(n));
  }
  const after = root.getBoundingClientRect();
  return { window: [innerWidth, innerHeight], panelWasAt: [Math.round(box.top), Math.round(box.bottom)], panelIsAt: [Math.round(after.top), Math.round(after.bottom)], items: items.length, first: items[0] && say(items[0]), last: items.at(-1) && say(items.at(-1)), notReached: not.length, not: not.slice(0, 6), movedAHiddenBox: [...moved], pageScrolled: Math.round(scrollY), pageScrolls: document.documentElement.scrollHeight - innerHeight };
}, [rootSel, itemSel]);
for (const [view, press] of [["open", "panel"], ["done", "menu"], ["open", "menu"], ["done", "panel"]].filter((x) => !process.env.ONLY || process.env.ONLY === x.join("-"))) {
  const { context, errors, page } = await open(844); await page.setViewportSize({ height: 390, width: 844 });
  await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : ""}`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3500);
  if (view === "open" && press === "panel" || view === "done" && press === "menu") await picture(page, `l16-${process.env.LABEL}-${view}-page`);
  const name = press === "panel" ? /^Filter(?: \(?\d+.*)?$/ : /^Filter Created by/; const b = page.getByRole("button", { name }).first();
  if (!(await b.count())) { console.log(`@@ ${process.env.LABEL} ${view} ${press}: NO BUTTON`, await page.getByRole("button").evaluateAll((l) => l.map((n) => n.getAttribute("aria-label") ?? n.innerText).slice(0, 30))); await context.close(); continue; }
  await b.scrollIntoViewIfNeeded(); const before = await b.boundingBox(); await b.tap(); await page.waitForTimeout(1500); if (press === "menu") await page.getByRole("option").first().waitFor({ timeout: 30_000 }); if (press === "menu") await page.waitForFunction(() => ![...document.querySelectorAll("*")].some((n) => n.children.length === 0 && /Reading the agents/.test(n.textContent)), undefined, { timeout: 60_000 }); await picture(page, `l16-${process.env.LABEL}-${view}-${press}`);
  const own = await b.getAttribute("aria-controls"); const root = own && (await page.locator(`[id="${own}"]`).count()) ? `[id="${own}"]` : "[role=dialog],[data-radix-popper-content-wrapper],[data-anchored-panel]";
  const got = await reach(page, root, press === "menu" ? "[role=option], input" : "button, input, select, a, [role=option], [role=checkbox], [role=button]");
  console.log(`@@ ${process.env.LABEL} ${view} ${press}, button at ${Math.round(before.y)}: ${JSON.stringify(got)}`);
  await picture(page, `l16-${process.env.LABEL}-${view}-${press}-end`);
  if (press === "menu") { const last = page.getByRole("option").last(); const said = await last.getAttribute("aria-label"); await last.tap({ timeout: 4000 }).then(() => page.waitForTimeout(900)).then(async () => console.log(`   tapped the last one, "${said?.slice(0, 50)}": ${await page.locator(ROW).count()} rows, ${page.url().replace(origin, "").slice(0, 110)}`), (e) => console.log(`   THE LAST ONE TAKES NO TAP: ${e.message.split("\n")[0]}`)); }
  console.log(`   errors ${errors.length}`); await context.close();
}
await end();
