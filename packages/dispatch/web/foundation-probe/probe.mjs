import { createServer } from "node:http";
import { readFile, writeFile } from "node:fs/promises";
import { extname, resolve, sep } from "node:path";
import { chromium } from "@playwright/test";

const [directory, destination, variant] = process.argv.slice(2);
if (!directory || !destination || !variant) throw new Error("usage: node probe.mjs <probe-dist> <result.json> <variant>");
const root = resolve(directory);
const server = createServer(async (request, response) => {
  try {
    const path = resolve(root, `.${new URL(request.url, "http://localhost").pathname}`);
    if (path !== root && !path.startsWith(`${root}${sep}`)) throw new Error("path outside probe output");
    const file = path === root || request.url.split("?")[0] === "/" ? resolve(root, "index.html") : path;
    response.setHeader("Content-Type", ({ ".js": "text/javascript", ".css": "text/css", ".html": "text/html" })[extname(file)] ?? "application/octet-stream");
    response.end(await readFile(file));
  } catch {
    response.statusCode = 404;
    response.end("Not found");
  }
});
await new Promise((done) => server.listen(0, "127.0.0.1", done));
const origin = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch({ headless: true, args: ["--no-sandbox"] });
const page = await browser.newPage({ viewport: { width: 900, height: 700 } });
page.setDefaultTimeout(5000);
const pageErrors = [];
page.on("pageerror", (error) => pageErrors.push(String(error)));
const controls = ["display-menu", "action-menu", "popover", "dialog", "select", "multi-select", "nested-multi-select", "tooltip"];
const observations = [];
const failures = [];
async function load(control, edge = false) {
  await page.goto(`${origin}/?control=${control}${edge ? "&edge=1" : ""}`, { waitUntil: "networkidle" });
  await page.locator("[data-state]").waitFor();
  if (control === "nested-multi-select") await page.getByRole("button", { name: "Filter", exact: true }).click();
}
function trigger(control) {
  if (control === "action-menu") return page.getByRole("button", { name: "More actions", exact: true });
  if (control === "nested-multi-select") return page.getByRole("button", { name: "Filter by project", exact: true });
  return page.locator("[data-probe-target] button").first();
}
async function snapshot() {
  return page.evaluate(() => {
    const active = document.activeElement;
    const popups = [...document.querySelectorAll('[role="dialog"],[role="menu"],[role="listbox"],[role="tooltip"]')].filter((node) => {
      const rect = node.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0 && getComputedStyle(node).visibility !== "hidden";
    });
    return {
      state: JSON.parse(document.querySelector("[data-state]").textContent),
      focus: active ? { tag: active.tagName, role: active.getAttribute("role"), name: active.getAttribute("aria-label") ?? active.textContent?.trim().slice(0, 80), activeDescendant: active.getAttribute("aria-activedescendant"), inPopup: popups.some((node) => node.contains(active)), inTrigger: !!active.closest("[data-probe-target]") } : null,
      popups: popups.map((node) => { const r = node.getBoundingClientRect(); return { role: node.getAttribute("role"), name: node.getAttribute("aria-label"), x: r.x, y: r.y, width: r.width, height: r.height, fits: r.left >= -1 && r.top >= -1 && r.right <= innerWidth + 1 && r.bottom <= innerHeight + 1 }; }),
    };
  });
}
try {
  for (const control of controls) {
    const row = { control, keys: [], selection: null, positioning: null, error: null };
    observations.push(row);
    try {
      for (const key of ["Enter", "Space", "ArrowDown"]) {
        await load(control);
        const opener = trigger(control);
        await opener.focus();
        await page.keyboard.press(key);
        await page.waitForTimeout(350);
        const opened = await snapshot();
        if (opened.state.open) {
          await page.keyboard.press("ArrowDown");
          const arrow = await snapshot();
          await page.keyboard.press(control === "select" ? "p" : "n");
          const typeahead = await snapshot();
          await page.keyboard.press("Escape");
          await page.waitForTimeout(350);
          const escaped = await snapshot();
          await opener.focus();
          await page.keyboard.press("Enter");
          await page.waitForTimeout(350);
          await page.keyboard.press("Tab");
          await page.waitForTimeout(350);
          row.keys.push({ key, opened, arrow, typeahead, escaped, afterTab: await snapshot() });
        } else {
          row.keys.push({ key, opened });
        }
      }
      await load(control);
      if (control === "tooltip") {
        await trigger(control).hover();
        await page.waitForTimeout(1800);
        row.hover = await snapshot();
        await page.mouse.move(1, 1);
        await trigger(control).focus();
        await page.waitForTimeout(1800);
        row.keyboardFocus = await snapshot();
        await trigger(control).click();
      } else {
        await trigger(control).click();
        await page.waitForTimeout(350);
        if (!(await snapshot()).state.open) throw new Error("pointer press did not open the control");
        if (control === "display-menu") await page.getByText("Newest first", { exact: true }).click();
        if (control === "action-menu") await page.getByText("Ask back", { exact: true }).click();
        if (control === "popover") await page.getByRole("button", { name: "Unfollow", exact: true }).click();
        if (control === "dialog") {
          await page.getByRole("textbox", { name: "Note (optional)", exact: true }).fill("Not my question.");
          await page.getByRole("dialog").getByRole("button", { name: "Decline to answer", exact: true }).click();
        }
        if (control === "select") await page.getByRole("option", { name: "P2", exact: true }).click();
        if (control.endsWith("multi-select")) {
          await page.getByRole("option", { name: "ACME", exact: true }).click();
          // A second choice must be possible without reopening a multi-select.
          await page.getByRole("option", { name: "DEMO", exact: true }).click();
        }
      }
      await page.waitForTimeout(350);
      row.selection = await snapshot();
      const wanted = { "display-menu": "newest", "action-menu": "ask-back", popover: "unfollow", dialog: "declined", select: "2", tooltip: "copied" }[control];
      if (wanted && row.selection.state.picked !== wanted) throw new Error(`selection was ${row.selection.state.picked}, expected ${wanted}`);
      if (control.endsWith("multi-select") && (!row.selection.state.selected.includes("ACME") || !row.selection.state.selected.includes("DEMO"))) throw new Error("multi-select did not retain two choices");
      await page.setViewportSize({ width: 400, height: 300 });
      await load(control, true);
      const box = await trigger(control).boundingBox();
      if (control === "tooltip") { await trigger(control).hover(); await page.waitForTimeout(1800); }
      else { await trigger(control).click(); await page.waitForTimeout(350); }
      row.positioning = { trigger: box, ...(await snapshot()) };
      await page.setViewportSize({ width: 900, height: 700 });
    } catch (error) {
      row.error = String(error);
      failures.push(`${control}: ${error}`);
      await page.setViewportSize({ width: 900, height: 700 });
    }
  }
} finally {
  await browser.close();
  await new Promise((done) => server.close(done));
}
const result = { variant, browser: "Chromium from the pinned Dispatch browser image", scope: "standalone fixed data; not the live application or an accessibility conformance audit", pageErrors, failures, observations };
await writeFile(destination, `${JSON.stringify(result, null, 2)}\n`);
console.log(`FOUNDATION_PROBE_BEGIN ${variant}`);
console.log(JSON.stringify(result));
console.log(`FOUNDATION_PROBE_END ${variant}`);
if (pageErrors.length || failures.length) process.exitCode = 1;
