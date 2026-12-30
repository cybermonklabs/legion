/** @stack real reads the issue page and today's issue page from records this file seeds through Dispatch */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { seedCollaboratorsFixture } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, outlineControl, outlineSheet } from "./issue-page";
import { openPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { searchable } from "./search";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

interface Look {
  readonly font?: number;
  readonly touch: boolean;
  readonly width: number;
}

const LOOKS: readonly Look[] = [
  { touch: false, width: 1440 },
  { touch: true, width: 1440 },
  { touch: false, width: 1280 },
  { touch: true, width: 1280 },
  { touch: true, width: 820 },
  { touch: false, width: 390 },
  { touch: true, width: 390 },
  { font: 32, touch: true, width: 280 },
];

const nameOf = ({ font, touch, width }: Look) =>
  `${width}-${touch ? "touch" : "mouse"}${font === undefined ? "" : `-${font}px`}`;

const PARTS = {
  answerFacts: "[data-node-row] dl",
  assignee: '[data-list-part="assignee"], [data-control="people-picker"]',
  because: "[data-spec-because]",
  briefCounts: "[data-brief-counts]",
  briefHead: '[data-testid="issue-three-things"] > h2',
  briefRow: "[data-brief-row]",
  briefSentence: '[data-testid="issue-three-things"] li',
  briefState: "[data-brief-state]",
  briefs: '[data-testid="issue-three-things"]',
  cell: "[data-spec-cell]",
  cellQuote: "[data-spec-quote]",
  cellSaid: "[data-spec-said]",
  cellSource: "[data-spec-source]",
  cellWhole: "[data-spec-whole]",
  chooser: '[data-testid="issue-presets"] button[data-control]',
  collaborator: "[data-collaborator]",
  command: "[data-node-command]",
  contentsEntry: "[data-contents-entry]",
  contentsHead: '[data-testid="issue-contents"] h2',
  decisionActions: "[data-entry-actions]",
  decisionChange: "[data-decision-change]",
  decisionFoot: "[data-decisions-foot]",
  decisionHeading: "[data-decisions-heading]",
  decisionInforms: "[data-decision-informs]",
  decisionLink: "[data-entry-link]",
  decisionRow: "[data-decisions-body] [data-node-row]",
  decisionWords: "[data-decisions-body] [data-node-words]",
  declined: "[data-ask-declined]",
  detailsChip: '[data-testid="issue-details-components"] span.rounded-full',
  detailsRow: '[data-testid^="issue-details-"]',
  filterRow: "[data-filter-row]",
  foot: ".sticky.bottom-0",
  h1: "h1",
  h2: "h2",
  h3: "h3",
  keys: "[data-filter-row] > div:last-child button",
  legend: "[data-spec-legend]",
  marginDecision: 'article[data-margin-item^="decision:"]',
  legendMark: "[data-spec-legend-mark]",
  matchChip: "main li span.rounded-full, [role=dialog] li span.rounded-full",
  parentLine: "[data-node-parent-line]",
  signal: "[data-filter-row] [data-preset-signal]",
  specHead: "[data-spec-head]",
  specHeadWord: "[data-spec-head] > span",
  statement: "[data-spec-statement]",
  statementChecks: "[data-spec-checks]",
  statementMark: "[data-spec-statement] > svg",
  statementTrail: "[data-spec-statement] [data-node-trail]",
  statementWords: "[data-spec-statement] [data-node-words]",
  tabName: "[data-filter-row] [data-preset-name]",
  threadChoices: "[data-thread-choices]",
  threadChoice: "[data-thread-choices] button",
  toggle: "[data-filter-row] button[aria-pressed]",
} as const;

async function read(page: Page): Promise<unknown> {
  return page.evaluate((parts) => {
    const round = (value: number) => Math.round(value * 100) / 100;
    const words = (it: Element) =>
      ((it as HTMLElement).innerText ?? "").replace(/\s+/g, " ").slice(0, 70);
    const shown = (it: Element) => it.getClientRects().length > 0 && it.checkVisibility();
    const drawn = Object.fromEntries(
      Object.entries(parts).map(([name, selector]) => [
        name,
        [...document.querySelectorAll<HTMLElement>(selector)]
          .filter(shown)
          .slice(0, 16)
          .map((it) => {
            const box = it.getBoundingClientRect();
            const css = getComputedStyle(it);
            return {
              box: [
                round(box.x),
                round(box.y + window.scrollY),
                round(box.width),
                round(box.height),
              ],
              color: css.color,
              cut:
                it.scrollWidth > it.clientWidth + 1 &&
                css.overflowX !== "visible" &&
                css.display !== "inline",
              font: `${css.fontSize}/${css.lineHeight} ${css.fontWeight}`,
              gap: css.gap,
              pad: css.padding,
              radius: css.borderRadius,
              text: words(it),
              transform: css.textTransform,
              z: css.zIndex,
            };
          }),
      ])
    );
    const cut = [...document.querySelectorAll<HTMLElement>("main *, [role=dialog] *")]
      .filter(shown)
      .filter((it) => {
        const css = getComputedStyle(it);
        return (
          css.display !== "inline" &&
          !it.classList.contains("sr-only") &&
          css.overflowX !== "visible" &&
          it.clientWidth > 1 &&
          it.scrollWidth > it.clientWidth + 1
        );
      })
      .map((it) => `${it.tagName} ${words(it)}`);
    const presses = [
      ...document.querySelectorAll<HTMLElement>("main button, main a[href], main label[for]"),
    ]
      .filter(shown)
      .map((it) => {
        const at = it.getBoundingClientRect();
        const before = getComputedStyle(it, "::before");
        const target = before.position === "absolute" && before.content !== "none";
        const width = Math.max(at.width, target ? Number.parseFloat(before.width) || 0 : 0);
        const height = Math.max(at.height, target ? Number.parseFloat(before.height) || 0 : 0);
        const x = at.left + at.width / 2;
        const y = at.top + at.height / 2;
        return {
          area: [x - width / 2, y - height / 2, x + width / 2, y + height / 2],
          it,
          inline: getComputedStyle(it).display === "inline",
          name: `${it.tagName} ${it.getAttribute("aria-label") ?? words(it)}`,
          size: [round(width), round(height)],
        };
      });
    const overlaps: string[] = [];
    for (let i = 0; i < presses.length; i += 1) {
      for (let j = i + 1; j < presses.length; j += 1) {
        const one = presses[i];
        const two = presses[j];
        if (one === undefined || two === undefined || one.inline || two.inline) continue;
        if (one.it.contains(two.it) || two.it.contains(one.it)) continue;
        const across =
          Math.min(one.area[2] ?? 0, two.area[2] ?? 0) - Math.max(one.area[0] ?? 0, two.area[0] ?? 0);
        const down =
          Math.min(one.area[3] ?? 0, two.area[3] ?? 0) - Math.max(one.area[1] ?? 0, two.area[1] ?? 0);
        if (across > 0.5 && down > 0.5)
          overlaps.push(`${one.name} | ${two.name} | ${round(across)}x${round(down)}`);
      }
    }
    return {
      ...drawn,
      zCut: cut,
      zOverlaps: overlaps,
      zPresses: presses.filter((one) => !one.inline).map((one) => `${one.name} ${one.size.join("x")}`),
      zWide: [document.documentElement.scrollWidth, window.innerWidth],
    };
  }, PARTS);
}

const OUT = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? process.env.LW_OUT ?? "/tmp", "scale");

