/** @stack real
 *  the rows write `pull_request_heads` rows into the database and read the issue the server
 *  builds from them */

import { PULL_REQUEST_STATE_WORDS } from "../web/src/features/issue-page/page-words";
import { getIssue, patchIssue, requestApproval } from "./api";
import { gotoIssue, phase } from "./issue-page";
import { DESKTOP, focusThePage } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import {
  editTitleButton,
  expectHeaderDrawn,
  headerReading,
  IPHONE_13,
  issueHeader,
  lineOrder,
  MEASURED_TITLE,
  propertiesLine,
  seedHeader,
  stickyReading,
  viewportAt,
} from "./issue-page-p";
import { expectPageLanded } from "./one-issue-page-landed";
import { TOUCH_PRESS } from "./press-areas";
import { sql } from "./psql";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { settledValue } from "./settled";
import { test as dispatchTest, expect, type Page } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertWhole } from "./unclipped";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

test.use({ conversation: "rule" });

interface HeaderSize {
  readonly height: number;
  readonly lines: readonly string[];
  readonly stateRow: number;
}

function headerLimit(
  width: number,
  longTitle: boolean,
  stateRow: number
): { readonly height: number; readonly lines: number } | undefined {
  if (width === 1440) return { height: 130, lines: 3 };
  if (width !== 390) return undefined;
  const touch = test.info().project.name === "iphone";
  return longTitle
    ? { height: (touch ? 320 : 290) + stateRow, lines: 10 }
    : { height: (touch ? 188 : 180) + stateRow, lines: 7 };
}

async function readHeader(page: Page, width: number, where: string): Promise<HeaderSize> {
  await expect(page.getByTestId("issue-tabs"), `the page draws no tabs ${where}`).toBeVisible();
  await page.evaluate(() => window.scrollTo(0, 0));
  const reading = await headerReading(page);
  if (reading === null) throw new Error(`the page draws no header or no tabs ${where}`);
  const description = `${where} at ${width} px: ${reading.lines.length} lines, ${reading.height.toFixed(1)} px`;
  console.log(`header ${description}: ${JSON.stringify(reading.lines)}`);
  test.info().annotations.push({ description, type: "header" });
  if (width === IPHONE_13.width) {
    await assertWhole(issueHeader(page).getByRole("heading", { level: 1 }));
  }
  if (width > 760) return { ...reading, stateRow: 0 };
  const stateRow = issueHeader(page).getByTestId("issue-head-state");
  await expect(stateRow, `the head draws no state row above the title ${where}`).toBeVisible();
  const box = await stateRow.boundingBox();
  if (box === null) throw new Error(`the state row has no box ${where}`);
  return { ...reading, stateRow: box.height };
}

function expectHeaderWithinItsLimit(
  reading: HeaderSize,
  width: number,
  where: string,
  longTitle: boolean
): void {
  const limit = headerLimit(width, longTitle, reading.stateRow);
  if (limit === undefined) throw new Error(`no limit on the header at ${width} px`);
  const drawnAs = `${reading.lines.length} lines, ${reading.height.toFixed(1)} px`;
  expect
    .soft(
      reading.lines.length,
      `the header takes ${drawnAs} ${where} at ${width} px: ${JSON.stringify(reading.lines)}`
    )
    .toBeLessThanOrEqual(limit.lines);
  expect
    .soft(reading.height, `the header takes ${drawnAs} ${where} at ${width} px`)
    .toBeLessThanOrEqual(limit.height);
}

const LINK_FACE = 24;

const EMPTY_LINE_PADDING = 8;

function linkLine(width: number): { readonly height: number; readonly lines: number } {
  if (width > 760) return { height: 0, lines: 0 };
  const touch = test.info().project.name === "iphone";
  return { height: touch ? TOUCH_PRESS.height - EMPTY_LINE_PADDING : LINK_FACE, lines: 1 };
}

