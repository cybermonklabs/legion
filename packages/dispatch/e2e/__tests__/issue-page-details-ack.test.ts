import { expect, test } from "bun:test";
import { runInNewContext } from "node:vm";
import type { Page } from "@playwright/test";
import { Window } from "happy-dom";

import {
  type DetailsRecord,
  type DetailsResource,
  judgeDetailsOpening,
  watchDetailsOpening,
} from "../issue-page-details-ack";

const CLICK = 1_000;
const LOG = "/api/v1/issues/CORE-1/events";
const STEPS = "/api/v1/issues/CORE-1/steps";
const HANDOFFS = "/api/v1/issues/CORE-1/handoffs";

function resource(path: string, sentAfter: number, answeredAfter: number): DetailsResource {
  return {
    initiator: "fetch",
    path,
    responseEnd: CLICK + answeredAfter,
    startTime: CLICK + sentAfter,
  };
}

/** A busy acknowledgment at 16 ms and a drawn frame one millisecond after each answer, so
 *  request-clock cases cannot fail because of an acknowledgment or answer-to-draw delay. */
function record(resources: readonly DetailsResource[]): DetailsRecord {
  const answers = resources.map((read) => read.responseEnd).sort((left, right) => left - right);
  return {
    armedAt: CLICK - 100,
    changes: answers,
    click: { timeStamp: CLICK },
    events: [{ duration: 16, interactionId: 1, name: "click", startTime: CLICK }],
    frames: [
      { at: CLICK + 16, busy: true, historyDrawn: false, open: true },
      ...answers.map((at) => ({ at: at + 1, busy: false, historyDrawn: true, open: true })),
    ],
    longFrames: null,
    resources,
  };
}

test("an earlier answer does not reset a dependent request's original-click deadline", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 201, 210)]),
    new Set()
  );

  expect(reading.requests[1]).toMatchObject({
    after: LOG,
    afterDelay: 11,
    delay: 201,
    judged: true,
    path: STEPS,
  });
  expect(reading.errors).toEqual([`${STEPS} was sent 201 ms after click`]);
});

test("every later request is timed from the click even when each follows a recent answer", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 201, 210), resource(HANDOFFS, 220, 230)]),
    new Set()
  );

  expect(reading.requests.map(({ afterDelay, delay }) => ({ afterDelay, delay }))).toEqual([
    { afterDelay: 10, delay: 10 },
    { afterDelay: 11, delay: 201 },
    { afterDelay: 10, delay: 220 },
  ]);
  expect(reading.errors).toEqual([
    `${STEPS} was sent 201 ms after click`,
    `${HANDOFFS} was sent 220 ms after click`,
  ]);
});

test("a dependent request sent exactly 200 ms after the click still meets the bound", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 200, 210)]),
    new Set()
  );

  expect(reading.requests[1]).toMatchObject({ after: LOG, afterDelay: 10, delay: 200 });
  expect(reading.errors).toEqual([]);
});

test("load-time paths and repeated catch-up reads remain outside the opening's request set", () => {
  const background = "/api/v1/user-state";
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(background, 250, 260), resource(LOG, 300, 310)]),
    new Set([background])
  );

  expect(reading.requests.map(({ judged, passedOver }) => ({ judged, passedOver }))).toEqual([
    { judged: true, passedOver: undefined },
    { judged: false, passedOver: "sent before the press" },
    { judged: false, passedOver: "sent again since the press" },
  ]);
  expect(reading.errors).toEqual([]);
});

test.each([200, 201])(
  "without an Event Timing entry, the opening frame still has its 200 ms bound: %s ms",
  (delay) => {
    const sample = record([resource(LOG, 10, 250)]);
    const reading = judgeDetailsOpening(
      {
        ...sample,
        events: [],
        frames: [
          { at: CLICK + delay, busy: true, historyDrawn: false, open: true },
          { at: CLICK + 251, busy: false, historyDrawn: true, open: true },
        ],
      },
      new Set()
    );
    expect(reading.acknowledgment).toBe("below 16 ms");
    expect(reading.errors).toEqual(
      delay === 200 ? [] : ["the first frame that shows Details open began 201 ms after the click"]
    );
  }
);

test.each(["failed", "loading", "empty"] as const)(
  "the native sampler does not call a %s history entries drawn",
  async (state) => {
    const window = new Window();
    const history = window.document.createElement("section");
    history.dataset.testid = "issue-history";
    history.setAttribute("aria-busy", "true");
    const drawer = window.document.createElement("aside");
    drawer.dataset.testid = "desktop-margin-shell";
    drawer.append(history);
    window.document.body.append(drawer);
    const driver: {
      frame?: () => void;
      click?: (event: { isTrusted: boolean; timeStamp: number }) => void;
    } = {};
    // Execute the callback Playwright serializes, with a real isolated DOM and a controlled
    // frame driver. No browser clock, presentation or resource rule is replaced in production.
    class Observer {
      static supportedEntryTypes = ["event", "resource"];
      observe() {}
      disconnect() {}
      takeRecords(): PerformanceEntry[] {
        return [];
      }
    }
    const page = {
      async evaluateHandle(callback: (argument: unknown) => unknown, argument: unknown) {
        const watch: unknown = runInNewContext(`(${callback.toString()})(argument)`, {
          AbortController,
          argument,
          cancelAnimationFrame: () => {
            driver.frame = undefined;
          },
          document: window.document,
          MutationObserver: window.MutationObserver,
          performance: { now: () => CLICK + 16, setResourceTimingBufferSize: () => undefined },
          PerformanceObserver: Observer,
          requestAnimationFrame: (next: () => void) => {
            driver.frame = next;
            return 1;
          },
          window: {
            addEventListener: (_type: string, listener: typeof driver.click) => {
              driver.click = listener;
            },
            clearTimeout,
            setTimeout,
          },
        });
        return { evaluate: (read: (value: unknown) => unknown) => read(watch) };
      },
    } as unknown as Page;
    const probe = await watchDetailsOpening(page);
    try {
      driver.click?.({ isTrusted: true, timeStamp: CLICK });
      driver.frame?.();
      history.removeAttribute("aria-busy");
      history.innerHTML =
        state === "failed"
          ? '<p role="alert">The history could not be read.</p>'
          : state === "loading"
            ? "<p>Loading history…</p>"
            : "";
      driver.frame?.();
      const sampled = await probe.evaluate((watch) => watch.read());
      expect(sampled.frames.map((sample) => sample.historyDrawn)).toEqual([false, false]);
      expect(judgeDetailsOpening(sampled, new Set()).errors).toEqual([
        "Details never drew its history's entries",
      ]);
      if (state === "failed") expect(history.textContent).toBe("The history could not be read.");
      const entry = window.document.createElement("li");
      entry.setAttribute("data-history-entry", "event:1");
      history.replaceChildren(entry);
      driver.frame?.();
      expect(await probe.evaluate((watch) => watch.drawn(0))).toBe(true);
      const drawn = await probe.evaluate((watch) => watch.read());
      expect(drawn.frames.at(-1)?.historyDrawn).toBe(true);
    } finally {
      await probe.evaluate((watch) => watch.stop());
      await window.happyDOM.close();
    }
  }
);
