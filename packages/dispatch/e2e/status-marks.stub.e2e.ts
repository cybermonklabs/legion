/** @stack stub
 *  The one status mark every reference draws: the rings icon (`components/list/status-glyph.ts`),
 *  16 px square, one icon for each status, in the status's colour. The row reads the references
 *  in a comment (`refs/RefLink.tsx`) over one fixed answer, so it runs against a recording rather
 *  than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The Board's
 *  cards and the Issues list's rows draw no status mark of their own: a card stands in its
 *  status's column, and a row in its status's group. */
import { expect, type Locator } from "@playwright/test";

import { createComment, createIssue, createProject, patchIssue } from "./api";
import { stubbed } from "./stub/stub-test";

const agent = {
  actor: { id: "e2e-status-marks", kind: "session" as const },
  as: "agent" as const,
};

/** The statuses the row reads, and the first two shapes that tell each one's rings icon from the
 *  others: the ring, the pie that fills as the work moves, and done's disc and check. */
const ICONS = {
  todo: { first: "circle r=6.25", second: null },
  in_progress: { first: "circle r=6.25", second: "path M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z" },
  needs_review: { first: "circle r=6.25", second: "path M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z" },
  done: { first: "circle r=7", second: "path M4.9 8.2l2.1 2.1 4.1-4.6" },
} as const;

type Shown = keyof typeof ICONS;

const SHOWN = Object.keys(ICONS) as Shown[];

/** One issue in each status of `ICONS`, and a comment that names each of them. */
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
  return { source: source.key, targets: targets as Record<Shown, string> };
});

/** What a drawn mark shows: the status it names, its test id, its size, and its first two
 *  shapes. */
async function markOf(mark: Locator) {
  return mark.evaluate((svg) => {
    const shape = (element: Element | undefined) =>
      element === undefined
        ? null
        : element.tagName === "path"
          ? `path ${element.getAttribute("d")}`
          : `circle r=${element.getAttribute("r")}`;
    const box = svg.getBoundingClientRect();
    return {
      first: shape(svg.children[0]),
      glyph: svg.getAttribute("data-status-glyph"),
      second: shape(svg.children[1]),
      size: `${Math.round(box.width)} by ${Math.round(box.height)}`,
      testId: svg.getAttribute("data-testid"),
    };
  });
}

test("a reference in a comment draws the rings icon of its issue's status, 16 px square", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  for (const status of SHOWN) {
    const link = turns.locator(`a[data-dispatch-ref][href="/issues/${scene.targets[status]}"]`);
    await expect(link).toBeVisible();
    const mark = link.locator("svg[data-status-glyph]");
    await expect(mark).toHaveCount(1);
    expect(await markOf(mark)).toEqual({
      ...ICONS[status],
      glyph: status,
      size: "16 by 16",
      testId: `status-icon-rings-${status}`,
    });
  }
});
