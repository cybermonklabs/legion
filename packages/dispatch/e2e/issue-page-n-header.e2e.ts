/** @stack real
 *  the rows write `pull_request_heads` rows into the database and read the issue the server
 *  builds from them, and time the header on a copy the server's block index has taken in */

import { assigneeControlName } from "../web/src/features/issue/AssigneeControl";
import { PULL_REQUEST_STATE_WORDS } from "../web/src/features/issue-page/page-words";
import { getIssue, getMyState, patchIssue, requestApproval } from "./api";
import { setDefaultFont } from "./default-font";
import { filterRow, gotoIssue, phase } from "./issue-page";
import { DESKTOP, expectOpeningLanded, focusThePage } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import {
  editTitleButton,
  expectHeaderDrawn,
  TWENTY_LABELS as HEADER_LABELS,
  headerReading,
  IPHONE_13,
  issueHeader,
  labelsAgainstTheCount,
  lineOrder,
  MEASURED_TITLE,
  propertiesLine,
  seedHeader,
  stickyReading,
  viewportAt,
} from "./issue-page-p";
import { sql } from "./psql";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { seedLargestScaleCopy } from "./scale-seed";
import { settledValue } from "./settled";
import { type Browser, type BrowserContext, test as dispatchTest, expect, type Page } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertWhole } from "./unclipped";
import { asUser } from "./users";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

async function asReader(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await asUser(browser, login);
  await withIssuePage(context, login);
  return context;
}

interface HeaderSize {
  readonly height: number;
  readonly lines: readonly string[];
  readonly stateRow: number;
}

function headerLimit(
  width: number,
  longTitle: boolean,
  stateRow: number,
  requested: boolean
): { readonly height: number; readonly lines: number } | undefined {
  if (width === 1440) return { height: 130, lines: 3 };
  if (width !== 390) return undefined;
  const touch = test.info().project.name === "iphone";
  return longTitle
    ? { height: (touch ? 320 : requested ? 302 : 290) + stateRow, lines: 10 }
    : { height: (touch ? 188 : 180) + stateRow, lines: 7 };
}

const HEADER_LABELS_MEASURE = "issue-header-labels";

// SLOW(>=2s): the scale copy written as its load reads it - 69 documents, 39 files and
test("the header fits its labels within 50 ms of a load @phone", async ({ browser }) => {
  test.setTimeout(60_000);
  const viewport = test.info().project.name === "iphone" ? IPHONE_13 : DESKTOP;
  const { copy, reader } = await seedLargestScaleCopy();
  await patchIssue(copy.key, { labels: [...HEADER_LABELS] });
  const where = `the cold load of ${copy.key}, the copy of ${copy.census} with ${HEADER_LABELS.length} labels, at ${viewport.width} px`;
  expect(
    (await getMyState(reader))[copy.key]?.last_read_seq ?? 0,
    `${reader} has read ${copy.key} before ${where}, so it is no load of a person who never read it`
  ).toBe(0);
  const context = await asReader(browser, reader);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    const cpu = await context.newCDPSession(page);
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 4 });
    let measures: { duration: number; detail: unknown }[];
    try {
      const traffic = watchApiRequests(page);
      await gotoIssue(page, `/issues/${copy.key}/conversation`);
      await expectQueriesSettled(page, traffic, () => expectHeaderDrawn(page));
      await page.waitForTimeout(1_000);
      measures = await page.evaluate(
        (name) =>
          performance.getEntriesByName(name, "measure").map((entry) => ({
            duration: entry.duration,
            detail: (entry as PerformanceMeasure).detail,
          })),
        HEADER_LABELS_MEASURE
      );
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
    const readings = measures.filter(({ detail }) => detail !== "check").length;
    const sum = measures.reduce((total, { duration }) => total + duration, 0);
    const each = measures.map(({ duration }) => duration.toFixed(1)).join(", ");
    const counts = `${measures.length} measures (${readings} readings)`;
    const said = `SCALE header labels ${copy.census} ${viewport.width} px, CPU slowed 4×: ${counts}, ${sum.toFixed(1)} ms (${each})`;
    console.log(said);
    test.info().annotations.push({ description: said, type: "header-labels" });
    expect(
      measures.length,
      `${where} took no ${HEADER_LABELS_MEASURE} measure, so the header read none of its labels`
    ).toBeGreaterThan(0);
    expect(
      sum,
      `the header's label reading took ${sum.toFixed(1)} ms of ${where}, more than 50 ms, in ${counts}: ${each} ms`
    ).toBeLessThanOrEqual(50);

    const drawn = await settledValue(`the header's labels after ${where}`, async () => ({
      ...(await labelsAgainstTheCount(page)),
      held: await propertiesLine(page).evaluate(
        (properties) =>
          properties.querySelectorAll('[data-testid="issue-header-labels"] > [data-header-label]')
            .length
      ),
    }));
    expect(drawn.cut, `${where}: the labels' box cuts a chip the line holds`).toEqual([]);
    expect(
      drawn.held,
      `${where}: the line holds ${drawn.held} chips and draws ${drawn.whole} of them whole on its first line`
    ).toBe(drawn.whole);
    expect(
      drawn.whole + drawn.left,
      `${where}: ${drawn.whole} chips drawn whole and a count of ${drawn.left}, of ${HEADER_LABELS.length} labels`
    ).toBe(HEADER_LABELS.length);
  } finally {
    await context.close();
  }
});

