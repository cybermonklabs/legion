/** @stack real each row seeds one issue through the server with long words in seven of its tabs
 *  and a note in the eighth, loads each tab of the new page, and reads where the body and the
 *  tab's boxes end beside Details */

import { editArtifact, getIssue } from "./api";
import { resizeTo } from "./frames";
import { gotoIssue } from "./issue-page";
import { type RowSeed, seedRows } from "./issue-page-g";
import { asPlanner } from "./issue-page-h";
import { withDetailsShut, withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect, type Page } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

const TABS = [
  { tab: "dashboard", words: "waits1 waits2" },
  { tab: "conversation", words: "plan1 plan2" },
  { tab: "spec", words: "spec1 spec2" },
  { tab: "verification", words: "check1 check2" },
  { tab: "decisions", words: "decided1 decided2" },
  { tab: "plan", words: "task1 task2" },
  { tab: "threads", words: "mine1 mine2" },
  { tab: "artifacts", words: "notes.md" },
] as const;

const WIDE = [1280, 1440, 1920, 2560] as const;

function paragraph(lead: string): string {
  return `${Array.from({ length: 300 }, (_unused, at) => `${lead}${at + 1}`).join(" ")}.`;
}

async function seedLongWords(): Promise<RowSeed> {
  const seed = await seedRows();
  const artifacts = (await getIssue(seed.key)).artifacts ?? [];
  const idOf = (slug: string) => artifacts.find((artifact) => artifact.slug === slug)?.id ?? "";
  const insert = (markdown: string) => ({
    ops: [{ after: "end", markdown, op: "insert" as const }],
  });
  const shaped = `dispatch://${seed.key}/spec#b-r-one`;
  await editArtifact(
    idOf(seed.slugs.spec),
    insert(`:::requirement{#r-long}\n${paragraph("spec")}\n:::\n`)
  );
  await editArtifact(
    idOf(seed.slugs.spec),
    insert(
      `:::decision{#d-long shaped="${shaped}"}\n### Keep the words long\n\n${paragraph("decided")}\n:::\n`
    ),
    asPlanner
  );
  await editArtifact(
    idOf(seed.slugs.plan),
    insert(`:::plan_task{#t-long}\n${paragraph("task")}\n:::\n`),
    asPlanner
  );
  await editArtifact(
    idOf(seed.slugs.verification),
    insert(
      `:::check{#c-long surface="browser" run="bun run e2e" when="before_merge"}\n${paragraph("check")}\n:::\n`
    )
  );
  return seed;
}

