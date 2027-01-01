/** @stack real
 *  The threads the Threads view lists and opens are the server's: its paged thread reads and its
 *  single read of a comment. */

import { writeFile } from "node:fs/promises";

import type { Page } from "@playwright/test";

import { createComment, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import {
  chooseIssuePage,
  ISSUE_PAGES,
  showSidebar,
  threadsAt,
  threadsBox,
} from "./issue-threads-pages";
import { expect, test } from "./test";
import { asUser } from "./users";

const SPLIT_WINDOWS: readonly { readonly held?: number; readonly width: number }[] = [
  { width: 390 },
  { width: 1023 },
  { width: 1024 },
  { width: 1280 },
  { held: 832, width: 1280 },
  { width: 1440 },
];

const TEXT_SIZES = [16, 32] as const;

const LIST_LEAST = 320;

const PANE_LEAST = 480;

const SPLIT_WINDOW_LEAST = 1024;

const SPLIT_BOX_LEAST = 832;

interface Drawn {
  readonly covered: number;
  readonly layout: string | null;
  readonly list: number;
  readonly overflowing: readonly string[];
  readonly pane: number;
  readonly past: readonly string[];
  readonly sideways: boolean;
  readonly tab: number;
  readonly tabRight: number;
  readonly window: number;
}

function drawn(page: Page): Promise<Drawn> {
  return page.evaluate(() => {
    const tab = document.querySelector<HTMLElement>("[data-issue-threads]");
    const width = (selector: string) =>
      tab?.querySelector<HTMLElement>(selector)?.getBoundingClientRect().width ?? 0;
    const root = document.scrollingElement ?? document.documentElement;
    const grid = tab?.firstElementChild;
    const parts = [
      "[data-issue-threads-head]",
      "[data-issue-threads-scroller]",
      "[data-issue-threads-pane]",
    ];
    const details = document.querySelector<HTMLElement>("[data-testid='desktop-margin-shell']");
    const detailsBox =
      details === null || details.hidden ? undefined : details.getBoundingClientRect();
    const paneBox = tab
      ?.querySelector<HTMLElement>("[data-issue-threads-pane]")
      ?.getBoundingClientRect();
    return {
      covered:
        detailsBox === undefined || paneBox === undefined
          ? 0
          : Math.max(0, Math.round(paneBox.right - Math.max(paneBox.left, detailsBox.left))),
      layout: tab?.getAttribute("data-issue-threads") ?? null,
      list: Math.round(width("[data-issue-threads-scroller]")),
      overflowing: parts.filter((part) => {
        const element = tab?.querySelector<HTMLElement>(part);
        return element != null && element.scrollWidth > element.clientWidth + 1;
      }),
      pane: Math.round(width("[data-issue-threads-pane]")),
      past: [...document.querySelectorAll<HTMLElement>("body *")]
        .filter((each) => each.getBoundingClientRect().right > window.innerWidth + 1)
        .slice(0, 6)
        .map((each) =>
          `${each.tagName} ${[...each.attributes].map((one) => `${one.name}=${one.value}`).join(" ")}`.slice(
            0,
            200
          )
        ),
      sideways:
        root.scrollWidth > root.clientWidth + 1 ||
        (grid instanceof HTMLElement && grid.scrollWidth > grid.clientWidth + 1),
      tab: Math.round(tab?.getBoundingClientRect().width ?? 0),
      tabRight: Math.round(tab?.getBoundingClientRect().right ?? Number.POSITIVE_INFINITY),
      window: window.innerWidth,
    };
  });
}

for (const issuePage of ISSUE_PAGES) {
  // SLOW(>=2s): it seeds three threads and opens one at five widths and two text sizes.
  test(`on ${issuePage}, with the sidebar open, Threads draws the list beside the open thread when the window holds 1024 px and Threads holds 832 px, also in the 832 px a docked Details leaves at 1280 px, at 16 px and 32 px text, each whole and at least 320 px and 480 px wide, and one at a time otherwise`, async ({
    browser,
  }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Mirror catch-up after a restart" });
    const opened = await createComment(issue.key, {
      body: "Which window does the mirror replay after a restart?",
    });
    await createComment(issue.key, { body: "Should each mirror keep a clock of its own?" });
    await createComment(issue.key, { body: "Is the ledger copy for the restart test rebuilt?" });
    const alice = await asUser(browser, "alice");
    try {
      await chooseIssuePage(alice, "alice", issuePage);
      await showSidebar(alice, "alice");
      const page = await alice.newPage();
      for (const text of TEXT_SIZES) {
        for (const { held, width } of SPLIT_WINDOWS) {
          const at = `${width} px of window${held === undefined ? "" : ` holding Threads at ${held} px`} at ${text} px text`;
          const name = `threads-${issuePage.replaceAll(/\W+/g, "-")}-${width}${held === undefined ? "" : `-held-${held}`}-${text}`;
          await page.setViewportSize({ height: 900, width });
          await page.goto(threadsAt(issue.key, opened.id));
          if (text !== 16) await page.addStyleTag({ content: `html { font-size: ${text}px }` });
          await expect(threadsBox(page), `Threads at ${at}`).toBeVisible();
          if (held !== undefined) {
            await threadsBox(page).evaluate((box, px) => {
              const frame = box.parentElement;
              if (frame !== null) frame.style.width = `${px}px`;
            }, held);
          }
          await page.evaluate(() => document.fonts.ready);
          await nextFrames(page);
          await page.screenshot({ path: testInfo.outputPath(`${name}.png`) });
          const seen = await drawn(page);
          await testInfo.attach(`drawn at ${at}`, {
            body: JSON.stringify(seen),
            contentType: "application/json",
          });
          await writeFile(testInfo.outputPath(`${name}.json`), JSON.stringify(seen));
          expect.soft(seen.sideways, `nothing runs off sideways at ${at}`).toBe(false);
          expect
            .soft(seen.tabRight, `Threads stands inside the window at ${at}`)
            .toBeLessThanOrEqual(seen.window);
          expect.soft(seen.covered, `Details covers none of the open thread at ${at}`).toBe(0);
          if (width < SPLIT_WINDOW_LEAST || seen.tab < SPLIT_BOX_LEAST) {
            expect
              .soft(seen.layout, `one at a time at ${at} (Threads ${seen.tab} px)`)
              .toBe("single");
            continue;
          }
          expect.soft(seen.layout, `the list beside the thread at ${at}`).toBe("columns");
          expect.soft(seen.list, `the list's width at ${at}`).toBeGreaterThanOrEqual(LIST_LEAST);
          expect.soft(seen.pane, `the thread's width at ${at}`).toBeGreaterThanOrEqual(PANE_LEAST);
        }
      }
    } finally {
      await alice.close();
    }
  });
}
