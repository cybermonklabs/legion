/** @stack real scratch pictures */
import { createIssue, createProject } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { refPicker } from "./ref-picker";
import { expect, test } from "./test";
import { asUser } from "./users";

const WINDOWS = [
  { name: "1280", viewport: { width: 1280, height: 900 }, hasTouch: false, font: 16 },
  { name: "390t", viewport: { width: 390, height: 844 }, hasTouch: true, font: 16 },
  { name: "280t32", viewport: { width: 280, height: 900 }, hasTouch: true, font: 32 },
];

for (const { name, viewport, hasTouch, font } of WINDOWS) {
  test("token box " + name, async ({ browser }, info) => {
    test.setTimeout(120_000);
    const alice = await asUser(browser, "alice", { viewport, hasTouch });
    const page = await alice.newPage();
    await page.addInitScript((size) => document.addEventListener("DOMContentLoaded", () => { document.documentElement.style.fontSize = size + "px"; }), font);
    await page.goto("/settings");
    await page.getByRole("button", { name: "New token" }).click();
    const dialog = page.getByRole("dialog", { name: "New token" });
    await dialog.getByLabel("Label", { exact: true }).fill("Architect " + name);
    await dialog.getByRole("button", { name: "Create token" }).click();
    await expect(dialog).toHaveCount(0);
    const box = page.getByRole("status").filter({ hasText: "Copy this token now." });
    await expect(box).toBeVisible();
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await box.scrollIntoViewIfNeeded();
      await page.waitForTimeout(300);
      await box.screenshot({ path: info.outputPath("token-" + name + "-" + colorScheme + "-actual.png") });
      const read = await box.evaluate((el) => {
        const s = getComputedStyle(el);
        const o = el.getBoundingClientRect();
        const wide = [...el.querySelectorAll("*")].filter((n) => { const r = n.getBoundingClientRect(); return r.width > 0 && (r.right > o.right + 0.5 || r.left < o.left - 0.5) && !n.closest("pre, [tabindex]"); }).map((n) => n.tagName + ":" + n.className);
        return { box: [o.left, o.width, o.height], radius: s.borderTopLeftRadius, padding: s.padding, shadow: s.boxShadow, border: s.borderTopColor, bg: s.backgroundColor, active: document.activeElement?.textContent?.slice(0, 40), page: document.documentElement.scrollWidth + "/" + innerWidth, heading: getComputedStyle(el.querySelector("h3")!).fontSize, wide };
      });
      console.log("LOOK token", name, colorScheme, JSON.stringify(read));
    }
    if (name === "1280") {
      await box.getByRole("button", { name: "Copy token" }).focus();
      await box.screenshot({ path: info.outputPath("token-" + name + "-focus-actual.png") });
    }
    await alice.close();
    expect("the pictures", "scratch: a red row keeps its files").toBe("kept");
  });

  test("reference list " + name, async ({ browser }, info) => {
    test.setTimeout(120_000);
    await createProject({ key: "CORE", name: "Core" });
    for (const title of ["Mirror the ledger", "Rotate the signing key", "Read each shard once"]) await createIssue({ project: "CORE", title });
    const issue = await createIssue({ project: "CORE", title: "Reference list", spec: "Top line\n\n- First point\n  - Second point\n    - Third point\n      - Fourth point\n\nLast line\n" });
    const alice = await asUser(browser, "alice", { viewport, hasTouch });
    const page = await alice.newPage();
    await page.addInitScript((size) => document.addEventListener("DOMContentLoaded", () => { document.documentElement.style.fontSize = size + "px"; }), font);
    await openSpec(page, issue.key, "Last line");
    await placeCaret(page, "after", "Top line");
    await page.keyboard.press("Enter");
    await page.keyboard.type("#");
    const list = refPicker(page);
    await expect(list).toBeVisible();
    await page.waitForTimeout(800);
    const frame = await list.boundingBox();
    if (frame === null) throw new Error("no list");
    for (const point of ["Second point", "Third point", "Fourth point"]) {
      const at = await documentEditor(page).getByText(point, { exact: true }).boundingBox();
      if (at === null) continue;
      if (!hasTouch) await page.mouse.move(frame.x + frame.width + 60, at.y + at.height / 2, { steps: 4 });
      await page.waitForTimeout(400);
      for (const [layer, z] of [["new", ""], ["old", "50"]] as const) {
        const read = await list.evaluate((node, z) => {
          let box: HTMLElement | null = node as HTMLElement;
          while (box !== null && getComputedStyle(box).position !== "fixed") box = box.parentElement;
          if (box === null) return "no fixed box";
          box.style.zIndex = z;
          const mine = box.getBoundingClientRect();
          const handles = [...document.querySelectorAll<HTMLElement>(".proof-outline-controls, .dispatch-action-bar, .mark-selection-bar, header, nav, [data-testid]")].filter((h) => { const p = getComputedStyle(h).position; const r = h.getBoundingClientRect(); return (p === "fixed" || p === "sticky" || p === "absolute") && r.width > 0 && r.left < mine.right && r.right > mine.left && r.top < mine.bottom && r.bottom > mine.top && !box!.contains(h) && !h.contains(box!); });
          return { z: getComputedStyle(box).zIndex, list: [mine.left, mine.top, mine.width, mine.height].map(Math.round), under: handles.map((h) => { const r = h.getBoundingClientRect(); const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return (h.dataset.testid ?? h.className ?? h.tagName) + " z" + getComputedStyle(h).zIndex + " at " + Math.round(r.left) + "," + Math.round(r.top) + " " + Math.round(r.width) + "x" + Math.round(r.height) + " top: " + (hit === null ? "none" : box!.contains(hit) ? "the list" : h.contains(hit) ? "the bar" : hit.tagName); }) };
        }, z);
        console.log("LOOK list", name, point, layer, JSON.stringify(read));
        if (point === "Third point") for (const colorScheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme });
          await page.waitForTimeout(200);
          await page.screenshot({ path: info.outputPath("list-" + name + "-" + layer + "-" + colorScheme + "-actual.png") });
        }
      }
    }
    await alice.close();
    expect("the pictures", "scratch: a red row keeps its files").toBe("kept");
  });
}
