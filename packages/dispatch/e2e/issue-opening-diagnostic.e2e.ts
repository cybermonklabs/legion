import type { Browser, Page } from "@playwright/test";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { seedReviewList } from "./issue-layout-seed";
import { gotoIssue, phase } from "./issue-page";
import {
  DESKTOP,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusThePage,
  issuePage,
  nodeRows,
  PHONE,
} from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { decisionsFoot, decisionsPartRows } from "./issue-page-q";
import { holdReads } from "./single-reads";
import { expect, test } from "./test";
import { activityAfterFrames, type ApiRequests, LOAD_QUIET_MS, watchApiRequests } from "./traffic";

type Facts = Readonly<Record<string, boolean | number | string | null>>;

interface Observation {
  readonly at: number;
  readonly event: string;
  readonly facts: Facts;
}

interface PageRecorder {
  holder(): Facts;
  note(event: string, facts?: Facts, at?: number): Promise<void>;
}

interface Timeline {
  readonly observations: readonly Observation[];
  record(event: string, facts?: Facts, at?: number): void;
}

interface Diagnosis {
  readonly key: string;
  readonly page: Page;
  readonly timeline: Timeline;
}

const BLUR_CALLED = "blur() called";
const NODE_ROW = "[data-node-row]";
const OPENING_WATCH_MS = 30_000;
const RECORDER = "__issueOpeningRecorder";
const REPORT = "__issueOpeningReport";

function startTimeline(label: string): Timeline {
  const info = test.info();
  const started = Date.now();
  const observations: Observation[] = [];
  return {
    observations,
    record: (event, facts = {}, at = Date.now()) => {
      const observation = { at, event, facts };
      observations.push(observation);
      const elapsed = (at - started).toFixed(1).padStart(8, "0");
      const line = `${new Date(at).toISOString()} +${elapsed} ms ${event} ${JSON.stringify(facts)}`;
      info.annotations.push({ description: line, type: `diagnostic ${label} timeline` });
      console.log(`ISSUE_OPENING ${label} ${line}`);
    },
  };
}

function recordInPage({
  blurCalled,
  nodeRow,
  recorder,
  report,
}: {
  readonly blurCalled: string;
  readonly nodeRow: string;
  readonly recorder: string;
  readonly report: string;
}): void {
  const numbers = new WeakMap<Element, number>();
  let numbered = 0;
  let lastRow: Element | null = null;
  const describe = (element: EventTarget | null): Facts => {
    if (!(element instanceof Element)) {
      return { element: null, holder: null, inRow: false, node: null };
    }
    if (element === document.body) {
      return { element: 0, holder: "body", inRow: false, node: null };
    }
    let number = numbers.get(element);
    if (number === undefined) {
      numbered += 1;
      number = numbered;
      numbers.set(element, number);
    }
    const row = element.closest(nodeRow);
    const role = element.getAttribute("role");
    const words = (element.getAttribute("aria-label") ?? element.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 60);
    const tag = element.tagName.toLowerCase();
    return {
      connected: element.isConnected,
      element: number,
      holder: `${tag}${role === null ? "" : ` role="${role}"`} "${words}"`,
      inRow: row !== null,
      node: row?.getAttribute("data-node-id") ?? null,
      rowKey: row?.getAttribute("data-row-key") ?? null,
    };
  };
  const note: PageRecorder["note"] = (
    event,
    facts = {},
    at = performance.timeOrigin + performance.now()
  ) => {
    const send: (observation: Observation) => Promise<void> = Reflect.get(window, report);
    return send({ at, event, facts });
  };
  const made: PageRecorder = {
    holder: () => ({
      ...describe(document.activeElement),
      rowsDrawn: document.querySelectorAll(nodeRow).length,
    }),
    note,
  };
  Reflect.set(window, recorder, made);

  window.addEventListener(
    "focusin",
    (event) => {
      if (event.target instanceof Element) lastRow = event.target.closest(nodeRow) ?? lastRow;
      void note("focusin", {
        ...describe(event.target),
        from: describe(event.relatedTarget).holder,
      });
    },
    { capture: true }
  );
  window.addEventListener(
    "focusout",
    (event) => {
      void note("focusout", {
        ...describe(event.target),
        to: describe(event.relatedTarget).holder,
      });
    },
    { capture: true }
  );

  const blur = HTMLElement.prototype.blur;
  HTMLElement.prototype.blur = function () {
    void note(blurCalled, describe(this));
    blur.call(this);
  };

  new MutationObserver(() => {
    if (lastRow === null || lastRow.isConnected) return;
    const gone = lastRow;
    lastRow = null;
    void note("last focused row left the document", {
      ...describe(gone),
      focusNow: describe(document.activeElement).holder,
    });
  }).observe(document, { childList: true, subtree: true });

  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      if (!(entry instanceof PerformanceResourceTiming)) continue;
      const url = new URL(entry.name);
      if (!url.pathname.startsWith("/api/")) continue;
      void note(
        "response ended",
        {
          bytes: entry.decodedBodySize,
          path: `${url.pathname}${url.search}`,
          status: entry.responseStatus,
          tookMs: Math.round(entry.duration * 10) / 10,
        },
        performance.timeOrigin + entry.responseEnd
      );
    }
  }).observe({ buffered: true, type: "resource" });
}

async function recordPage(page: Page, timeline: Timeline): Promise<ApiRequests> {
  const traffic = watchApiRequests(page);
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    timeline.record("request sent", {
      method: request.method(),
      path: `${url.pathname}${url.search}`,
      trees: request.headers()["dispatch-trees"] === "1",
    });
  });
  await page.exposeFunction(REPORT, ({ at, event, facts }: Observation) =>
    timeline.record(event, facts, at)
  );
  await page.addInitScript(recordInPage, {
    blurCalled: BLUR_CALLED,
    nodeRow: NODE_ROW,
    recorder: RECORDER,
    report: REPORT,
  });
  return traffic;
}

