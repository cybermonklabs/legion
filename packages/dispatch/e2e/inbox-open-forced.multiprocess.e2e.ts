/** @stack real its claim is which path of the built web app leaves a cached keyboard reopen of an
 *  Inbox thread without its native Element Timing mark, as the page's own `dispatch.inbox.open`
 *  mark names it in `missed_paint`, which only a two-process stack serves */
/*
 * A diagnostic, not a row of the browser lane: it runs only where `INBOX_OPEN_FORCED=on`, in
 * two-process mode, against a built web app. Each row seeds alice's Inbox with two unanchored
 * document comment threads (a root and one reply each) and one long issue comment thread, and,
 * at 1024 x 768, `FORCED_ITERATIONS` times in a fresh context: opens thread A with a click, goes
 * back to the list, opens thread B with a click, and returns to A with `j`, A's read cached. One
 * forced sequence acts on that last open alone. Each row writes `<sequence>.json` under its output
 * directory, with every mark of the reopen and the entries a passive observer saw, and prints one
 * summary line that counts the paths the marks' `missed_paint` records name.
 *
 * Each forced sequence acts when the reopen's painter attaches the first holder it built, tagged,
 * in A's root body, and expects the outcome the end rule gives: the open ends at an element's paint
 * made after the element's latest insertion, and an element in view at completion with no such
 * paint makes it a missing observation, which ends at an estimate.
 * `scroll-clipped-at-delivery` scrolls the pane past its content after that holder's first paint
 * and before Chromium delivers it, and back 300 ms later: the paint came in view, so it ends the
 * open.
 * `replace-after-paint` replaces that holder, after its first paint, with a copy holding its words:
 * the copy is a later insertion that paints itself, so the open ends at the copy's paint.
 * `tagged-after-paint` takes the identifier off that holder for the frame that first paints it, so
 * Chromium makes no entry for it: a missing observation, never an early end.
 * `target-scrolled-out` scrolls the pane, before the frame that first paints that holder, just far
 * enough that it leaves the pane for good while the root's later words stay shown: out of view at
 * completion, it is not waited for, and the open ends at the paints in view.
 * `watcher-armed-late` needs a build that delays the result watch's arming by
 * `window.__INBOX_OPEN_ARM_DELAY_MS` and counts each delayed arming in
 * `window.__INBOX_OPEN_ARM_DELAYED`: the watch reads insertions and entries from the press, so the
 * open still ends at its paint. The product has no such hook, so that row runs only where
 * `INBOX_OPEN_FORCED_ARM_DELAY=on` as well.
 *
 * It asserts the harness's sanity, that every estimate mark of a supported browser carries a
 * `missed_paint` record and no native mark carries one, and each sequence's outcome on every
 * iteration, a native mark for the `none` control.
 */

import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Page } from "@playwright/test";

import { inboxOpenPrefix } from "../web/src/lib/inbox-open-end";
import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  listMyReplies,
} from "./api";
import { LAYOUTS } from "./inbox-open-press-record";
import { readerMarks, restoreReaderMarks } from "./inbox-open-press-seed";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { signIn } from "./users";

const enabled = process.env.INBOX_OPEN_FORCED === "on";
const armDelay = process.env.INBOX_OPEN_FORCED_ARM_DELAY === "on";
const iterations = Number(process.env.FORCED_ITERATIONS || "10");
if (!Number.isInteger(iterations) || iterations < 1) {
  throw new Error(`FORCED_ITERATIONS ${iterations} is not a whole number of iterations`);
}

/** Each forced sequence, and how the end rule ends its reopen. */
const SEQUENCES = {
  none: "native",
  "scroll-clipped-at-delivery": "native",
  "watcher-armed-late": "native",
  "replace-after-paint": "native",
  "tagged-after-paint": "estimate",
  "target-scrolled-out": "native",
} as const;
type Sequence = keyof typeof SEQUENCES;