const NARROWED_ONCE_DRAWN =
  '[data-testid="issue-state-actions"] [data-testid="issue-header-labels"]:not(.invisible):has(> [data-header-label]:nth-child(13)) { max-width: calc(100% - 120px) !important; }';

interface LabelLine {
  chips: number;
  hidden: boolean;
  maxWidth: string;
}

declare global {
  interface Window {
    __labelLines?: LabelLine[];
  }
}

function recordLabelLines(): void {
  document.addEventListener("DOMContentLoaded", () => {
    const lines: LabelLine[] = [];
    window.__labelLines = lines;
    new MutationObserver(() => {
      const box = document.querySelector('[data-testid="issue-header-labels"]');
      if (box === null) return;
      const line = {
        chips: box.querySelectorAll(":scope > [data-header-label]").length,
        hidden: box.classList.contains("invisible"),
        maxWidth: getComputedStyle(box).maxWidth,
      };
      if (JSON.stringify(lines.at(-1)) !== JSON.stringify(line)) lines.push(line);
    }).observe(document.documentElement, { attributes: true, childList: true, subtree: true });
  });
}

// SLOW(>=2s): the header's seed with 20 labels written, then one load of the issue.
test("a box the fit moves on to the count's line draws no chip it hides when it narrows in the reading's frame", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS] });
    await page.context().addInitScript((css) => {
      document.addEventListener("DOMContentLoaded", () => {
        const style = document.createElement("style");
        style.textContent = css;
        document.documentElement.append(style);
      });
    }, NARROWED_ONCE_DRAWN);
    await page.context().addInitScript(recordLabelLines);
    await page.setViewportSize(viewportAt(949));
    const traffic = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}`);
    await expectQueriesSettled(page, traffic, () => expectHeaderDrawn(page));
    const countReadings = () =>
      page.evaluate(
        (name) =>
          performance
            .getEntriesByName(name, "measure")
            .filter((entry) => (entry as PerformanceMeasure).detail !== "check").length,
        HEADER_LABELS_MEASURE
      );
    let readings = -1;
    await expect
      .poll(
        async () => {
          const drawn = await page.evaluate(
            () =>
              document.fonts.status === "loaded" &&
              document.querySelector('[data-testid="issue-header-labels"]:not(.invisible)') !== null
          );
          const now = await countReadings();
          const agreed = drawn && now === readings;
          readings = now;
          return agreed;
        },
        { message: "the labels' readings did not hold still with the box drawn and its face in" }
      )
      .toBe(true);
    const samples = await page.evaluate(() => {
      const line: {
        chips: string[];
        count: string | null;
        place: "beside" | "under" | null;
        width: number;
      }[] = [];
      const { promise, resolve, reject } = Promise.withResolvers<typeof line>();
      let start: number | undefined;
      const sample = (now: number) => {
        const box = document.querySelector('[data-testid="issue-header-labels"]');
        if (box === null) {
          reject(new Error("the labels' box disappeared while sampling the line"));
          return;
        }
        const count = document.querySelector('[data-testid="issue-labels-left"]');
        const rect = box.getBoundingClientRect();
        const countRect = count?.getBoundingClientRect();
        line.push({
          chips: Array.from(
            box.querySelectorAll("[data-header-label]"),
            (chip) => chip.textContent ?? ""
          ),
          count: count?.textContent ?? null,
          place: countRect === undefined ? null : countRect.top < rect.bottom ? "beside" : "under",
          width: rect.width,
        });
        start ??= now;
        if (now - start >= 1_000) resolve(line);
        else requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
      return promise;
    });
    expect(
      await countReadings(),
      "the labels took another reading in the second after their readings held still"
    ).toBe(readings);
    const first = JSON.stringify(samples[0]);
    const changed = samples.find((sample) => JSON.stringify(sample) !== first);
    expect(
      changed,
      `the drawn line changed in the second after it settled: ${JSON.stringify(changed)}`
    ).toBeUndefined();
    await expect(
      page.getByTestId("issue-header-labels"),
      "the labels' box is drawn"
    ).not.toHaveClass(/\binvisible\b/);
    const where = "at 949 px, the box narrowed in the frame of the reading that drew its fit";
    const drawn = await settledValue(`the header's labels ${where}`, async () => ({
      ...(await labelsAgainstTheCount(page)),
      held: await propertiesLine(page).evaluate(
        (properties) =>
          properties.querySelectorAll('[data-testid="issue-header-labels"] > [data-header-label]')
            .length
      ),
      maxWidth: await propertiesLine(page).evaluate((properties) => {
        const box = properties.querySelector('[data-testid="issue-header-labels"]');
        return box === null ? "no box" : getComputedStyle(box).maxWidth;
      }),
      moved: await propertiesLine(page).evaluate((properties) => {
        const box = properties.querySelector('[data-testid="issue-header-labels"]');
        const count = properties.querySelector('[data-testid="issue-labels-left"]');
        const first = properties.firstElementChild;
        if (box === null || count === null || first === null) return false;
        const outer = box.getBoundingClientRect();
        return (
          outer.top >= first.getBoundingClientRect().bottom &&
          count.getBoundingClientRect().top < outer.bottom
        );
      }),
    }));
    const lines = await page.evaluate(() => window.__labelLines ?? []);
    const drawnLines = lines.filter((line) => !line.hidden);
    expect(
      drawnLines.some((line) => line.chips === 12 && line.maxWidth !== "none"),
      `${where}: the narrowing rule never held a drawn line of 12 chips: ${JSON.stringify(lines)}`
    ).toBe(true);
    expect(
      drawnLines.slice(-2),
      `${where}: the line did not go from 12 narrowed chips to 11 in one trim: ${JSON.stringify(lines)}`
    ).toEqual([
      { chips: 12, hidden: false, maxWidth: expect.not.stringMatching(/^none$/) },
      { chips: 11, hidden: false, maxWidth: "none" },
    ]);
    expect(
      drawn.moved,
      `${where}: the fit did not move the labels' box under the row's first line, with the count beside it`
    ).toBe(true);
    expect(drawn.held, `${where}: the line holds ${drawn.held} chips, not 11`).toBe(11);
    expect(drawn.maxWidth, `${where}: the narrowing rule still holds the labels' box`).toBe("none");
    expect(drawn.cut, `${where}: the labels' box cuts a chip the line holds`).toEqual([]);
    expect(
      drawn.held,
      `${where}: the line holds ${drawn.held} chips and draws ${drawn.whole} of them whole on its first line`
    ).toBe(drawn.whole);
    expect(
      drawn.whole + drawn.left,
      `${where}: ${drawn.whole} chips drawn whole and a count of ${drawn.left}, of ${HEADER_LABELS.length} labels`
    ).toBe(HEADER_LABELS.length);
  });
});

