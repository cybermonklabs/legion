/** @stack real scratch of a reader: pictures and measurements of the row of view buttons */
import { appendFileSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import type { BrowserContextOptions } from "@playwright/test";

import {
  answerAsk,
  baseUrl,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  patchIssue,
  userHeaders,
} from "./api";
import { setDefaultFont } from "./default-font";
import { gotoIssue, issuePage, presetToolbar } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { SELECTORS, threadsPath, threadsView } from "./issue-page-threads";
import { expectView, type IssueView, viewPanel } from "./issue-views";
import { readPresses } from "./press-areas";
import { besideTouchTest } from "./mouse-beside-touch";
import { sessionIds } from "./session-ids";
import { type Browser, expect, type Page } from "./test";
import { signIn } from "./users";

const OUT = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "/nowhere", "view-choices");
mkdirSync(join(OUT, "pics"), { recursive: true });
const ONLY = process.env.VC_ONLY ?? "";
const PROJECT = "VIEW";

const test = besideTouchTest;
test.use({ conversation: "rule" });

function note(kind: string, facts: object): void {
  appendFileSync(`${OUT}/measured.jsonl`, `${JSON.stringify({ kind, ...facts })}\n`);
}

async function postIn(key: string, body: string): Promise<string> {
  const posted = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, await posted.clone().text()).toBe(true);
  return ((await posted.json()) as { id: string }).id;
}

async function propose(key: string, under: string, text: string): Promise<void> {
  const written = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionIds.planner, kind: "session" },
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(written.status, await written.clone().text()).toBe(200);
}

async function seedFull(): Promise<string> {
  await createProject({ key: PROJECT, name: "Views of a conversation" });
  const { key } = await createIssue({
    project: PROJECT,
    spec: "## What the log is for\n\nThe log keeps each write in the place it was written, and a reader finds every write again at that place.\n\n:::requirement{#r1}\nA write that fails stays in the log until a person removes it.\n:::\n\n## What stays as it is\n\nThe store keeps its own copy. Nothing in the store changes its place.\n",
    title: "Keep every write of the log where it was written, with its photos",
  });
  await createIssueArtifact(key, {
    content: `## Steps\n\n:::plan_task{#t0 serves="dispatch://${key}/spec#b-r1"}\nWrite the log before the store.\n:::\n\n| Step | Work |\n| --- | --- |\n| 1 | Write the log |\n| 2 | Read it back |\n`,
    name: "plan.md",
  });
  await createIssueArtifact(key, {
    content: "## How it is checked\n\nEach write is read back once after the store is stopped.\n",
    name: "verification.md",
  });
  await createIssueArtifact(
    key,
    {
      content: `:::decision{#d1 shaped="dispatch://${key}/spec#b-r1"}\n### The log is written before the store\n\nA failed write is then still in the log. Shapes dispatch://${key}/spec#b-r1.\n:::\n`,
      name: "choices.md",
    },
    { as: "agent" }
  );
  const post = await postIn(key, "Keep the photos too, and say where each of them stands.");
  await propose(key, `dispatch://${key}/comment/${post}`, "The log keeps every photo beside its write.");
  const { id } = await createAsk(key, {
    options: [{ label: "The log" }, { label: "The store" }],
    question: "Where does a write go first?",
  });
  await answerAsk(id, { expected_edited_at: null, selected: ["The log"] });
  await propose(key, `dispatch://${key}/ask/${id}`, "Each write goes to the log before the store.");
  await createAsk(key, {
    options: [{ label: "A week" }, { label: "A month" }],
    question: "How long does the log keep a write?",
  });
  for (let at = 1; at <= 12; at += 1) await postIn(key, `Thought ${at} about the log.`);
  await patchIssue(key, { labels: ["dispatch", "testing"] });
  return key;
}

async function seedToday(parent: string): Promise<string> {
  const { key } = await createIssue({
    parent,
    project: PROJECT,
    spec: "The reader finds every write again at its place.",
    title: "Read the log back",
  });
  return key;
}

const VIEWS: readonly (readonly [IssueView, string])[] = [
  ["All", "conversation"],
  ["Spec", "spec"],
  ["Verification", "verification"],
  ["Plan", "plan"],
  ["Decisions", "decisions"],
];

async function settle(page: Page, view: IssueView): Promise<void> {
  await expectView(page, view);
  await expect(viewPanel(page, view)).toBeVisible();
  if (view === "All") await expect(page.locator("#issue-everything-panel [data-tree-row]").first()).toBeVisible();
  if (view === "Spec") {
    await expect(page.getByRole("button", { name: "Copy link to block" })).toBeVisible();
  }
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await page.waitForTimeout(700);
}