const PROJECT = "FORCED";
const ARM_DELAY_MS = 200;
/** How long the page must have sent no read before a press. */
const QUIET_MS = 1_500;
/** How long past the press limit the driver waits for the page's own mark. */
const MARK_GRACE_MS = 3_000;
/** How long the driver keeps reading entries after a mark that was not an element's paint. */
const AFTER_ESTIMATE_MS = 3_000;

/** One Element Timing entry as a passive observer saw it. */
interface SeenEntry {
  readonly arrival: number;
  readonly connected: boolean | null;
  readonly identifier: string;
  readonly renderTime: number;
}

interface SeenMark {
  readonly at: number;
  readonly context: Record<string, unknown>;
  readonly item: string | null;
}

/** What the driver did to the reopen, and when. */
interface Note {
  readonly at: number;
  readonly event: string;
  readonly [field: string]: unknown;
}

/** What the page's first script keeps (`instrument`). */
interface ForcedState {
  armed: boolean;
  /** Whether the forced sequence acted on the reopen. */
  fired: boolean;
  /** The reopened thread's result, a selector for its tagged elements in any selection
   *  generation, and words of its root's body. */
  target: string | null;
  tagged: string;
  marker: string;
  /** The reopened thread's tagged elements already on the page when the reopen was armed. */
  staleTags: WeakSet<Element>;
  lastRequest: number;
  readonly entries: SeenEntry[];
  readonly inputs: { at: number; type: string; key: string | null }[];
  readonly marks: SeenMark[];
  readonly notes: Note[];
}

declare global {
  interface Window {
    __inboxForced: ForcedState;
    __INBOX_OPEN_ARM_DELAY_MS?: number;
    __INBOX_OPEN_ARM_DELAYED?: number;
    DD_RUM?: DatadogRum;
  }
}

/** The page's first script: the marks, the inputs, the entries a passive observer sees, and the
 *  one forced sequence of this row. */