function noteHolder(page: Page, event: string, facts: Facts = {}): Promise<void> {
  return page.evaluate(
    ({ event, facts, recorder }) => {
      const recording: PageRecorder = Reflect.get(window, recorder);
      return recording.note(event, { ...recording.holder(), ...facts });
    },
    { event, facts, recorder: RECORDER }
  );
}

async function leaveForThePage(page: Page): Promise<void> {
  await page.evaluate(async (recorder) => {
    const recording: PageRecorder = Reflect.get(window, recorder);
    const twoFrames = () => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    };
    await twoFrames();
    const left = document.activeElement;
    void recording.note("two frames before the blur have passed", recording.holder());
    if (left instanceof HTMLElement || left instanceof SVGElement) left.blur();
    await twoFrames();
    const active = document.activeElement;
    await recording.note("two frames after the blur have passed", {
      ...recording.holder(),
      focusThePageWouldPass: active === null || active === document.body,
    });
  }, RECORDER);
}

async function watchOpening(page: Page, traffic: ApiRequests): Promise<void> {
  const from = Date.now();
  const ended = await expect
    .poll(() => Date.now() - from >= LOAD_QUIET_MS && traffic.quietFor(LOAD_QUIET_MS), {
      intervals: [100],
      timeout: OPENING_WATCH_MS,
    })
    .toBe(true)
    .then(
      () => `no request in flight for ${LOAD_QUIET_MS} ms`,
      () => `the ${OPENING_WATCH_MS} ms cap`
    );
  const activity = await activityAfterFrames(page);
  await noteHolder(page, "watch ended", { ended, ...activity });
}

function rowsFocusedAfterBlur(timeline: Timeline, since: number): readonly string[] | undefined {
  const blurred = timeline.observations.slice(since).find(({ event }) => event === BLUR_CALLED);
  const rows =
    blurred === undefined
      ? undefined
      : timeline.observations
          .filter(
            ({ at, event, facts }) => event === "focusin" && facts.inRow === true && at > blurred.at
          )
          .map(
            ({ at, facts }) =>
              `${facts.node} element ${facts.element} at +${(at - blurred.at).toFixed(1)} ms`
          );
  timeline.record("rows focused after the blur", {
    blurSeen: blurred !== undefined,
    count: rows?.length ?? null,
    left: blurred?.facts.holder ?? null,
    rows: rows?.join("; ") ?? null,
  });
  return rows;
}

async function diagnose(
  browser: Browser,
  label: string,
  body: (diagnosis: Diagnosis) => Promise<void>
): Promise<void> {
  await phase(browser, seedReviewList, async (page, { key }) => {
    const timeline = startTimeline(label);
    try {
      await body({ key, page, timeline });
    } finally {
      await noteHolder(page, "diagnostic ended").catch((error: unknown) =>
        timeline.record("diagnostic ended with no recorder to read", { error: String(error) })
      );
    }
  });
}

test("diagnostic 2a: a results read holds the opening until the focus has left", async ({
  browser,
}) => {
  await diagnose(browser, "2a", async ({ key, page, timeline }) => {
    const path = `/api/v1/issues/${key}/results`;
    const held = await holdReads(page, (read) => read.pathname === path && read.search === "");
    try {
      const traffic = await recordPage(page, timeline);
      timeline.record("conversation load starts");
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expectIssuePageDrawn(page);
      timeline.record("issue page drawn");
      await held.requested;
      timeline.record("results read held", { path });
      const since = timeline.observations.length;
      await leaveForThePage(page);
      timeline.record("results read released", { path });
      held.release();
      await watchOpening(page, traffic);
      rowsFocusedAfterBlur(timeline, since);
    } finally {
      held.release();
    }
  });
});

test("diagnostic 2b: the ordinary load's opening and the focus leaving for the page", async ({
  browser,
}) => {
  await diagnose(browser, "2b", async ({ key, page, timeline }) => {
    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize(size);
      await openPreset(page, key, "decisions");
      await expect.poll(() => decisionsPartRows(page, "review")).toHaveLength(2);
      await expectIssuePageDrawn(page);
      await decisionsFoot(page).click();
      await expect.poll(() => decisionsPartRows(page, "agents")).toHaveLength(2);
    }
    await page.setViewportSize(DESKTOP);
    const traffic = await recordPage(page, timeline);
    timeline.record("conversation load starts");
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    timeline.record("issue page drawn");
    const folded = nodeRows(page)
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .or(issuePage(page).locator("[data-branch-more] button"))
      .first();
    while ((await folded.count()) > 0) {
      timeline.record("folded branch pressed");
      await folded.click();
    }
    timeline.record("no folded branch left");
    const since = timeline.observations.length;
    await leaveForThePage(page);
    await watchOpening(page, traffic);
    rowsFocusedAfterBlur(timeline, since);
  });
});

test("diagnostic 2c: no row takes the focus back once the opening has landed", async ({
  browser,
}) => {
  await diagnose(browser, "2c", async ({ key, page, timeline }) => {
    const traffic = await recordPage(page, timeline);
    timeline.record("conversation load starts");
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    timeline.record("issue page drawn");
    await expectOpeningLanded(page);
    timeline.record("expectOpeningLanded passed");
    const since = timeline.observations.length;
    await focusThePage(page);
    timeline.record("focusThePage passed");
    await watchOpening(page, traffic);
    expect(
      rowsFocusedAfterBlur(timeline, since),
      "a row took the focus after it had left for the page, or no blur was recorded"
    ).toEqual([]);
  });
});