function readTab(words: string) {
  const px = (value: string) => Number.parseFloat(value) || 0;
  const widthWithout = (box: HTMLElement, released: readonly string[]) => {
    const saved = released.map((name) => ({
      name,
      priority: box.style.getPropertyPriority(name),
      value: box.style.getPropertyValue(name),
    }));
    for (const name of released)
      box.style.setProperty(name, name === "width" ? "auto" : "none", "important");
    const width = box.getBoundingClientRect().width;
    for (const { name, priority, value } of saved) {
      if (value === "") box.style.removeProperty(name);
      else box.style.setProperty(name, value, priority);
    }
    return width;
  };
  const shown = (element: Element) => {
    const box = element.getBoundingClientRect();
    return getComputedStyle(element).visibility !== "hidden" && box.width > 0 && box.height > 0;
  };
  const label = (element: Element) =>
    `${element.tagName.toLowerCase()}.${(element.getAttribute("class") ?? "").trim().replace(/\s+/g, ".")}`.slice(
      0,
      200
    );
  const stacks = (element: Element) => {
    const style = getComputedStyle(element);
    if (style.display.includes("flex")) return style.flexDirection.startsWith("column");
    if (style.display.includes("grid"))
      return style.gridTemplateColumns.trim().split(/\s+/).length === 1;
    return ["block", "flow-root", "list-item"].includes(style.display);
  };
  const dock = document.querySelector("[data-details-dock]");
  const dockWidth = Math.round(dock?.getBoundingClientRect().width ?? 0);
  const walker = document.createTreeWalker(
    document.querySelector("[data-issue-page]") ?? document.body,
    NodeFilter.SHOW_TEXT
  );
  let anchor: HTMLElement | null = null;
  for (let node = walker.nextNode(); node !== null && anchor === null; node = walker.nextNode()) {
    const parent = node.parentElement;
    if (parent === null || !(node.textContent ?? "").includes(words)) continue;
    if (dock?.contains(parent) !== true && shown(parent)) anchor = parent;
  }
  let row: HTMLElement | null = anchor;
  while (row !== null && dock !== null && !row.contains(dock)) row = row.parentElement;
  if (anchor === null || row === null || dock === null) {
    return { caps: [], dockWidth, drawn: false, gaps: [0, 0] };
  }
  let body: HTMLElement = anchor;
  while (body.parentElement !== null && body.parentElement !== row) body = body.parentElement;
  const rowBox = row.getBoundingClientRect();
  const rowStyle = getComputedStyle(row);
  const left = rowBox.left + row.clientLeft + px(rowStyle.paddingLeft);
  const right =
    rowBox.left +
    row.clientLeft +
    row.clientWidth -
    px(rowStyle.paddingRight) -
    dock.getBoundingClientRect().width;
  const bodyBox = body.getBoundingClientRect();
  const caps: string[] = [];
  for (
    let box: HTMLElement | null = anchor;
    box !== null && box !== body;
    box = box.parentElement
  ) {
    const style = getComputedStyle(box);
    if (style.display === "contents" || style.display.startsWith("inline")) continue;
    if (style.position === "absolute" || style.position === "fixed") continue;
    let parent = box.parentElement;
    while (parent !== null && getComputedStyle(parent).display === "contents")
      parent = parent.parentElement;
    const widthSet =
      box.style.width !== "" || /(^|\s)([^\s:]+:)*w-(\[|\d)/.test(box.getAttribute("class") ?? "");
    const released = [
      ...(style.maxWidth === "none" ? [] : ["max-width"]),
      ...(parent !== null && stacks(parent) && widthSet ? ["width"] : []),
    ];
    if (released.length === 0) continue;
    const before = box.getBoundingClientRect().width;
    const after = widthWithout(box, released);
    if (after - before > 1) {
      caps.push(
        `${label(box)} is ${Math.round(before)} px and ${Math.round(after)} px without its ${released.join(" and ")}`
      );
    }
  }
  return {
    caps,
    dockWidth,
    drawn: true,
    gaps: [Math.round(bodyBox.left - left), Math.round(right - bodyBox.right)],
  };
}

async function readEveryTab(
  page: Page,
  key: string,
  widths: readonly number[],
  details: "open" | "shut"
): Promise<void> {
  for (const { tab, words } of TABS) {
    await gotoIssue(page, `/issues/${key}/${tab}`);
    const drawn = await page
      .getByText(words)
      .filter({ visible: true })
      .first()
      .waitFor({ timeout: 15_000 })
      .then(
        () => true,
        () => false
      );
    expect.soft(drawn, `the ${tab} tab draws "${words}"`).toBe(true);
    if (!drawn) continue;
    for (const width of widths) {
      await resizeTo(page, { height: width >= 768 ? 900 : 844, width });
      const reading = await page.evaluate(readTab, words);
      const where = `${tab} at ${width} px with Details ${details}`;
      expect.soft(reading.drawn, `${where}: "${words}" stands outside Details`).toBe(true);
      if (!reading.drawn) continue;
      expect
        .soft(
          details === "open" && width >= 1280 ? reading.dockWidth >= 280 : reading.dockWidth === 0,
          `${where}: Details is ${reading.dockWidth} px wide beside the body`
        )
        .toBe(true);
      expect
        .soft(reading.gaps, `${where}: the body stops short of the room at its left and right`)
        .toEqual([0, 0]);
      expect
        .soft(reading.caps, `${where}: a box between the words and the body is held narrower`)
        .toEqual([]);
    }
  }
}

for (const details of ["open", "shut"] as const) {
  // SLOW(>=2s): one seeded issue with long words in each tab, then eight tabs each loaded once and read at four widths.
  test(`each tab of the new page spans the room beside Details ${details} at 1280, 1440, 1920 and 2560 px`, async ({
    page,
  }) => {
    test.setTimeout(300_000);
    if (details === "shut") await withDetailsShut(page.context(), "alice");
    const seed = await seedLongWords();
    await page.setViewportSize({ height: 900, width: 1280 });
    await readEveryTab(page, seed.key, WIDE, details);
  });
}

// SLOW(>=2s): one seeded issue with long words in each tab, then eight tabs each loaded once at 390 px.
test("at 390 px each tab of the new page spans the screen @phone @phone-only", async ({ page }) => {
  test.setTimeout(300_000);
  const seed = await seedLongWords();
  await readEveryTab(page, seed.key, [390], "shut");
});