function instrument(sequence: Sequence): void {
  const state: ForcedState = {
    armed: false,
    entries: [],
    fired: false,
    inputs: [],
    lastRequest: performance.now(),
    marker: "",
    marks: [],
    notes: [],
    staleTags: new WeakSet(),
    tagged: "",
    target: null,
  };
  window.__inboxForced = state;
  const note = (event: string, values: Record<string, unknown> = {}) => {
    state.notes.push({ at: performance.now(), event, ...values });
  };
  const delivered = (identifier: string | null) =>
    state.entries.some((entry) => entry.identifier === identifier);

  for (const type of ["pointerdown", "keydown"]) {
    addEventListener(
      type,
      (event) => {
        if (!event.isTrusted) return;
        state.inputs.push({
          at: event.timeStamp,
          key: event instanceof KeyboardEvent ? event.key : null,
          type,
        });
      },
      { capture: true }
    );
  }
  new PerformanceObserver((list) => {
    if (list.getEntries().some((entry) => entry.name.includes("/api/"))) {
      state.lastRequest = performance.now();
    }
  }).observe({ buffered: true, type: "resource" });
  new PerformanceObserver((list) => {
    const arrival = performance.now();
    for (const entry of list.getEntries() as (PerformanceEntry & {
      element: Element | null;
      identifier: string;
      renderTime: number;
    })[]) {
      state.entries.push({
        arrival,
        connected: entry.element === null ? null : entry.element.isConnected,
        identifier: entry.identifier,
        renderTime: entry.renderTime,
      });
    }
  }).observe({ buffered: true, type: "element" });

  // The RUM SDK sets `window.DD_RUM` once it loads; its `addAction` is the call every mark of the
  // page makes (`rumMark`, `lib/rum.ts`), as the press driver reads it.
  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          const copied: Record<string, unknown> = JSON.parse(JSON.stringify(context ?? {}));
          state.marks.push({
            at: performance.now(),
            context: copied,
            item: new URL(location.href).searchParams.get("item"),
          });
          // An entry that Chromium holds until the page draws again arrives after this frame.
          if (state.armed && copied.render_source !== "element") {
            const frame = document.createElement("div");
            frame.style.cssText =
              "position:fixed;left:0;top:0;width:2px;height:2px;background:#000;z-index:2147483647";
            document.body.append(frame);
            note("frame-outside-result");
          }
        }
        addAction(name, context);
      };
      api = value;
    },
  });

  const acts = sequence !== "none" && sequence !== "watcher-armed-late";
  // A mutation callback runs in a microtask of the task that changed the page, before the frame
  // that first paints what the change attached.
  new MutationObserver(() => {
    if (!state.armed || state.fired || state.target === null || !acts) return;
    // The first holder the reopen built, tagged, in A's root body. The root's own words pick the
    // body, since the pane can keep an element of a thread shown before, and a tag already on the
    // page when the reopen was armed is an earlier selection's.
    const tagged = [...document.querySelectorAll(state.target)]
      .flatMap((result) => [
        ...result.querySelectorAll<HTMLElement>(`[data-inbox-open-body] ${state.tagged}`),
      ])
      .find(
        (holder) =>
          !state.staleTags.has(holder) &&
          holder.closest("[data-inbox-open-body]")?.textContent?.includes(state.marker) === true
      );
    const body = tagged?.closest<HTMLElement>("[data-inbox-open-body]");
    if (tagged === undefined || !body) return;
    state.fired = true;
    const identifier = tagged.getAttribute("elementtiming") ?? "";
    note("built", {
      identifier,
      pending:
        body.closest("[data-markdown-pending]") !== null ||
        body.querySelector("[data-markdown-pending]") !== null,
    });
    const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
    if (sequence === "target-scrolled-out") {
      if (scroller === null) {
        note("no-scroller");
        return;
      }
      // Room below, kept, so the scroll is not clamped back; the move is the holder's slice in
      // the pane and one pixel more, so the root's later lines stay in it.
      scroller.style.paddingBottom = "200vh";
      const top = scroller.getBoundingClientRect().top;
      const move = Math.max(0, Math.ceil(tagged.getBoundingClientRect().bottom - top) + 1);
      scroller.scrollTop += move;
      note("scrolled-out", {
        bodyShown: body.getBoundingClientRect().bottom > top,
        identifier,
        move,
        targetBottom: tagged.getBoundingClientRect().bottom - top,
      });
    } else if (sequence === "tagged-after-paint") {
      // Asked for after this round of mutation callbacks, the frame callback runs after any the
      // page's watch asked for in it and before the frame's paint; a task it posts runs after the
      // paint.
      queueMicrotask(() =>
        requestAnimationFrame(() => {
          tagged.removeAttribute("elementtiming");
          note("untagged", { delivered: delivered(identifier), identifier });
          setTimeout(() => {
            tagged.setAttribute("elementtiming", identifier);
            note("tagged", {
              connected: tagged.isConnected,
              delivered: delivered(identifier),
              identifier,
            });
          }, 0);
        })
      );
    } else {
      // The frame after the attachment paints the holder first; a task its callback posts runs
      // after that paint and before Chromium reports it.
      requestAnimationFrame(() => {
        setTimeout(() => {
          if (!tagged.isConnected) {
            note("no-target");
            return;
          }
          if (sequence === "replace-after-paint") {
            const fresh = tagged.cloneNode(false) as HTMLElement;
            fresh.append(...tagged.childNodes);
            tagged.replaceWith(fresh);
            note("replaced", { delivered: delivered(identifier), identifier });
            return;
          }
          if (scroller === null) {
            note("no-scroller");
            return;
          }
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          note("clipped", {
            before,
            delivered: delivered(identifier),
            identifier,
            scrollTop: scroller.scrollTop,
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", { delivered: delivered(identifier), scrollTop: scroller.scrollTop });
          }, 300);
        }, 0);
      });
    }
  }).observe(document, {
    attributeFilter: ["data-markdown-pending"],
    attributes: true,
    childList: true,
    subtree: true,
  });
}

interface ForcedSeed {
  readonly document: string;
  readonly long: string;
  /** Each unanchored thread's root, with the first sentence of the root's body. */
  readonly threads: readonly { readonly id: string; readonly opening: string }[];
}