async function over(
  browser: Browser,
  file: string,
  newPage: boolean,
  body: (
    page: Page,
    look: Look,
    keep: (place: string) => Promise<void>,
    step: (name: string, run: () => Promise<void>) => Promise<void>
  ) => Promise<void>
): Promise<void> {
  mkdirSync(OUT, { recursive: true });
  const all: Record<string, unknown> = {};
  const failures: string[] = [];
  for (const look of LOOKS) {
    const context = await asUser(browser, "alice", {
      hasTouch: look.touch,
      isMobile: look.touch && look.width < 768,
      viewport: { height: look.width < 768 ? 844 : 900, width: look.width },
    });
    try {
      if (newPage) await withIssuePage(context, "alice");
      const page = await context.newPage();
      if (look.font !== undefined) {
        const cdp = await context.newCDPSession(page);
        await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 26, standard: look.font } });
      }
      const keep = async (place: string) => {
        await page.waitForTimeout(400);
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
          await page.waitForTimeout(120);
          all[`${place} ${nameOf(look)} ${scheme}`] = await read(page);
          await page.screenshot({
            path: join(OUT, `${file}-${place}-${nameOf(look)}-${scheme}.png`),
          });
        }
        await page.emulateMedia({ colorScheme: "light" });
        await page.waitForTimeout(600);
        writeFileSync(join(OUT, `${file}.json`), JSON.stringify(all, null, 1));
      };
      const step = async (name: string, run: () => Promise<void>) => {
        try {
          await run();
        } catch (error) {
          failures.push(`${name} ${nameOf(look)}: ${String(error).slice(0, 500)}`);
          await page
            .screenshot({ path: join(OUT, `failed-${file}-${name}-${nameOf(look)}.png`) })
            .catch(() => undefined);
        }
      };
      await body(page, look, keep, step);
    } finally {
      await context.close();
    }
  }
  writeFileSync(join(OUT, `${file}-failures.txt`), failures.join("\n"));
  expect(failures.join("\n"), "PLACES").toBe("");
}

