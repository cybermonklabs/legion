/** @stack real a probe: sizes and pictures of every list trigger on the pages that hold badges and plain triggers */
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { selectRow } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const agent = { actor: { id: "e2e-probe", kind: "session" as const }, as: "agent" as const };

const SIZES = [
  { height: 900, name: "1440-mouse", touch: false, width: 1440 },
  { height: 900, name: "700-mouse", touch: false, width: 700 },
  { height: 900, name: "1366-touch", touch: true, width: 1366 },
  { height: 900, name: "1024-touch", touch: true, width: 1024 },
  { height: 844, name: "390-touch", touch: true, width: 390 },
] as const;

const readings: Record<string, unknown> = {};

function look(target: Locator): Promise<unknown> {
  return target.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const style = getComputedStyle(element);
    const hit = (x: number, y: number) => {
      const found = document.elementFromPoint(x, y);
      return found !== null && element.contains(found);
    };
    const [middleX, middleY] = [box.left + box.width / 2, box.top + box.height / 2];
    let [up, down, left, right] = [0, 0, 0, 0];
    while (up < 60 && hit(middleX, middleY - up - 1)) up += 1;
    while (down < 60 && hit(middleX, middleY + down + 1)) down += 1;
    while (left < 200 && hit(middleX - left - 1, middleY)) left += 1;
    while (right < 200 && hit(middleX + right + 1, middleY)) right += 1;
    let opacity = 1;
    for (let node: Element | null = element; node !== null; node = node.parentElement)
      opacity *= Number(getComputedStyle(node).opacity);
    const words = element.querySelector("span, svg")?.getBoundingClientRect();
    return {
      box: [box.width, box.height].map((value) => Math.round(value * 10) / 10),
      colour: style.color,
      corner: style.borderTopLeftRadius,
      cursor: style.cursor,
      font: `${style.fontSize} ${style.fontWeight}`,
      opacity: Math.round(opacity * 100) / 100,
      place: [box.left, box.top + window.scrollY].map((value) => Math.round(value * 10) / 10),
      press: [left + right + 1, up + down + 1],
      words: words === undefined ? null : [words.left, words.top + window.scrollY].map((value) => Math.round(value * 10) / 10),
    };
  });
}

function ring(target: Locator): Promise<unknown> {
  return target.evaluate((element) => {
    const read = (node: Element) => {
      const style = getComputedStyle(node);
      return `outline ${style.outlineStyle} ${style.outlineWidth} ${style.outlineColor} off ${style.outlineOffset}; shadow ${style.boxShadow.slice(0, 160)}`;
    };
    return [read(element), element.parentElement === null ? "" : read(element.parentElement)];
  });
}

async function readAll(page: Page, at: string, draw: (name: string) => string): Promise<void> {
  await page.mouse.move(5, 5);
  await page.waitForTimeout(500);
  await page.screenshot({ animations: "disabled", path: draw(`page-${at}.png`) });
  const triggers = page.locator("button[aria-haspopup='listbox']").filter({ visible: true });
  const count = await triggers.count();
  readings[`${at} count`] = count;
  for (let index = 0; index < count; index += 1) {
    const trigger = triggers.nth(index);
    if (index >= (await triggers.count())) break;
    await trigger.scrollIntoViewIfNeeded();
    const name = await trigger.evaluate((element) => {
      const ids = element.getAttribute("aria-labelledby")?.split(" ") ?? [];
      const named = ids.map((id) => document.getElementById(id)?.textContent ?? "").join(" ");
      return (named || element.getAttribute("aria-label") || element.textContent || "").trim();
    });
    const key = `${at} ${index} ${name}`;
    readings[key] = await look(trigger);
    const box = await trigger.boundingBox();
    const size = page.viewportSize();
    const file = name.replace(/[^A-Za-z0-9]+/g, "_").slice(0, 40);
    const shoot = async (state: string) => {
      if (box === null || size === null) return;
      const [x, y] = [Math.max(0, box.x - 16), Math.max(0, box.y - 16)];
      await page.screenshot({
        animations: "disabled",
        clip: {
          height: Math.max(1, Math.min(size.height - y, box.height + 32)),
          width: Math.max(1, Math.min(size.width - x, box.width + 32)),
          x,
          y,
        },
        path: draw(`one-${at}-${index}-${file}-${state}.png`),
      });
    };
    await shoot("rest");
    await page.keyboard.press("Shift");
    await trigger.focus();
    await page.waitForTimeout(120);
    readings[`${key} ring`] = await ring(trigger);
    await shoot("focus");
    await trigger.evaluate((element) => (element as HTMLElement).blur());
  }
}

for (const size of SIZES)
test(`PROBE every list trigger ${size.name}`, async ({ browser }, info) => {
  test.setTimeout(600_000);
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ priority: 1, project: "CORE", repo: "acme/widgets", title: "An open issue" });
  const closed = await createIssue({ priority: 2, project: "CORE", repo: "acme/widgets", title: "A closed issue" });
  const plain = await createIssue({ project: "CORE", title: "An issue with nothing set" });
  await patchIssue(open.key, { assignee: "alice" });
  const ask = await createAsk(open.key, { options: [{ label: "A" }, { label: "B" }], question: "Which one?" }, agent);
  const bare = await createAsk(plain.key, { options: [{ label: "A" }, { label: "B" }], question: "And this?" }, agent);
  await patchIssue(closed.key, { assignee: "alice" });
  await patchIssue(closed.key, { status: "done" });
  const draw = (name: string) => info.outputPath(name);
  const path = info.outputPath("readings.json");
  mkdirSync(dirname(path), { recursive: true });
    for (const layout of ["app", "page"] as const) {
      const alice = await asUser(browser, "alice", {
        hasTouch: size.touch,
        viewport: { height: size.height, width: size.width },
      });
      if (layout === "page") await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      for (const scheme of size.name === "1440-mouse" ? (["light", "dark"] as const) : (["light"] as const)) {
        await page.emulateMedia({ colorScheme: scheme });
        for (const [kind, issue] of [["open", open], ["closed", closed], ["plain", plain]] as const) {
          await page.goto(`/issues/${issue.key}/conversation`);
          await expect(page.getByText(issue.title).filter({ visible: true }).first()).toBeVisible();
          const details = page.getByRole("button", { name: /^(Show )?[Dd]etails/ }).filter({ visible: true }).first();
          const folded = (await details.count()) > 0 && (await details.getAttribute("aria-expanded")) === "false";
          if (folded) await details.click();
          await readAll(page, `${size.name}-${scheme}-${layout}-${kind}`, draw);
          writeFileSync(path, JSON.stringify(readings, null, 1));
        }
        if (layout === "page") continue;
        await page.goto("/projects/CORE/issues");
        await expect(page.getByText(open.title).filter({ visible: true }).first()).toBeVisible();
        await readAll(page, `${size.name}-${scheme}-list`, draw);
        for (const [kind, one] of [["p1", ask], ["none", bare]] as const) {
          await page.goto("/?assignee=everyone");
          await selectRow(page, one.id);
          await readAll(page, `${size.name}-${scheme}-inbox-${kind}`, draw);
          writeFileSync(path, JSON.stringify(readings, null, 1));
        }
      }
      await alice.close();
    }
});