// SLOW(>=2s): the header's seed with 20 labels written, then one load of the issue.
test("under a default font of 32 px the header draws each label it holds whole", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS] });
    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, `/issues/${seeded.key}`);
    await expectHeaderDrawn(page);
    await setDefaultFont(page, 32);
    await expect
      .poll(() => labelsAgainstTheCount(page), {
        message: "the header's labels under a font of 32 px",
      })
      .toEqual({ cut: [], left: 12, whole: 8 });
  });
});

async function readHeader(page: Page, width: number, where: string): Promise<HeaderSize> {
  await expect(filterRow(page), `the page draws no view row ${where}`).toBeVisible();
  await page.evaluate(() => window.scrollTo(0, 0));
  const reading = await headerReading(page);
  if (reading === null) throw new Error(`the page draws no header or no view row ${where}`);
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
  longTitle: boolean,
  requested = false
): void {
  const limit = headerLimit(width, longTitle, reading.stateRow, requested);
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

function expectLinkAddsNothing(
  reading: HeaderSize,
  without: HeaderSize,
  width: number,
  where: string
): void {
  const lines = reading.lines.length - without.lines.length;
  const height = reading.height - without.height;
  expect
    .soft(lines, `the link adds ${lines} lines to the header ${where} at ${width} px`)
    .toBeLessThanOrEqual(0);
  expect
    .soft(height, `the link adds ${height.toFixed(1)} px to the header ${where} at ${width} px`)
    .toBeLessThanOrEqual(0);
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
        { name: "assignee", selector: "span[hidden]", words: assigneeControlName(seeded.key) },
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
            ? "the link does not lead the properties row, before the assignee"
            : "the link is not between the priority and the count, before the assignee"
        ).toEqual(
          stateAbove ? ["pull request", "assignee"] : ["pull request", "count", "assignee"]
        );
        if (stateAbove) {
          await expect(
            issueHeader(page).getByTestId("issue-head-state").getByTestId("issue-whose-turn"),
            "the count is not in the state row above the title"
          ).toHaveCount(1);
        }
        judge(await readHeader(page, width, where), width);
      }
    };
    const expectLinkAddsNothingOn = async (where: string, requested: boolean) => {
      const without = new Map<number, HeaderSize>();
      for (const width of widths) {
        await loadAt(width);
        await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
        await expect(link(), "an issue with no pull request draws a link").toHaveCount(0);
        const reading = await readHeader(page, width, `${where}, no pull request`);
        without.set(width, reading);
        expectHeaderWithinItsLimit(reading, width, `${where}, no pull request`, true, requested);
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
        expectHeaderWithinItsLimit(reading, width, `${where}, and a pull request`, true, requested);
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

    await patchIssue(seeded.key, { labels: [...HEADER_LABELS], title: MEASURED_TITLE });
    await expectLinkAddsNothingOn("with the longest title and 20 labels, no request", false);
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    await expectLinkAddsNothingOn("with the longest title, 20 labels and a request", true);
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

// SLOW(>=2s): the header's seed, then six loads of the issue: three widths, two titles.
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
        expect.stringMatching(/^Copy /),
        "Pin issue",
        "Close issue",
        ...(width >= 480 ? ["Details"] : []),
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
    for (const width of [IPHONE_13.width, 760, 761]) await readAt(width, "a short title", []);
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS], title: MEASURED_TITLE });
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    for (const width of [IPHONE_13.width, 760, 761])
      await readAt(width, "a long title", [MEASURED_TITLE, "Awaiting approval"]);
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

// SLOW(>=2s): the header's seed with 20 labels written, then a load of the issue into a short
test("the title block draws its lower line from the first pixel scrolled", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS] });
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      const stays = width > 760;
      await page.setViewportSize({ height: 420, width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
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
      if (stays) {
        await expect(
          propertiesLine(page).locator("[data-header-label]").first(),
          "the properties line holds no label"
        ).toBeVisible();
        await expect(
          propertiesLine(page).locator("[data-person-avatar]"),
          "the properties line holds no photo"
        ).toBeVisible();
      }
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