async function measure(page: Page): Promise<object> {
  return page.evaluate(() => {
    const round = (n: number) => Math.round(n * 100) / 100;
    const box = (el: Element | null | undefined) => {
      if (!el) return null;
      const b = el.getBoundingClientRect();
      return { b: round(b.bottom), h: round(b.height), l: round(b.left), r: round(b.right), t: round(b.top), w: round(b.width) };
    };
    const group = document.querySelector('fieldset[aria-label="View"]');
    if (!(group instanceof HTMLElement)) return { error: "no group" };
    const row = group.parentElement as HTMLElement;
    const chips = [...group.querySelectorAll("button")];
    const tablist = document.querySelector('[role="tablist"][aria-label="Issue detail"]');
    const tabs = [...(tablist?.querySelectorAll('[role="tab"]') ?? [])];
    const tools = [...row.querySelectorAll("button, a, [role=combobox], input")].filter(
      (el) => !group.contains(el)
    );
    const panel = row.parentElement;
    const shown = [...(panel?.children ?? [])].find(
      (el) => el !== row && !(el as HTMLElement).hidden
    );
    const PRESS = 'button, a[href], [role="tab"], [role="treeitem"], input, textarea, [contenteditable="true"], summary, [role="button"], [role="combobox"]';
    const nameOf = (el: Element | null) =>
      el === null
        ? "nothing"
        : `${el.getAttribute("role") ?? el.tagName.toLowerCase()}:${(el.getAttribute("aria-label") ?? el.textContent ?? "").trim().slice(0, 40)}`;
    const reach = (el: Element) => {
      const b = el.getBoundingClientRect();
      const cx = b.left + b.width / 2;
      const cy = b.top + b.height / 2;
      const hits: Record<string, { from: number; to: number }> = {};
      let own = 0;
      let all = 0;
      let first = Number.NaN;
      let last = Number.NaN;
      for (let dy = -30.5; dy < 31; dy += 1) {
        const met = document.elementFromPoint(cx, cy + dy);
        const ctl = met?.closest(PRESS) ?? null;
        if (ctl === el) {
          if (Number.isNaN(first)) first = dy;
          last = dy;
        }
      }
      const left = Math.min(b.left, cx - 22);
      const right = Math.max(b.right, cx + 22);
      for (let y = cy - 21.5; y < cy + 22; y += 1) {
        for (let x = left + 0.5; x < right; x += 1) {
          all += 1;
          const met = document.elementFromPoint(x, y);
          const ctl = met?.closest(PRESS) ?? null;
          if (ctl === el) own += 1;
          else {
            const name = nameOf(ctl);
            const dy = round(y - cy);
            const seen = hits[name];
            if (seen === undefined) hits[name] = { from: dy, to: dy };
            else {
              seen.from = Math.min(seen.from, dy);
              seen.to = Math.max(seen.to, dy);
            }
          }
        }
      }
      return { all, midColumn: round(last - first + 1), missed: hits, name: nameOf(el), own };
    };
    const look = (el: Element) => {
      const s = getComputedStyle(el);
      return {
        bg: s.backgroundColor,
        border: `${s.borderTopWidth} ${s.borderTopColor}`,
        color: s.color,
        font: `${s.fontSize}/${s.lineHeight} ${s.fontWeight} ${s.fontFamily.slice(0, 24)}`,
        pad: s.padding,
        radius: s.borderTopLeftRadius,
      };
    };
    const cut = [...row.querySelectorAll("*"), ...(tablist?.querySelectorAll("*") ?? [])]
      .filter((el) => el instanceof HTMLElement && el.scrollWidth > el.clientWidth + 1 && getComputedStyle(el).overflowX !== "visible")
      .map((el) => `${nameOf(el)} ${(el as HTMLElement).scrollWidth}>${(el as HTMLElement).clientWidth}`);
    return {
      chipLook: chips.map(look),
      chips: chips.map((c) => ({ ...box(c), name: c.textContent, pressed: c.getAttribute("aria-pressed") })),
      cut,
      group: box(group),
      groupGap: getComputedStyle(group).gap,
      media: {
        anyCoarse: matchMedia("(any-pointer: coarse)").matches,
        anyFine: matchMedia("(any-pointer: fine)").matches,
        dark: matchMedia("(prefers-color-scheme: dark)").matches,
      },
      page: { client: document.documentElement.clientWidth, scroll: document.documentElement.scrollWidth, y: window.scrollY },
      reachChips: chips.map(reach),
      reachTabs: tabs.map(reach),
      reachTools: tools.map(reach),
      row: box(row),
      rowGap: getComputedStyle(row).gap,
      shown: { ...box(shown), id: shown?.id, first: nameOf(shown?.querySelector(PRESS) ?? null), firstBox: box(shown?.querySelector(PRESS)) },
      tabLook: tabs.slice(0, 2).map(look),
      tabWrap: box(tablist?.parentElement),
      tablist: box(tablist),
      tabs: tabs.map((t) => ({ ...box(t), name: t.textContent, selected: t.getAttribute("aria-selected") })),
      tools: tools.map((t) => ({ ...box(t), name: nameOf(t) })),
      treeSection: box(document.querySelector("[data-tree-view]")),
    };
  });
}

type Pointer = "mouse" | "touch" | "both";

