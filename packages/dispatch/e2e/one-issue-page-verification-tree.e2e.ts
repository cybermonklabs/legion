/** @stack real an issue whose conversation tree holds three requirements under a person's post and one
 *  check that serves two of them is written through the API, and the reader opens its Verification tab
 *  on the one page at six widths and by the keyboard from its Dashboard */

import { createIssue, createProject } from "./api";
import { viewportAt } from "./issue-page";
import { focusInside } from "./issue-page-i";
import { expectOpenTab } from "./issue-views";
import { expectPageLanded } from "./one-issue-page-landed";
import { expect, type Locator, type Page, test } from "./test";
import { comment, operate } from "./tree-store";

test.use({ conversation: "rule" });

const RUNBOOK = "https://example.com/runbook";

const WORDS = {
  a: "A saved draft is read back whole after a reload of the page.",
  b: "A draft typed in a second tab reaches the first tab unchanged.",
  c: "A draft typed offline is kept until the network comes back.",
  post: "Drafts must survive a reload and a second tab.",
} as const;

const RUN = "bun run e2e -- e2e/one-issue-page-verification-tree.e2e.ts";

interface Seeded {
  readonly key: string;
  readonly rows: {
    readonly a: string;
    readonly b: string;
    readonly c: string;
    readonly check: string;
  };
  readonly b: string;
}

const rowOf = (address: string) => address.split("/").slice(-2).join("/");

async function seedTree(): Promise<Seeded> {
  await createProject({ key: "TVER", name: "Verification in the tree" });
  const { key } = await createIssue({
    project: "TVER",
    title: "Drafts survive what the reader does",
  });
  const post = await comment(key, `dispatch://${key}`, WORDS.post, "alice");
  const under = `dispatch://${key}/comment/${post}`;
  const requirement = (text: string) =>
    operate(key, { kind: "requirement", op: "create", text, under });
  const a = await requirement(WORDS.a);
  const b = await requirement(WORDS.b);
  const c = await requirement(WORDS.c);
  const check = await operate(key, {
    fields: {
      negative_control: "Drop the write of the draft and the run fails.",
      run: RUN,
      surface: "browser",
    },
    kind: "check",
    op: "create",
    serves: [a.address, b.address],
    text: `Read [the runbook](${RUNBOOK}) before the run, and then ${b.address}.`,
    under,
  });
  return {
    b: b.address,
    key,
    rows: {
      a: rowOf(a.address),
      b: rowOf(b.address),
      c: rowOf(c.address),
      check: rowOf(check.address),
    },
  };
}

function verificationView(page: Page): Locator {
  return page.locator(
    '#issue-verification-panel section[aria-label="Verification"][data-tree-view="verification"]'
  );
}

function statement(view: Locator, row: string): Locator {
  return view.locator(`[data-view-requirement="${row}"]`);
}

function drawnWrong(view: Locator): Promise<readonly string[]> {
  return view.evaluate((section) => {
    const wrong: string[] = [];
    const box = (element: Element) => element.getBoundingClientRect();
    const name = (element: Element) =>
      [...element.attributes]
        .filter((each) => each.name.startsWith("data-view"))
        .map((each) => `${each.name}=${each.value}`)
        .join(" ") || element.tagName.toLowerCase();
    const scroller = document.scrollingElement;
    if (scroller !== null && scroller.scrollWidth > scroller.clientWidth) {
      wrong.push(`the page scrolls sideways by ${scroller.scrollWidth - scroller.clientWidth} px`);
    }
    if (section.scrollWidth > section.clientWidth) {
      wrong.push(`the view scrolls sideways by ${section.scrollWidth - section.clientWidth} px`);
    }
    const rows = [...section.querySelectorAll("[data-view-requirement], [data-view-check]")];
    for (const row of rows) {
      const outer = box(row);
      for (const inner of row.querySelectorAll("[data-view-field], [data-view-fails], code, a")) {
        const drawn = box(inner);
        if (drawn.width === 0) continue;
        if (drawn.left < outer.left - 0.5 || drawn.right > outer.right + 0.5) {
          wrong.push(`${name(inner)} reaches past ${name(row)}`);
        }
        if (
          inner.matches("[data-view-field], [data-view-fails]") &&
          inner.scrollWidth > inner.clientWidth + 0.5
        ) {
          wrong.push(`${name(inner)} cuts its words in ${name(row)}`);
        }
      }
    }
    const over = (first: DOMRect, second: DOMRect) =>
      Math.min(first.right, second.right) - Math.max(first.left, second.left) > 0.5 &&
      Math.min(first.bottom, second.bottom) - Math.max(first.top, second.top) > 0.5;
    for (const [at, first] of rows.entries()) {
      for (const second of rows.slice(at + 1)) {
        if (first.contains(second) || second.contains(first)) continue;
        if (over(box(first), box(second))) wrong.push(`${name(first)} overlaps ${name(second)}`);
      }
    }
    for (const requirement of section.querySelectorAll("[data-view-requirement]")) {
      const own = requirement.firstElementChild;
      if (own === null) continue;
      for (const check of requirement.querySelectorAll("[data-view-check], [data-view-no-check]")) {
        if (over(box(own), box(check))) wrong.push(`${name(check)} overlaps its statement`);
      }
    }
    return wrong;
  });
}