/** Alice's Inbox: a long issue comment thread, then two unanchored comment threads on a project
 *  document, each her root and the session's reply. */
async function seedInbox(): Promise<ForcedSeed> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Forced cached reopen" });
  const issue = await createIssue({ project: PROJECT, title: "A long comment thread" });
  const long = await seedCommentThread(issue.key, "The long thread's root.", "Long reply 1.");
  await tenAtATime(83, (index) =>
    createComment(
      issue.key,
      {
        body: `Long reply ${index + 2}. ${"A paragraph the long thread holds below the fold. ".repeat(12)}`,
        reply_to: long,
      },
      asSession()
    )
  );
  const document = await createProjectDocument(PROJECT, {
    content: [
      "# Reopen runbook",
      "",
      "## Steps",
      "",
      "The threads on this document have no anchor.",
    ].join("\n"),
    name: "forced-reopen.md",
  });
  const threads: { id: string; opening: string }[] = [];
  for (const number of [1, 2]) {
    const opening = `Runbook note ${number} opens with one sentence.`;
    const root = await createArtifactComment(document.artifact.id, {
      body: [
        opening,
        "",
        "A cached body keeps its completed Markdown, so a reopen draws it at once. ".repeat(8),
        "",
        "- The root keeps its words.",
        "- The reply keeps its own.",
        "",
        "The note closes with one sentence.",
      ].join("\n"),
    });
    await createArtifactComment(
      document.artifact.id,
      { body: `Runbook note reply ${number}.`, reply_to: root.id },
      asSession()
    );
    threads.push({ id: root.id, opening });
  }
  await expect
    .poll(
      async () => {
        const rows = (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? [];
        return [...threads.map(({ id }) => id), long].every((id) =>
          rows.some((row) => row.thread_id === id)
        );
      },
      { message: "alice's Inbox lists the three threads", timeout: 60_000 }
    )
    .toBe(true);
  return { document: document.artifact.id, long, threads };
}

/** Waits until the page has finished every read for `QUIET_MS`. */
async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__inboxForced.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

/** The first mark from `from` on of an open of `item` that started at or after the last input,
 *  or null once the press limit and its grace have passed without one. */
async function markOf(page: Page, from: number, item: string): Promise<SeenMark | null> {
  return page
    .waitForFunction(
      ({ from, item }) => {
        const { inputs, marks } = window.__inboxForced;
        const last = inputs.at(-1);
        if (last === undefined) return null;
        return (
          marks.slice(from).find((mark) => {
            const pressToMark = mark.context.press_to_mark_ms;
            return (
              mark.item === item &&
              typeof pressToMark === "number" &&
              mark.at - pressToMark >= last.at - 2
            );
          }) ?? null
        );
      },
      { from, item },
      { polling: 50, timeout: PRESS_LIMIT_MS + MARK_GRACE_MS }
    )
    .then((handle) => handle.jsonValue() as Promise<SeenMark>)
    .catch((error: unknown) => {
      if (error instanceof Error && error.name === "TimeoutError") return null;
      throw error;
    });
}

/** How a mark ended: Chromium's paint of an element, an estimate, past the bound, or no mark. */
function outcomeOf(mark: SeenMark | null): "native" | "estimate" | "overBound" | "noMark" {
  if (mark === null) return "noMark";
  if (typeof mark.context.over_bound_ms === "number") return "overBound";
  return mark.context.render_source === "element" ? "native" : "estimate";
}

/** The paths a mark's missed-paint record names: the completion check its last pass stopped at,
 *  the check of each of the open's own entries, the hold its lower bound ends at and whether that
 *  hold kept its part of the view from being shown, and the reader's scroll. */
