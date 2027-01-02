/** @stack real the timeline draws the agents outside Legion from the writes the server stored,
 *  and draws a new one when it writes while the page is open */

import AxeBuilder from "@axe-core/playwright";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { EMPTY_STATE_LINES } from "../web/src/features/issue-page/page-words";
import { OUTSIDE_WORDS } from "../web/src/features/issue-page/timeline/timeline-outside";
import { buildAgentLivePath } from "../web/src/features/refs/page-routes";
import { createComment, createIssue, createProject } from "./api";
import { gotoIssue } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];
const TIMELINE_ROW = '[role="treeitem"]';

interface Writer {
  readonly id: string;
  readonly title: string;
}

const PARSER: Writer = { id: "outside-parser", title: "Fix the parser" };
const GUIDE: Writer = { id: "outside-guide", title: "Write the guide" };
const LINKS: Writer = { id: "outside-links", title: "Check the links" };

function by(writer: Writer) {
  return {
    actor: { id: writer.id, kind: "session" as const, origin: { session_title: writer.title } },
    as: "agent" as const,
  };
}

async function writeAgo(key: string, writer: Writer, hours: number): Promise<void> {
  await createComment(key, { body: `A note from ${writer.title}.` }, by(writer));
  await sql(
    `UPDATE events SET created_at = now() - make_interval(secs => ${hours * 3600})
     WHERE issue_key = ${sqlLiteral(key)} AND actor->>'id' = ${sqlLiteral(writer.id)}
       AND created_at > now() - interval '1 minute'`
  );
}

// The parser's writes make two spans, the first from 6 to 5.5 hours ago; the guide's one write
// falls in it, so two agents wrote at once.
async function seedOutsideOnly(project: string): Promise<string> {
  await createProject({ key: project, name: "Timeline outside" });
  const issue = await createIssue({ project, title: "Fix the parser's errors" });
  await writeAgo(issue.key, PARSER, 6);
  await writeAgo(issue.key, GUIDE, 5.75);
  await writeAgo(issue.key, PARSER, 5.5);
  await writeAgo(issue.key, PARSER, 2);
  return issue.key;
}

async function readerOn(
  browser: Browser,
  size: { height: number; width: number }
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, "alice", { locale: "en-GB", timezoneId: "UTC" });
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  await page.setViewportSize(size);
  return { context, page };
}

function outsideRow(page: Page, writer: Writer) {
  return page.locator(`section[data-timeline] [data-timeline-task="+outside ${writer.id}"]`);
}

async function expectNoAxeViolations(page: Page, width: number): Promise<void> {
  const { passes, violations } = await new AxeBuilder({ page })
    .withTags(AXE_TAGS)
    .include("section[data-timeline]")
    .analyze();
  expect(passes.length, `axe checked nothing at ${width} px`).toBeGreaterThan(0);
  const found: string[] = [];
  for (const violation of violations) {
    for (const node of violation.nodes) {
      const target = node.target.join(" ");
      const excused =
        violation.id === "label-content-name-mismatch" &&
        (await page.evaluate(
          ([selector, row]) => document.querySelector(selector)?.matches(row) === true,
          [target, TIMELINE_ROW] as const
        ));
      if (!excused) found.push(`${width} ${violation.id} ${target}`);
    }
  }
  expect(found).toEqual([]);
}

async function attachPicture(page: Page, testInfo: TestInfo, name: string): Promise<void> {
  const body = await page.locator("section[data-timeline]").screenshot();
  await testInfo.attach(name, { body, contentType: "image/png" });
}