function expectLinkAddsNothing(
  reading: HeaderSize,
  without: HeaderSize,
  width: number,
  where: string
): void {
  const lines = reading.lines.length - without.lines.length;
  const height = reading.height - without.height;
  const ownLine = linkLine(width);
  expect
    .soft(lines, `the link adds ${lines} lines to the header ${where} at ${width} px`)
    .toBeLessThanOrEqual(ownLine.lines);
  expect
    .soft(
      height,
      `the link adds ${height.toFixed(1)} px to the header ${where} at ${width} px, past its own line of ${ownLine.height} px`
    )
    .toBeLessThanOrEqual(ownLine.height);
}

// SLOW(>=2s): 14.1 s on chromium and 8.2 s on iphone (one worker, the pod): a project and
test("the header links the issue's pull request @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    const widths = desktopProject ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width];
    const openUrl = `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/101`;
    const mergedUrl = `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/102`;
    const link = () => propertiesLine(page).getByRole("link");
    const traffic = watchApiRequests(page);
    const loadAt = async (width: number) => {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}`);
      await expectQueriesSettled(page, traffic, () => expectHeaderDrawn(page));
    };
    const lineParts = () =>
      lineOrder(page, [
        { name: "priority", selector: '[data-list-part="priority"]' },
        { name: "pull request", selector: '[data-testid="issue-pull-request"]' },
        { name: "count", selector: '[data-testid="issue-whose-turn"]' },
      ]);
    const expectOpenLinked = async (
      where: string,
      judge: (reading: HeaderSize, width: number) => void
    ) => {
      for (const width of widths) {
        await loadAt(width);
        await expect(link(), "the header draws no pull request link").toHaveCount(1);
        await expect(link(), "the header's link names another pull request").toHaveAttribute(
          "href",
          openUrl
        );
        await expect(link(), "the header's link says no number or no state").toHaveText(
          `#101 ${PULL_REQUEST_STATE_WORDS.open}`
        );
        const stateAbove = width <= 760;
        expect(
          await lineParts(),
          stateAbove
            ? "the link is not the only part of the properties row"
            : "the link is not between the priority and the count"
        ).toEqual(stateAbove ? ["pull request"] : ["priority", "pull request", "count"]);
        if (stateAbove) {
          await expect(
            issueHeader(page).getByTestId("issue-head-state").getByTestId("issue-whose-turn"),
            "the count is not in the state row above the title"
          ).toHaveCount(1);
        }
        judge(await readHeader(page, width, where), width);
      }
    };
    const expectLinkAddsNothingOn = async (where: string) => {
      const without = new Map<number, HeaderSize>();
      for (const width of widths) {
        await loadAt(width);
        await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
        await expect(link(), "an issue with no pull request draws a link").toHaveCount(0);
        const reading = await readHeader(page, width, `${where}, no pull request`);
        without.set(width, reading);
        expectHeaderWithinItsLimit(reading, width, `${where}, no pull request`, true);
      }
      await writePullRequestHead({
        event: "2026-11-10T10:00:00Z",
        issue: seeded.key,
        number: 101,
        state: "open",
        url: openUrl,
      });
      await expectOpenLinked(`${where}, and a pull request`, (reading, width) => {
        const bare = without.get(width);
        if (bare === undefined)
          throw new Error(`no reading of the header without the link at ${width} px`);
        expectHeaderWithinItsLimit(reading, width, `${where}, and a pull request`, true);
        expectLinkAddsNothing(reading, bare, width, where);
      });
      await sql(`DELETE FROM pull_request_heads WHERE issue_key = '${seeded.key}'`);
    };

    expect(
      Object.hasOwn(await getIssue(seeded.key), "pull_request"),
      "an issue with no pull request carries a pull_request"
    ).toBe(false);
    const without = new Map<number, HeaderSize>();
    for (const width of widths) {
      await loadAt(width);
      await expect(link(), "an issue with no pull request draws a link").toHaveCount(0);
      const reading = await readHeader(page, width, "on the seeded issue, no pull request");
      without.set(width, reading);
      expectHeaderWithinItsLimit(reading, width, "on the seeded issue, no pull request", false);
    }

    await writePullRequestHead({
      event: "2026-11-10T10:00:00Z",
      issue: seeded.key,
      number: 101,
      state: "open",
      url: openUrl,
    });
    await writePullRequestHead({
      event: "2026-11-12T10:00:00Z",
      issue: seeded.key,
      number: 102,
      state: "merged",
      url: mergedUrl,
    });
    expect(
      (await getIssue(seeded.key)).pull_request,
      "the issue names another pull request"
    ).toEqual({ number: 101, repo: PULL_REQUEST_REPOSITORY, state: "open", url: openUrl });
    const seededIssue = "on the seeded issue";
    await expectOpenLinked(seededIssue, (reading, width) => {
      const bare = without.get(width);
      if (bare === undefined)
        throw new Error(`no reading of the header without the link at ${width} px`);
      expectHeaderWithinItsLimit(reading, width, seededIssue, false);
      expectLinkAddsNothing(reading, bare, width, seededIssue);
    });

    await sql(`DELETE FROM pull_request_heads WHERE issue_key = '${seeded.key}'`);
    expect(
      Object.hasOwn(await getIssue(seeded.key), "pull_request"),
      "the issue still carries a pull_request"
    ).toBe(false);

    await patchIssue(seeded.key, { title: MEASURED_TITLE });
    await expectLinkAddsNothingOn("with the longest title, no request");
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    await expectLinkAddsNothingOn("with the longest title and a request");
  });
});