function pathsOf(mark: SeenMark | null): string[] {
  const missed = mark?.context.missed_paint;
  if (typeof missed !== "object" || missed === null) return [];
  const record = missed as {
    incomplete?: unknown;
    checks?: Record<string, unknown>;
    lower_bound?: { hold?: unknown; kept_view?: unknown };
    reader_scroll?: unknown;
  };
  return [
    `incomplete:${String(record.incomplete)}`,
    ...Object.keys(record.checks ?? {}).map((check) => `entry:${check}`),
    ...(record.lower_bound === undefined
      ? []
      : [
          `lower-bound:${String(record.lower_bound.hold)} ${record.lower_bound.kept_view === true ? "kept view" : "delayed mark"}`,
        ]),
    ...(record.reader_scroll === undefined ? [] : ["reader-scroll"]),
  ];
}

for (const sequence of Object.keys(SEQUENCES) as Sequence[]) {
  const expected = SEQUENCES[sequence];
  // SLOW(>=2s): each iteration loads a fresh context, opens three threads and, after an estimate, reads entries for three more seconds.
  test(`a cached keyboard reopen of an unanchored document comment thread under ${sequence}`, async ({
    browser,
  }, testInfo) => {
    test.skip(!enabled, "only a command that sets INBOX_OPEN_FORCED=on runs this");
    test.skip(
      sequence === "watcher-armed-late" && !armDelay,
      "only a build with the arm-delay overlay and INBOX_OPEN_FORCED_ARM_DELAY=on runs this"
    );
    test.setTimeout(120_000 + iterations * (3 * (PRESS_LIMIT_MS + MARK_GRACE_MS) + 40_000));
    const seed = await seedInbox();
    const marks = await readerMarks();
    const records: Record<string, unknown>[] = [];
    const problems: string[] = [];
    const outcomes = { estimate: 0, native: 0, noMark: 0, overBound: 0 };
    const paths: Record<string, number> = {};
    try {
      for (let iteration = 1; iteration <= iterations; iteration += 1) {
        await restoreReaderMarks(marks);
        const context = await browser.newContext({ viewport: LAYOUTS.intermediate });
        try {
          await signIn(context, "alice");
          await context.addInitScript(instrument, sequence);
          const page = await context.newPage();
          await page.goto("/?assignee=everyone");
          await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
          await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, {
            timeout: 30_000,
          });
          await quiet(page);
          const order = await page
            .locator("[data-inbox-row]")
            .evaluateAll((listed) => listed.map((row) => row.getAttribute("data-inbox-row") ?? ""));
          // `j` from B's reading view opens the row below B.
          const [b, a] = seed.threads
            .map((thread) => ({ ...thread, at: order.indexOf(replyRowId(thread.id)) }))
            .sort((first, second) => first.at - second.at);
          if (a === undefined || b === undefined || b.at === -1 || a.at !== b.at + 1) {
            throw new Error(`j from B must reach A, and the list holds ${order.join(", ")}`);
          }
          const rowA = replyRowId(a.id);
          const rowB = replyRowId(b.id);
          const drawnA = `#inbox-pane [data-inbox-thread="${a.id}"]`;
          const drawnB = `#inbox-pane [data-inbox-thread="${b.id}"]`;

          await page.locator(`[data-inbox-row="${rowA}"]`).locator("time").first().click();
          await page.locator(drawnA).waitFor({ timeout: 60_000 });
          const firstOpen = await markOf(page, 0, rowA);
          await page.keyboard.press("Escape");
          await page.waitForFunction(
            () => new URL(location.href).searchParams.get("item") === null
          );
          await quiet(page);
          const beforeB = await page.evaluate(() => window.__inboxForced.marks.length);
          await page.locator(`[data-inbox-row="${rowB}"]`).locator("time").first().click();
          await page.locator(drawnB).waitFor({ timeout: 60_000 });
          const openB = await markOf(page, beforeB, rowB);
          await quiet(page);

          // The driver cannot know the selection generation the press will mint, so it matches
          // the identifier's parts on either side of a stand-in generation.
          const [head, tail] = inboxOpenPrefix("\n", a.id).split("\n");
          const start = await page.evaluate(
            ({ armDelayMs, marker, sequence, tagged, target }) => {
              const state = window.__inboxForced;
              state.target = target;
              state.tagged = tagged;
              state.marker = marker;
              state.staleTags = new WeakSet(document.querySelectorAll(tagged));
              state.fired = sequence === "watcher-armed-late";
              if (state.fired) window.__INBOX_OPEN_ARM_DELAY_MS = armDelayMs;
              state.armed = true;
              return {
                at: performance.now(),
                delayed: window.__INBOX_OPEN_ARM_DELAYED ?? 0,
                entries: state.entries.length,
                inputs: state.inputs.length,
                marks: state.marks.length,
                notes: state.notes.length,
              };
            },
            {
              armDelayMs: ARM_DELAY_MS,
              marker: a.opening,
              sequence,
              tagged: `[elementtiming^="${head}"][elementtiming*="${tail}"]`,
              target: drawnA,
            }
          );
          await page.keyboard.press("j");
          const mark = await markOf(page, start.marks, rowA);
          const outcome = outcomeOf(mark);
          if (outcome === "estimate" || outcome === "overBound") {
            // Long enough for an entry the browser still delivers after the mark to be recorded.
            await page.waitForTimeout(AFTER_ESTIMATE_MS);
          }
          // Read once after the mark and its wait: every list here only grows, so a later read
          // could add entries but would not change which inputs, marks or sequence this row saw.
          const seen = await page.evaluate((from) => {
            const state = window.__inboxForced;
            return {
              delayed: (window.__INBOX_OPEN_ARM_DELAYED ?? 0) - from.delayed,
              entries: state.entries.slice(from.entries),
              fired: state.fired,
              inputs: state.inputs.slice(from.inputs),
              item: new URL(location.href).searchParams.get("item"),
              marks: state.marks.slice(from.marks),
              notes: state.notes.slice(from.notes),
              now: performance.now(),
            };
          }, start);
          const missedPaint = mark?.context.missed_paint;
          records.push({
            a: rowA,
            b: rowB,
            firstOpen,
            iteration,
            mark,
            missedPaint: missedPaint ?? null,
            openB,
            outcome,
            start,
            ...seen,
          });
          outcomes[outcome] += 1;
          for (const path of pathsOf(mark)) paths[path] = (paths[path] ?? 0) + 1;
          if (seen.item !== rowA) problems.push(`iteration ${iteration} landed on ${seen.item}`);
          if (seen.inputs.at(-1)?.key !== "j") {
            problems.push(`iteration ${iteration}'s last input was not j`);
          }
          if (sequence !== "none" && !seen.fired) {
            problems.push(`iteration ${iteration} did not apply ${sequence}`);
          }
          if (sequence === "watcher-armed-late" && seen.delayed === 0) {
            problems.push(`iteration ${iteration} armed on time: the build lacks the arm delay`);
          }
          if (
            outcome === "estimate" &&
            mark?.context.element_timing === "supported" &&
            missedPaint === undefined
          ) {
            problems.push(`iteration ${iteration}'s estimate names no missed paint`);
          }
          if (outcome !== "estimate" && missedPaint !== undefined) {
            problems.push(`iteration ${iteration}'s ${outcome} mark names a missed paint`);
          }
          if (outcome !== expected) {
            problems.push(
              `iteration ${iteration} ended ${outcome}, where the end rule gives ${expected}`
            );
          }
        } finally {
          await context.close();
        }
      }
    } finally {
      const summary = { ...outcomes, paths, problems };
      const path = testInfo.outputPath(`${sequence}.json`);
      writeFileSync(
        path,
        JSON.stringify(
          {
            chromium: browser.version(),
            iterations,
            records,
            seed,
            sequence,
            summary,
            viewport: LAYOUTS.intermediate,
          },
          null,
          1
        )
      );
      await testInfo.attach(sequence, { contentType: "application/json", path });
      console.log(
        `inbox-open-forced ${sequence}: native ${outcomes.native}, estimate ${outcomes.estimate}, over bound ${outcomes.overBound}, no mark ${outcomes.noMark}, paths ${JSON.stringify(paths)}`
      );
    }
    expect(
      problems,
      `${sequence}: harness sanity, the missed-paint records and the outcome the end rule gives`
    ).toEqual([]);
  });
}