async function open(
  browser: Browser,
  width: number,
  pointer: Pointer,
  scheme: "light" | "dark",
  extra: BrowserContextOptions = {}
): Promise<Page> {
  const context = await browser.newContext({
    baseURL: baseUrl,
    colorScheme: scheme,
    deviceScaleFactor: 2,
    hasTouch: pointer === "touch",
    isMobile: pointer === "touch" && width < 768,
    viewport: { height: width < 768 ? 844 : 900, width },
    ...extra,
  });
  await signIn(context, "alice", { conversation: "rule" });
  return context.newPage();
}

async function crop(page: Page, path: string): Promise<void> {
  const size = page.viewportSize() ?? { height: 900, width: 1440 };
  const top = await page
    .getByRole("tablist", { name: "Issue detail" })
    .evaluate((el) => el.getBoundingClientRect().top);
  const y = Math.max(0, top - 24);
  await page.screenshot({
    clip: { height: Math.min(420, size.height - y), width: size.width, x: 0, y },
    path,
  });
}

for (const pointer of ["mouse", "touch"] as const)
  for (const width of [1440, 800, 390])
test(`zz-pictures ${pointer} ${width}`, async ({ browser }) => {
  test.setTimeout(240_000);
  const key = await seedFull();
  {
    {
      for (const scheme of ["light", "dark"] as const) {
        const run = `${width}-${pointer}-${scheme}`;
        if (!new RegExp(ONLY).test(run)) continue;
        const page = await open(browser, width, pointer, scheme);
        for (const [view, address] of VIEWS.slice(0, 2)) {
          await page.goto(`/issues/${key}/${address}`);
          await settle(page, view);
          note("view", { run, view, ...(await measure(page)) });
          await crop(page, `${OUT}/pics/${run}-${view}.png`);
        }
        await page.context().close();
      }
    }
  }
});

for (const pointer of ["mouse", "touch", "both"] as const)
  for (const width of [1440, 1280, 800, 390])
test(`zz-new-page ${pointer} ${width}`, async ({ browser, besideTouch }) => {
  test.setTimeout(240_000);
  const key = await seedFull();
  {
    {
      for (const scheme of ["light", "dark"] as const) {
        if (pointer === "both" && (scheme === "dark" || width < 1280)) continue;
        const run = `${width}-${pointer}-${scheme}`;
        if (!new RegExp(ONLY).test(run)) continue;
        const page = await open(pointer === "both" ? besideTouch : browser, width, pointer, scheme);
        await withIssuePage(page.context(), "alice");
        await page.goto(threadsPath(key));
        await expect(issuePage(page)).toHaveCount(1);
        const chips = threadsView(page).locator(SELECTORS.choices).getByRole("button");
        await expect(chips).toHaveCount(4);
        await page.waitForTimeout(800);
        const boxes = await chips.evaluateAll((all) => all.map((el) => { const b = el.getBoundingClientRect(); return [el.textContent, b.left, b.top, b.width, b.height].map((v) => typeof v === "number" ? Math.round(v * 10) / 10 : v); }));
        const room = await chips.first().evaluate((el) => el.parentElement?.getBoundingClientRect().width);
        note("threads", { boxes, room, run, reads: await readPresses(chips) });
        await page.evaluate(() => window.scrollTo(0, 0));
        await page.screenshot({ path: `${OUT}/pics/new-${run}-threads.png` });
        if (width >= 1280) {
          const toggles = presetToolbar(page).getByRole("button");
          note("presets", {
            run,
            count: await toggles.count(),
            pressed: await toggles.evaluateAll((all) => all.filter((el) => el.getAttribute("aria-pressed") === "true").map((el) => el.textContent)),
            reads: await readPresses(toggles),
          });
        }
        await gotoIssue(page, `/issues/${key}/verification`);
        const filter = issuePage(page).locator("[data-verification-chips] button");
        await expect(filter).not.toHaveCount(0);
        await page.waitForTimeout(500);
        note("filter", { run, reads: await readPresses(filter), boxes: await filter.evaluateAll((all) => all.map((el) => { const b = el.getBoundingClientRect(); return [el.textContent, Math.round(b.top), Math.round(b.width), Math.round(b.height)]; })) });
        await page.evaluate(() => window.scrollTo(0, 0));
        await page.screenshot({ path: `${OUT}/pics/new-${run}-verification.png` });
        await page.context().close();
      }
    }
  }
});

test("zz-large-font", async ({ browser }) => {
  test.setTimeout(300_000);
  const key = await seedFull();
  for (const pointer of ["mouse", "touch"] as const) {
    const page = await open(browser, 390, pointer, "light");
    await setDefaultFont(page, 32);
    for (const [view, address] of VIEWS.slice(0, 2)) {
      await page.goto(`/issues/${key}/${address}`);
      await settle(page, view);
      await page.getByRole("tablist", { name: "Issue detail" }).evaluate((el) => {
        window.scrollBy(0, el.getBoundingClientRect().top - 80);
      });
      await page.waitForTimeout(200);
      note("large", { pointer, view, ...(await measure(page)) });
      await page.screenshot({ path: `${OUT}/pics/390-${pointer}-font32-${view}.png` });
      await page.screenshot({ fullPage: true, path: `${OUT}/pics/390-${pointer}-font32-${view}-full.png` });
    }
    await page.context().close();
  }
});

