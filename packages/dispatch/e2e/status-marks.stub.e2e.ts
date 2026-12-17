/** @stack stub
 *  The marks every stream draws (INFRA-6758 t-foundation; Verification c-fixes rows 4, 7 and 8):
 *  each issue status's rings icon (`components/list/status-glyph.ts`), 16 px square, one icon
 *  for each status, named and with no word beside it, as a reference in a comment draws it
 *  (`refs/RefLink.tsx`); and in the Inbox's rows, priority in one grey and urgency grey but for
 *  Blocking's red. Each row reads what the page draws over one fixed answer, so it runs against
 *  a recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The
 *  stubbed layer"). The Board's cards and the Issues list's rows draw no status mark of their
 *  own: a card stands in its status's column, and a row in its status's group. */
import { expect, type Locator, type Page } from "@playwright/test";

import { createAsk, createComment, createIssue, createProject, patchIssue } from "./api";
import { stubbed } from "./stub/stub-test";

const agent = {
  actor: { id: "e2e-status-marks", kind: "session" as const },
  as: "agent" as const,
};

const DASHED = "circle r=6.25 dash=2.45 1.83";
const RING = "circle r=6.25";

/** Each status, and the first two shapes that tell its rings icon from every other's: the dashed
 *  ring before the work is taken on, the ring once it is to do, the pie that fills a quarter at
 *  a time as the work moves, and done's disc and check. */
const ICONS = {
  triage: { first: DASHED, second: "circle r=1.75" },
  icebox: { first: DASHED, second: "path M5 8h6" },
  backlog: { first: DASHED, second: null },
  todo: { first: RING, second: null },
  in_progress: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z" },
  testing: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z" },
  needs_review: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z" },
  retro: { first: RING, second: "circle r=3.75" },
  done: { first: "circle r=7", second: "path M4.9 8.2l2.1 2.1 4.1-4.6" },
} as const;

type Shown = keyof typeof ICONS;

const SHOWN = Object.keys(ICONS) as Shown[];

/** The words each status is named by. */
const NAMES: Record<Shown, string> = {
  backlog: "Backlog",
  done: "Done",
  icebox: "Icebox",
  in_progress: "In progress",
  needs_review: "Needs review",
  retro: "Retro",
  testing: "Testing",
  todo: "Todo",
  triage: "Triage",
};

/** One issue in each status, a comment that names each of them, and in the Inbox one ask of
 *  each urgency on issues of P0, P1 and P3. */
const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const targets: Partial<Record<Shown, string>> = {};
  for (const status of SHOWN) {
    const target = await createIssue({ project: "CORE", title: `Target ${status}` });
    await patchIssue(target.key, { status });
    targets[status] = target.key;
  }
  const source = await createIssue({ project: "CORE", title: "Status marks source" });
  const named = SHOWN.map((status) => `dispatch://${targets[status]}`);
  await createComment(source.key, { body: `See ${named.join(", ")}.` }, agent);
  const asks: Record<string, string> = {};
  for (const [urgency, priority] of [
    ["blocking", 0],
    ["high", 1],
    ["med", 3],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title: `Asked ${urgency}` });
    await patchIssue(issue.key, { priority });
    const ask = await createAsk(issue.key, { question: `Ask ${urgency}`, urgency }, agent);
    asks[urgency] = ask.id;
  }
  return { asks, source: source.key, targets: targets as Record<Shown, string> };
});

/** What a drawn mark shows: the status it names, its name, its test id, its size, its first two
 *  shapes, and any words drawn in it. */
async function markOf(mark: Locator) {
  return mark.evaluate((svg) => {
    const shape = (element: Element | undefined) => {
      if (element === undefined) return null;
      if (element.tagName === "path") return `path ${element.getAttribute("d")}`;
      const dash = element.getAttribute("stroke-dasharray");
      return `circle r=${element.getAttribute("r")}${dash === null ? "" : ` dash=${dash}`}`;
    };
    const box = svg.getBoundingClientRect();
    return {
      first: shape(svg.children[0]),
      glyph: svg.getAttribute("data-status-glyph"),
      name: svg.getAttribute("aria-label"),
      second: shape(svg.children[1]),
      size: `${Math.round(box.width)} by ${Math.round(box.height)}`,
      testId: svg.getAttribute("data-testid"),
      words: (svg.textContent ?? "").trim(),
    };
  });
}

test("a reference in a comment draws its issue status's own rings icon, 16 px square, named and with no word", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const drawn = new Set<string>();
  for (const status of SHOWN) {
    const link = turns.locator(`a[data-dispatch-ref][href="/issues/${scene.targets[status]}"]`);
    await expect(link).toBeVisible();
    const mark = link.locator("svg[data-status-glyph]");
    await expect(mark).toHaveCount(1);
    const read = await markOf(mark);
    expect(read).toEqual({
      ...ICONS[status],
      glyph: status,
      name: NAMES[status],
      size: "16 by 16",
      testId: `status-icon-rings-${status}`,
      words: "",
    });
    drawn.add(await mark.innerHTML());
  }
  // No two statuses draw the same icon.
  expect(drawn.size).toBe(SHOWN.length);
});

/** The colours of `element`, as the page draws them. */
async function coloursOf(element: Locator) {
  return element.evaluate((node) => {
    const style = getComputedStyle(node);
    return { background: style.backgroundColor, color: style.color };
  });
}

/** The colour the page draws `className` in, read from a probe it adds and takes away. */
async function colourOfClass(page: Page, className: string): Promise<string> {
  return page.evaluate((name) => {
    const probe = document.createElement("span");
    probe.className = name;
    document.body.append(probe);
    const colour = getComputedStyle(probe).color;
    probe.remove();
    return colour;
  }, className);
}

test("the Inbox draws every priority in one grey, and urgency grey but for Blocking's red", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?assignee=everyone");
  const row = (urgency: string) => page.locator(`[data-inbox-row="${scene.asks[urgency]}"]`);
  for (const urgency of Object.keys(scene.asks)) await expect(row(urgency)).toBeVisible();

  const priorities = await Promise.all(
    ["blocking", "high", "med"].map((urgency) =>
      coloursOf(row(urgency).locator('[data-list-part="priority"] span').first())
    )
  );
  expect(new Set(priorities.map((colours) => JSON.stringify(colours))).size).toBe(1);

  const urgency = async (name: string) =>
    (await coloursOf(row(name).locator(`[data-inbox-urgency="${name}"]`))).color;
  const red = await colourOfClass(page, "text-page-failed");
  expect(await urgency("blocking")).toBe(red);
  expect(await urgency("high")).not.toBe(red);
  expect(await urgency("med")).not.toBe(red);
  expect(await urgency("high")).not.toBe(await urgency("med"));
});