// SLOW(>=2s): seeds four writes of two agents, reads the timeline, opens a row and waits for a
// third agent's write to arrive live.
test("an issue that only agents outside Legion wrote on draws a row for each with its spans and details, the Agents strip, and a new writer without a reload", async ({
  browser,
}, testInfo) => {
  const key = await seedOutsideOnly("TLX");
  const { context, page } = await readerOn(browser, DESKTOP);
  try {
    await gotoIssue(page, presetPath(key, "plan"));
    const timeline = page.locator("section[data-timeline]");
    await expect(timeline).toBeVisible();
    await expect(page.locator("[data-plan-body]").getByText(EMPTY_STATE_LINES.plan)).toBeVisible();
    await expect(timeline.locator("[data-timeline-outside]")).toHaveCount(2);
    expect(
      await timeline
        .locator("[data-timeline-outside]")
        .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-timeline-task"))),
      "the agents stand in the order they first wrote"
    ).toEqual([`+outside ${PARSER.id}`, `+outside ${GUIDE.id}`]);

    const parser = outsideRow(page, PARSER);
    const name = parser.locator("[data-timeline-name] a");
    await expect(name).toHaveText(PARSER.title);
    await expect(name).toHaveAttribute(
      "href",
      buildAgentLivePath({ left: PARSER.id, right: null })
    );
    await expect(name).toHaveAttribute("tabindex", "-1");
    await expect(parser.locator("[data-timeline-run]")).toHaveCount(2);
    await expect(outsideRow(page, GUIDE).locator("[data-timeline-run]")).toHaveCount(1);
    await expect(parser.locator("[data-timeline-facts]")).toHaveText(OUTSIDE_WORDS.facts(3, 2));

    await expect(timeline.locator('[role="img"][aria-label^="Agents:"]')).toHaveAttribute(
      "aria-label",
      OUTSIDE_WORDS.strip(2, undefined, undefined, false)
    );
    await expect(timeline.locator("[data-timeline-key]")).toContainText(OUTSIDE_WORDS.key);

    await expect(parser).toHaveAttribute("aria-expanded", "false");
    await parser.focus();
    await page.keyboard.press("Enter");
    await expect(parser).toHaveAttribute("aria-expanded", "true");
    const details = parser.locator("[data-timeline-detail][data-timeline-open]");
    await expect(details).toContainText(OUTSIDE_WORDS.spans_all);
    await expect(details.locator("[data-timeline-spans] > li")).toHaveCount(2);

    await assertPageFits(page);
    await expectNoAxeViolations(page, DESKTOP.width);
    await attachPicture(page, testInfo, "outside-agents-1440.png");

    await createComment(key, { body: "A note from a third agent." }, by(LINKS));
    await expect(
      outsideRow(page, LINKS),
      "a write while the page is open draws its agent without a reload"
    ).toHaveCount(1, { timeout: 15_000 });
    await expect(timeline.locator("[data-timeline-outside]")).toHaveCount(3);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds four writes of two agents and reads the timeline at 390 px.
test("on a phone the outside agents' rows fit the page, their names stand above their bars, and the key names them behind its button @phone", async ({
  browser,
}, testInfo) => {
  const key = await seedOutsideOnly("TLY");
  const { context, page } = await readerOn(browser, PHONE);
  try {
    await gotoIssue(page, presetPath(key, "plan"));
    const timeline = page.locator("section[data-timeline]");
    await expect(timeline.locator("[data-timeline-outside]")).toHaveCount(2);
    const places = await timeline.locator("[data-timeline-outside]").evaluateAll((rows) =>
      rows.map((row) => {
        const name = row.querySelector("[data-node-words]")?.getBoundingClientRect();
        const track = row.querySelector("[data-plan-track]")?.getBoundingClientRect();
        return (name?.height ?? 0) > 0 && (name?.bottom ?? 0) <= (track?.top ?? 0) + 1;
      })
    );
    expect(places, "each name stands above its bar").toEqual([true, true]);
    await page.locator("[data-timeline-key-button]").click();
    await expect(page.locator("[data-timeline-key]").getByText(OUTSIDE_WORDS.key)).toBeVisible();
    await assertPageFits(page);
    await expectNoAxeViolations(page, PHONE.width);
    await attachPicture(page, testInfo, "outside-agents-390.png");
  } finally {
    await context.close();
  }
});