interface TitleEdge {
  readonly gap: number;
  readonly names: readonly string[];
  readonly lost: readonly string[];
  readonly taken: readonly string[];
  readonly low: readonly string[];
  readonly narrow: readonly string[];
}

function titleEdgeByTouch(page: Page): Promise<TitleEdge> {
  return editTitleButton(page).evaluate((title) => {
    const top = title.getBoundingClientRect().top;
    const above = [...document.querySelectorAll("[data-issue-header] button")]
      .map((button) => {
        const box = button.getBoundingClientRect();
        const area = getComputedStyle(button, "::before");
        const reach = area.position === "absolute" ? Number.parseFloat(area.height) : box.height;
        return {
          bottom: box.bottom,
          button,
          foot: Math.min(top, box.top + (box.height + reach) / 2),
          middle: box.top + box.height / 2,
          name: button.getAttribute("aria-label") ?? button.textContent ?? "",
          x: box.left + box.width / 2,
        };
      })
      .filter(({ bottom }) => bottom > 0 && bottom <= top + 1);
    const at = (x: number, y: number) => document.elementFromPoint(x, y);
    const half = 21;
    return {
      gap: top - Math.max(...above.map(({ bottom }) => bottom)),
      lost: above
        .filter(({ button, foot, x }) => !button.contains(at(x, foot - 1)))
        .map(({ name }) => name),
      low: above
        .filter(({ button, middle, x }) =>
          [-half, half].some((reach) => !button.contains(at(x, middle + reach)))
        )
        .map(({ name }) => name),
      names: above.map(({ name }) => name),
      narrow: above
        .filter(({ button, middle, x }) =>
          [-half, half].some((reach) => !button.contains(at(x + reach, middle)))
        )
        .map(({ name }) => name),
      taken: above.filter(({ x }) => at(x, top + 1) !== title).map(({ name }) => name),
    };
  });
}

const NARROW_PHONE = 360;

// SLOW(>=2s): the header's seed, then eight loads of the issue: four widths, two titles.
test("by touch the title's top edge opens the title and each button above it works down to that edge @phone", async ({
  browser,
}) => {
  test.skip(test.info().project.name !== "iphone", "the phone profile has the touch screen");
  test.setTimeout(180_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const readAt = async (width: number, title: string, words: readonly string[]) => {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}`);
      await expectHeaderDrawn(page);
      const where = `${title} at ${width} px`;
      for (const drawn of words) await expect(issueHeader(page), where).toContainText(drawn);
      const edge = await settledValue(`the title's top edge, ${where}`, () =>
        titleEdgeByTouch(page)
      );
      expect(edge.names, `the buttons above the title, ${where}`).toEqual([
        "Open navigation",
        ...(width > 760 ? [expect.stringMatching(/^Copy /)] : []),
        "Pin issue",
        "Close issue",
        "Details",
        "Issue actions",
        ...(width <= 760
          ? [
              expect.stringMatching(/^Status /),
              "P1",
              expect.stringMatching(/^Waiting on you · \d+$/),
            ]
          : []),
      ]);
      expect.soft(edge.taken, `above the title a button takes its press, ${where}`).toEqual([]);
      expect.soft(edge.lost, `a button's lowest pixel misses it, ${where}`).toEqual([]);
      expect.soft(edge.narrow, `a button's press area is under 44 px wide, ${where}`).toEqual([]);
      expect.soft(edge.low, `a button's press area is under 44 px high, ${where}`).toEqual([]);
      expect
        .soft(edge.gap, `the room over the title, ${where}`)
        .toBeCloseTo(width > 760 ? 12 : 7, 0);
    };
    for (const width of [NARROW_PHONE, IPHONE_13.width, 760, 761]) {
      await readAt(width, "a short title", []);
    }
    await patchIssue(seeded.key, { title: MEASURED_TITLE });
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    for (const width of [NARROW_PHONE, IPHONE_13.width, 760, 761]) {
      await readAt(width, "a long title", [MEASURED_TITLE]);
    }
  });
});