async function toTheEnd(page: Page): Promise<void> {
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await page.evaluate(() => {
    for (const box of document.querySelectorAll<HTMLElement>("main *")) {
      if (box.scrollHeight > box.clientHeight + 40 && getComputedStyle(box).overflowY === "auto")
        box.scrollTop = box.scrollHeight;
    }
  });
}

test("issue scale: the new page's views", async ({ browser }) => {
  test.setTimeout(1_500_000);
  const seeded = await seedWholeIssue();
  await over(browser, "new", true, async (page, look, keep, step) => {
    await step("conversation", async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(page.locator("[data-node-row]").first()).toBeVisible();
      await keep("conversation");
      if (look.width < 1280) {
        await outlineControl(page).evaluate((it: HTMLElement) => it.click());
        await expect(outlineSheet(page)).toBeVisible();
        await expect(outlineSheet(page).locator("[data-brief-row]")).toHaveCount(2);
        await keep("outline");
      }
    });
    await step("spec", async () => {
      await openPreset(page, seeded.key, "spec");
      await expect(page.locator("[data-spec-statement]").first()).toBeVisible();
      await expect(page.locator("[data-spec-said]").first()).toBeVisible();
      await keep("spec");
      if (look.width >= 1280) {
        const covered = await page.evaluate(() => {
          window.scrollTo(0, 500);
          const head = document.querySelector("[data-spec-head]");
          if (head === null) return "no head";
          const box = head.getBoundingClientRect();
          const at = document.elementFromPoint(box.left + 400, box.top + box.height / 2);
          return at !== null && head.contains(at) ? "head on top" : `covered by ${at?.outerHTML.slice(0, 200)}`;
        });
        expect(covered, "the sticky head").toBe("head on top");
        await page.screenshot({ path: join(OUT, `spec-scrolled-${nameOf(look)}.png`) });
      }
      await toTheEnd(page);
      await page.screenshot({ path: join(OUT, `end-spec-120-${nameOf(look)}.png`) });
      await page.addStyleTag({ content: "[data-spec-body]{margin-bottom:32px !important}" });
      await toTheEnd(page);
      await page.screenshot({ path: join(OUT, `end-spec-32-${nameOf(look)}.png`) });
    });
    await step("decisions", async () => {
      await openPreset(page, seeded.key, "decisions");
      await expect(page.locator("[data-decisions-body] [data-node-row]").first()).toBeVisible();
      await keep("decisions");
      const foot = page.locator("[data-decisions-foot] button");
      if ((await foot.count()) > 0) {
        await foot.evaluate((it: HTMLElement) => it.click());
        await expect(foot).toHaveAttribute("aria-expanded", "true");
        await keep("decisions-open");
      }
      await toTheEnd(page);
      await page.screenshot({ path: join(OUT, `end-decisions-120-${nameOf(look)}.png`) });
      await page.addStyleTag({ content: "[data-decisions-body]{margin-bottom:32px !important}" });
      await toTheEnd(page);
      await page.screenshot({ path: join(OUT, `end-decisions-32-${nameOf(look)}.png`) });
    });
    await step("plan", async () => {
      await openPreset(page, seeded.key, "plan");
      await expect(page.locator("[data-node-row]").first()).toBeVisible();
      await keep("plan");
    });
    await step("verification", async () => {
      await openPreset(page, seeded.key, "verification");
      await expect(page.locator("[data-node-row]").first()).toBeVisible();
      await keep("verification");
    });
    await step("threads", async () => {
      await openPreset(page, seeded.key, "threads");
      await expect(page.locator("[data-thread-choices]")).toBeVisible();
      await keep("threads");
    });
    if (look.width >= 1280) {
      await step("focus", async () => {
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expect(page.locator("[data-brief-row]")).toHaveCount(2);
        await page.keyboard.press("Shift");
        await page.locator('[data-filter-row] button[aria-pressed="true"]').focus();
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme });
          await page.waitForTimeout(150);
          await page
            .locator("[data-filter-row]")
            .screenshot({ path: join(OUT, `focus-tab-${nameOf(look)}-${scheme}.png`) });
        }
        await page.locator('[data-brief-row="verification"]').focus();
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme });
          await page.waitForTimeout(150);
          await page
            .getByTestId("issue-three-things")
            .screenshot({ path: join(OUT, `focus-brief-${nameOf(look)}-${scheme}.png`) });
        }
        await page.emulateMedia({ colorScheme: "light" });
      });
    }
  });
});