// SLOW(>=2s): one issue's tree written through the API, then the Verification tab loaded at six widths.
test("the tree's Verification tab draws each statement with the checks that serve it, a check's link and chip, and nothing past its row, on the one page", async ({
  page,
}) => {
  const seeded = await seedTree();
  const view = verificationView(page);
  for (const width of [1440, 1024, 800, 760, 390, 320]) {
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${seeded.key}/verification?issue_page=new`);
    await expectOpenTab(page, "Verification");
    await expect(view, `the Verification tab draws no tree view at ${width} px`).toBeVisible();
    await expect(
      view.locator("[data-view-requirement]"),
      `the view does not draw the three statements at ${width} px`
    ).toHaveCount(3);
    for (const served of [seeded.rows.a, seeded.rows.b]) {
      const checks = statement(view, served).locator("[data-view-check]");
      await expect(
        checks,
        `the statement ${served} does not hold the one check that serves it at ${width} px`
      ).toHaveCount(1);
      await expect(checks).toHaveAttribute("data-view-check", seeded.rows.check);
      const words = checks.locator(`a[href="${RUNBOOK}"]`);
      await expect(
        words,
        `the check's words draw no link to the runbook at ${width} px`
      ).toHaveText("the runbook");
      const chip = checks.locator("a[data-dispatch-ref]");
      await expect(
        chip,
        `the check's words draw no one chip for the second statement at ${width} px`
      ).toHaveCount(1);
      await expect(chip).toHaveAttribute("data-dispatch-ref", new RegExp(`${seeded.rows.b}$`));
      await expect(chip).not.toHaveText(/dispatch:\/\//);
      const run = checks.locator('[data-view-field="run"]');
      await expect(
        run.locator("code"),
        `the check's command is drawn as other than code at ${width} px`
      ).toHaveText(RUN);
      await expect(
        run.getByRole("button", { exact: true, name: "Copy the command" }),
        `the check's command has no control that copies it at ${width} px`
      ).toHaveCount(1);
    }
    const gap = statement(view, seeded.rows.c);
    await expect(
      gap.locator("[data-view-check]"),
      `a statement no check serves holds a check at ${width} px`
    ).toHaveCount(0);
    await expect(
      gap.locator("[data-view-no-check]"),
      `a statement no check serves does not say so at ${width} px`
    ).toHaveText("No check yet");
    await expect
      .poll(() => view.innerText(), {
        message: `the view draws a dispatch:// address as words at ${width} px`,
      })
      .not.toContain("dispatch://");
    expect(await drawnWrong(view), `the view is drawn wrong at ${width} px`).toEqual([]);
  }
});

// SLOW(>=2s): one issue's tree written through the API, then the one page loaded on its Dashboard.
test("t k on the one page lands the focus on the first check of the tree's Verification tab", async ({
  page,
}) => {
  const seeded = await seedTree();
  const view = verificationView(page);
  await page.setViewportSize(viewportAt(1440));
  await page.goto(`/issues/${seeded.key}?issue_page=new`);
  await expectOpenTab(page, "Dashboard");
  await expectPageLanded(page);
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await page.keyboard.press("t");
  await page.keyboard.press("k");
  await expectOpenTab(page, "Verification");
  await expect(view).toBeVisible();
  await expect
    .poll(() => focusInside(view.locator("[data-view-check]").first()), {
      message: "t k left the focus off the first check of the view",
    })
    .toBe(true);
});