function titleBlockEdge(shadow: string, lineColour: string): string[] {
  if (shadow === "none") return [];
  return shadow
    .split(/,(?![^(]*\))/)
    .map((layer) => layer.trim())
    .filter((layer) => !layer.startsWith("rgba(0, 0, 0, 0) "))
    .map((layer) => {
      if (layer === `${lineColour} 0px 1px 0px 0px`) return "the lower line";
      return layer.endsWith(" 0px 6px 14px 0px") ? "the soft shadow" : layer;
    });
}

// SLOW(>=2s): the header's seed, then a load of the issue into a short
test("the title block draws its lower line from the first pixel scrolled", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      const stays = width > 760;
      await page.setViewportSize({ height: 420, width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expectPageLanded(page);
      await focusThePage(page);
      await page.evaluate(() => {
        const issue = document.querySelector("[data-issue-page]");
        if (issue instanceof HTMLElement) issue.style.minHeight = "2000px";
        window.scrollTo(0, 0);
      });
      const lineColour = await page.evaluate(() => {
        const root = getComputedStyle(document.documentElement);
        if (root.getPropertyValue("--color-page-line").trim() === "") {
          throw new Error("the page defines no --color-page-line");
        }
        const probe = document.createElement("span");
        probe.style.color = "var(--color-page-line)";
        document.body.append(probe);
        const colour = getComputedStyle(probe).color;
        probe.remove();
        return colour;
      });
      for (const y of [0, 1, 20, 40, 320]) {
        await page.evaluate((top) => window.scrollTo(0, top), y);
        await expect
          .poll(async () => (await stickyReading(page))?.scrolled, {
            message: `the page did not scroll to ${y} px at ${width} px`,
          })
          .toBe(y);
        const reading = await settledValue(`the band at ${y} px scrolled at ${width} px`, () =>
          stickyReading(page)
        );
        if (reading === null) throw new Error(`the page draws no header at ${width} px`);
        expect(reading.scrolled, `the page left ${y} px scrolled at ${width} px`).toBe(y);
        if (!stays) {
          expect
            .soft(
              reading.shadow,
              `the title block draws an edge at ${y} px scrolled at ${width} px, where the header scrolls away`
            )
            .toBe("none");
          if (y === 320) {
            expect(
              reading.block.bottom,
              `the header stayed on screen at ${width} px`
            ).toBeLessThanOrEqual(0);
          }
          continue;
        }
        if (y === 0) {
          expect
            .soft(reading.shadow, "the title block draws an edge at the page's top")
            .toBe("none");
          continue;
        }
        const drawn = titleBlockEdge(reading.shadow, lineColour);
        const under = drawn.filter((layer) => layer !== "the lower line");
        expect
          .soft(drawn, `the title block draws no lower line at ${y} px scrolled`)
          .toContain("the lower line");
        if (y <= 40) {
          expect
            .soft(under, `the title block draws more than its lower line at ${y} px scrolled`)
            .toEqual([]);
        } else {
          expect
            .soft(under, `the title block draws no soft shadow at ${y} px scrolled`)
            .toEqual(["the soft shadow"]);
          expect(
            Math.abs(reading.block.top),
            `the title block left the top of the screen at ${y} px scrolled`
          ).toBeLessThanOrEqual(1);
        }
      }
    }
  });
});