test("issue scale: today's page", async ({ browser }) => {
  test.setTimeout(1_500_000);
  const { issueKey } = await seedCollaboratorsFixture();
  const whole = await seedWholeIssue();
  const first = await createComment(whole.key, { body: "The first of two twins." });
  const short = first.id.slice(0, 8);
  const twin = `${short}-1111-4111-8111-111111111111`;
  await sql(
    `create temporary table twin_comment as select * from comments where id = '${first.id}'`,
    `update twin_comment set id = '${twin}', body = 'The second of two twins.', created_at = now()`,
    "insert into comments select * from twin_comment",
    "drop table twin_comment"
  );
  await createProject({ key: "SCALE", name: "Scale" });
  const title = "Astrolabe drift spoils the mooring calibration";
  const related = await createIssue({ project: "SCALE", title });
  await searchable(title, "issue", related.key);
  await over(browser, "today", false, async (page, look, keep, step) => {
    await step("header", async () => {
      await page.goto(`/issues/${whole.key}/conversation`);
      const details = page.getByTestId("issue-header").getByRole("button", { name: "Details" });
      await expect(details).toBeVisible();
      if ((await details.getAttribute("aria-expanded")) !== "true") await details.click();
      await expect(page.getByTestId("issue-details")).toBeVisible();
      await keep("header");
    });
    await step("decisions", async () => {
      await page.goto(`/issues/${whole.key}/decisions`);
      await expect(page.locator("main h2").first()).toBeVisible();
      await keep("decisions");
    });
    if (look.width >= 1280) {
      await step("margin", async () => {
        await page.goto(`/issues/${whole.key}/spec`);
        await expect(page.locator('article[data-margin-item^="decision:"]').first()).toBeVisible();
        await keep("margin");
      });
    }
    await step("collaborators", async () => {
      await page.goto(`/issues/${issueKey}/collaborators`);
      await expect(page.locator("[data-collaborator]").first()).toBeVisible();
      await keep("collaborators");
    });
    await step("matches", async () => {
      await page.goto(`/issues/${whole.key}/comments/${short}`);
      await expect(page.getByRole("heading", { name: "Several items match that link" })).toBeVisible();
      await keep("matches");
    });
    await step("related", async () => {
      await page.goto("/projects/SCALE");
      await page.locator("body").focus();
      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      await dialog.getByRole("textbox", { name: "Title" }).fill(title);
      await expect(
        dialog.getByRole("region", { name: "Related items" }).getByRole("listitem").first()
      ).toBeVisible();
      await keep("related");
    });
  });
});
