import { describe, expect, test } from "bun:test";
import { Window as IsolatedWindow } from "happy-dom";

import {
  type ActArm,
  type ActPaint,
  type ActSnapshot,
  installActTiming,
  judgeActTiming,
} from "../act-timing";

function reading(change: Partial<ActSnapshot> = {}): ActSnapshot {
  return {
    supported: ["event", "element", "resource"],
    armedAt: 90,
    input: [
      { name: "pointerdown", at: 100 },
      { name: "click", at: 101 },
    ],
    events: [{ name: "click", startTime: 101, duration: 24, interactionId: 7 }],
    resources: [{ path: "/required", startTime: 110, responseEnd: 150 }],
    paints: [{ token: "actual-row", renderTime: 175 }],
    frames: [],
    required: {
      input: "button",
      scope: "main",
      reads: ["/required"],
      paints: [
        { mode: "element", selector: "p", text: "The answer's words", reads: ["/required"] },
      ],
    },
    content: [{ text: "The answer's words", present: true, tokens: ["actual-row"] }],
    ...change,
  };
}

function frameReading(change: Partial<ActSnapshot> = {}): ActSnapshot {
  const seen = reading();
  return reading({
    required: {
      ...seen.required,
      paints: seen.required.paints.map((paint) => ({ ...paint, mode: "frame" })),
    },
    paints: [],
    frames: [{ target: 0, at: 175 }],
    ...change,
  });
}

describe("the exact named timing instrument", () => {
  test("uses trusted input, Event Timing, every Resource Timing read and Element Timing renderTime", () => {
    expect(judgeActTiming(reading())).toEqual({
      pass: true,
      errors: [],
      acknowledgment: 25,
      requests: [{ path: "/required", ms: 10, fromEventMs: 10 }],
      rows: [{ text: "The answer's words", at: 175, mode: "element", from: "answer", ms: 25 }],
    });
  });

  test("a supported Event Timing observer may omit a below-threshold trusted act", () => {
    expect(judgeActTiming(reading({ events: [] }))).toMatchObject({
      pass: true,
      acknowledgment: "below 16 ms",
    });
  });

  test("an unavailable event observer is never a below-threshold pass", () => {
    const verdict = judgeActTiming(reading({ supported: ["element", "resource"], events: [] }));
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("Missing event observer support");
  });

  test("missing trusted input fails even when unrelated fast entries exist", () => {
    expect(judgeActTiming(reading({ input: [] })).pass).toBe(false);
  });

  test("a 250 ms handler block fails acknowledgment", () => {
    const verdict = judgeActTiming(
      reading({ events: [{ name: "click", startTime: 101, duration: 256, interactionId: 7 }] })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors.some((error) => error.startsWith("act→acknowledgment"))).toBe(true);
  });

  test("a 250 ms draw delay after the completed answer fails answer-to-rows", () => {
    const verdict = judgeActTiming(reading({ paints: [{ token: "actual-row", renderTime: 400 }] }));
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("answer→rows The answer's words: 250 ms > 200 ms");
  });

  test("a fast unrelated request cannot hide a missing required request", () => {
    const verdict = judgeActTiming(
      reading({ resources: [{ path: "/poll", startTime: 101, responseEnd: 120 }] })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("Required request /required: expected once, found 0");
  });

  test("every required request has its own act-to-request bound", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: { ...seen.required, reads: ["/required", "/late"] },
        resources: [...seen.resources, { path: "/late", startTime: 350, responseEnd: 360 }],
      })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("act→request /late: 250 ms > 200 ms");
  });

  test("chained reads record both clocks after the last parent answer", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: {
          ...seen.required,
          reads: ["/required", "/other"],
          chainedReads: [{ path: "/child", after: ["/required", "/other"] }],
        },
        resources: [
          ...seen.resources,
          { path: "/other", startTime: 120, responseEnd: 160 },
          { path: "/child", startTime: 170, responseEnd: 180 },
        ],
      })
    );
    expect(verdict.pass).toBe(true);
    expect(verdict.requests).toContainEqual({
      path: "/child",
      ms: 70,
      fromEventMs: 70,
      fromParentMs: 10,
    });
  });

  test("a fast parent-to-child clock never excuses a late event-to-request clock", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: {
          ...seen.required,
          reads: ["/required", "/child"],
          chainedReads: [{ path: "/child", after: ["/required"] }],
        },
        resources: [
          { path: "/required", startTime: 110, responseEnd: 340 },
          { path: "/child", startTime: 350, responseEnd: 360 },
        ],
        paints: [{ token: "actual-row", renderTime: 375 }],
      })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toEqual(["act→request /child: 250 ms > 200 ms"]);
    expect(verdict.requests.filter(({ path }) => path === "/child")).toEqual([
      { path: "/child", ms: 250, fromEventMs: 250, fromParentMs: 10 },
    ]);
  });

  test("a chained read at exactly 200 ms from the original input passes", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: {
          ...seen.required,
          chainedReads: [{ path: "/child", after: ["/required"] }],
        },
        resources: [...seen.resources, { path: "/child", startTime: 300, responseEnd: 310 }],
      })
    );
    expect(verdict.pass).toBe(true);
    expect(verdict.requests).toContainEqual({
      path: "/child",
      ms: 200,
      fromEventMs: 200,
      fromParentMs: 150,
    });
  });

  test("a chained read cannot invent a missing parent response clock", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: {
          ...seen.required,
          chainedReads: [{ path: "/required", after: ["/missing"] }],
        },
      })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("Chained request /required has no completed parent answer");
    expect(verdict.requests).toEqual([{ path: "/required", ms: 10, fromEventMs: 10 }]);
  });

  test("verified steps catch-ups do not replace or relax the first act-caused read", () => {
    const steps = "/api/v1/issues/CORE-1/steps";
    const seen = reading();
    const snapshot = reading({
      required: { ...seen.required, reads: [steps], paints: [] },
      resources: [
        { path: steps, startTime: 110, responseEnd: 150 },
        { path: steps, startTime: 2_110, responseEnd: 2_150 },
      ],
      paints: [],
      content: [],
    });
    const options = { allowExtraPaths: [{ path: steps, count: 1 }] };
    expect(judgeActTiming(snapshot).errors).toContain(
      `Required request ${steps}: expected once, found 2`
    );
    expect(judgeActTiming(snapshot, 200, options)).toMatchObject({
      pass: true,
      requests: [
        { path: steps, ms: 10, fromEventMs: 10 },
        { path: steps, ms: 2_010, fromEventMs: 2_010 },
      ],
    });
    expect(
      judgeActTiming(
        {
          ...snapshot,
          resources: [{ path: steps, startTime: 350, responseEnd: 360 }, snapshot.resources[1]],
        },
        200,
        options
      ).errors
    ).toContain(`act→request ${steps}: 250 ms > 200 ms`);
    expect(
      judgeActTiming(
        {
          ...snapshot,
          resources: [...snapshot.resources, { path: steps, startTime: 2_200, responseEnd: 2_250 }],
        },
        200,
        options
      ).errors
    ).toContain(`Required request ${steps}: expected 2, found 3`);
    expect(
      judgeActTiming({ ...snapshot, resources: [snapshot.resources[1]] }, 200, options).pass
    ).toBe(false);
  });

  test("an extra-path allowance cannot exempt any route other than steps", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        resources: [...seen.resources, { path: "/required", startTime: 2_110, responseEnd: 2_150 }],
      }),
      200,
      { allowExtraPaths: [{ path: "/required", count: 1 }] }
    );
    expect(verdict.errors).toContain("Required request /required: expected once, found 2");
    expect(verdict.errors).toContain("act→request /required: 2010 ms > 200 ms");
  });

  test("missing, zero, unregistered placeholder and pre-answer paints all fail", () => {
    for (const paints of [
      [],
      [{ token: "actual-row", renderTime: 0 }],
      [{ token: "placeholder-row", renderTime: 175 }],
      [{ token: "actual-row", renderTime: 140 }],
    ]) {
      const verdict = judgeActTiming(reading({ paints }));
      expect(verdict.pass).toBe(false);
      expect(
        verdict.errors.some((error) => error.startsWith("No actual post-answer Element Timing"))
      ).toBe(true);
    }
  });

  test("a painted row from another scope cannot stand in for the required content", () => {
    expect(
      judgeActTiming(reading({ paints: [{ token: "shell-poll", renderTime: 175 }] })).pass
    ).toBe(false);
  });

  test("all required content must draw, not just the first row", () => {
    const seen = reading();
    const verdict = judgeActTiming(
      reading({
        required: {
          ...seen.required,
          paints: [
            ...seen.required.paints,
            { mode: "element", selector: "li", text: "Missing second row", reads: ["/required"] },
          ],
        },
      })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("Required content not drawn: li: Missing second row");
  });

  test("cache acts do not manufacture an answer timestamp or a paint interval", () => {
    const verdict = judgeActTiming(
      reading({
        resources: [],
        paints: [],
        required: {
          input: "button",
          scope: "main",
          reads: [],
          paints: [{ mode: "held", selector: "p", text: "The answer's words", reads: [] }],
        },
      })
    );
    expect(verdict).toMatchObject({ pass: true, requests: [], rows: [] });
  });

  test("declared frame mode uses its recorded frame without requiring a new element paint", () => {
    expect(judgeActTiming(frameReading())).toMatchObject({
      pass: true,
      rows: [{ text: "The answer's words", at: 175, mode: "frame", ms: 25 }],
    });
  });

  test("an element target never falls back to an available frame", () => {
    const verdict = judgeActTiming(reading({ paints: [], frames: [{ target: 0, at: 175 }] }));
    expect(verdict.pass).toBe(false);
    expect(
      verdict.errors.some((error) => error.startsWith("No actual post-answer Element Timing"))
    ).toBe(true);
  });

  test("a frame target never falls back to an available element entry", () => {
    const verdict = judgeActTiming(frameReading({ frames: [], paints: reading().paints }));
    expect(verdict.pass).toBe(false);
    expect(verdict.errors.some((error) => error.startsWith("No post-answer frame"))).toBe(true);
  });

  test("a 250 ms withheld-name frame fails answer-to-rows", () => {
    const verdict = judgeActTiming(frameReading({ frames: [{ target: 0, at: 400 }] }));
    expect(verdict.pass).toBe(false);
    expect(verdict.errors).toContain("answer→rows The answer's words: 250 ms > 200 ms");
  });

  test("a pre-answer frame cannot satisfy declared frame mode", () => {
    expect(judgeActTiming(frameReading({ frames: [{ target: 0, at: 140 }] })).pass).toBe(false);
  });

  test("frame mode still requires every expected answer name in the DOM", () => {
    expect(
      judgeActTiming(
        frameReading({ content: [{ text: "The answer's words", present: false, tokens: [] }] })
      ).pass
    ).toBe(false);
  });

  test("a newly inserted held body requires Element Timing from the act, not an invented answer", () => {
    const seen = reading();
    const snapshot = reading({
      required: {
        ...seen.required,
        reads: [],
        paints: seen.required.paints.map((paint) => ({ ...paint, reads: [] })),
      },
      resources: [],
    });
    expect(judgeActTiming(snapshot)).toMatchObject({
      pass: true,
      rows: [{ from: "act", mode: "element", at: 175, ms: 75 }],
    });
    expect(judgeActTiming({ ...snapshot, paints: [] }).pass).toBe(false);
  });
});

/** An isolated DOM page for the page-side instrument: real MutationObserver and DOM matching,
 *  with the observers, listeners, animation frames and timers the test drives itself. */
function isolatedPage() {
  const page = new IsolatedWindow();
  // The browser's own visibility check, which the isolated DOM does not lay out.
  page.HTMLElement.prototype.checkVisibility = () => true;
  const delivered = new Map<string, (entries: readonly object[]) => void>();
  class RecordingObserver {
    static readonly supportedEntryTypes = ["event", "element", "resource"];
    readonly #callback: (list: { getEntries(): readonly object[] }) => void;
    constructor(callback: (list: { getEntries(): readonly object[] }) => void) {
      this.#callback = callback;
    }
    observe({ type }: { type: string }): void {
      delivered.set(type, (entries) => this.#callback({ getEntries: () => entries }));
    }
    takeRecords(): PerformanceEntryList {
      return [];
    }
  }
  const listeners: ((event: object) => void)[] = [];
  let nextFrame: ((at: number) => void) | undefined;
  /** Each pending timer, due at a time of the test's own clock, which `elapse` moves. */
  const timers = new Map<number, { readonly due: number; readonly callback: () => void }>();
  let clock = 0;
  let nextTimer = 1;
  const scope = {
    addEventListener: (_name: string, listener: (event: object) => void) => {
      listeners.push(listener);
    },
    cancelAnimationFrame: () => {
      nextFrame = undefined;
    },
    clearTimeout: (handle: number) => {
      timers.delete(handle);
    },
    document: page.document,
    Element: page.Element,
    HTMLElement: page.HTMLElement,
    MutationObserver: page.MutationObserver,
    PerformanceObserver: RecordingObserver,
    performance: { now: () => 90, setResourceTimingBufferSize: () => {} },
    requestAnimationFrame: (callback: (at: number) => void) => {
      nextFrame = callback;
      return 1;
    },
    setTimeout: (callback: () => void, ms: number) => {
      const handle = nextTimer++;
      timers.set(handle, { due: clock + ms, callback });
      return handle;
    },
  } as unknown as Window & typeof globalThis;
  installActTiming(scope);
  const instrument = scope.__dispatchActTiming;
  if (instrument === undefined) throw new Error("The instrument was not installed");
  return {
    document: page.document,
    instrument,
    close: () => page.happyDOM.close(),
    mutated: () => page.happyDOM.waitUntilComplete(),
    resource: (path: string, startTime: number, responseEnd: number) =>
      delivered.get("resource")?.([
        { entryType: "resource", name: `http://test.invalid${path}`, startTime, responseEnd },
      ]),
    paint: (token: string, renderTime: number) =>
      delivered.get("element")?.([{ entryType: "element", identifier: token, renderTime }]),
    trustedPress: (target: Element, at: number) => {
      for (const listener of listeners) listener({ isTrusted: true, target, timeStamp: at });
    },
    frame: (at: number) => {
      const callback = nextFrame;
      nextFrame = undefined;
      callback?.(at);
    },
    elapse: (ms: number) => {
      clock += ms;
      for (const [handle, timer] of [...timers]) {
        if (timer.due > clock) continue;
        timers.delete(handle);
        timer.callback();
      }
    },
  };
}

describe("the page instrument's registration boundary", () => {
  test("a token counts for a target only when its words were present at annotation", async () => {
    const page = isolatedPage();
    try {
      const { document, instrument } = page;
      document.body.innerHTML =
        '<main><p data-row="placeholder">Loading</p><p data-row="other">Other words</p></main>';
      instrument.arm({
        input: "button",
        scope: "main",
        reads: [],
        paints: [
          { mode: "element", selector: "[data-row]", text: "Answer words", reads: [] },
          { mode: "element", selector: "[data-row]", text: "Other words", reads: [] },
        ],
      });
      const row = (name: string) => document.querySelector(`[data-row="${name}"]`);
      const placeholder = row("placeholder");
      const other = row("other");
      if (placeholder === null || other === null) throw new Error("The rows were not drawn");
      // A placeholder target that becomes matching later, and another target's earlier token
      // whose element later holds this target's words, are both outside this target.
      placeholder.textContent = "Answer words";
      other.textContent = "Other words and Answer words";
      document
        .querySelector("main")
        ?.insertAdjacentHTML("beforeend", '<p data-row="fresh">Answer words</p>');
      await page.mutated();
      const fresh = row("fresh");
      expect(placeholder.getAttribute("elementtiming")).toBeNull();
      expect(other.getAttribute("elementtiming")).toBe("dispatch-act-1-0");
      expect(fresh?.getAttribute("elementtiming")).toBe("dispatch-act-1-1");
      expect(page.instrument.read().content.map(({ tokens }) => tokens)).toEqual([
        ["dispatch-act-1-1"],
        ["dispatch-act-1-0"],
      ]);
    } finally {
      await page.close();
    }
  });

  test("frame groups keep the first complete frame of their own answer", async () => {
    const page = isolatedPage();
    try {
      const { document, instrument } = page;
      document.body.innerHTML = "<main><button>Open</button></main>";
      const arm: ActArm = {
        input: "button",
        scope: "main",
        reads: ["/messages", "/asks"],
        paints: [
          { mode: "frame", selector: "[data-row]", text: "Message words", reads: ["/messages"] },
          { mode: "frame", selector: "[data-row]", text: "Ask one", reads: ["/asks"] },
          { mode: "frame", selector: "[data-row]", text: "Ask two", reads: ["/asks", "/asks"] },
        ],
      };
      instrument.arm(arm);
      const button = document.querySelector("button");
      if (button === null) throw new Error("The control was not drawn");
      page.trustedPress(button as unknown as Element, 100);
      page.resource("/messages", 110, 150);
      page.resource("/asks", 120, 300);
      const main = document.querySelector("main");
      main?.insertAdjacentHTML("beforeend", '<p data-row="message">Message words</p>');
      page.frame(160);
      main?.insertAdjacentHTML("beforeend", '<p data-row="ask-one">Ask one</p>');
      // One name of the asks answer is not enough for its group, even after that answer.
      page.frame(320);
      main?.insertAdjacentHTML("beforeend", '<p data-row="ask-two">Ask two</p>');
      page.frame(340);
      page.frame(360);
      expect(instrument.read().frames).toEqual([
        { target: 0, at: 160 },
        { target: 1, at: 340 },
        { target: 2, at: 340 },
      ]);
    } finally {
      await page.close();
    }
  });
});

const unanswered = Symbol("unanswered");

/** A wait's answer so far, read without waiting for it: a wait already resolved wins the race
 *  against the marker queued after it, and one still pending loses to it. */
function answerOf(wait: Promise<boolean>): Promise<boolean | typeof unanswered> {
  return Promise.race([wait, Promise.resolve(unanswered)]);
}

/** One target of `mode` that the `/answer` read draws. */
function answerArm(mode: "element" | "frame"): ActArm {
  return {
    input: "button",
    scope: "main",
    reads: ["/answer"],
    paints: [{ mode, selector: "[data-row]", text: "Answer words", reads: ["/answer"] }],
  };
}

/** Draws the control, arms `arm` and presses the control at 100. */
function armAndPress(page: ReturnType<typeof isolatedPage>, arm: ActArm): void {
  page.document.body.innerHTML = "<main><button>Open</button></main>";
  page.instrument.arm(arm);
  const button = page.document.querySelector("button");
  if (button === null) throw new Error("The control was not drawn");
  page.trustedPress(button as unknown as Element, 100);
}

describe("the page instrument's wait for the act's drawn targets", () => {
  test("an element target's wait ends on a registered token's paint after its answer, not on an earlier paint or another token", async () => {
    const page = isolatedPage();
    try {
      armAndPress(page, answerArm("element"));
      page.document
        .querySelector("main")
        ?.insertAdjacentHTML("beforeend", '<p data-row="answer">Answer words</p>');
      await page.mutated();
      const token = "dispatch-act-1-0";
      expect(
        page.document.querySelector('[data-row="answer"]')?.getAttribute("elementtiming")
      ).toBe(token);
      const waited = page.instrument.painted(15_000);
      // A paint earlier than the answer is no evidence of it, before the answer arrives or after.
      page.paint(token, 140);
      expect(await answerOf(waited)).toBe(unanswered);
      page.resource("/answer", 110, 150);
      expect(await answerOf(waited)).toBe(unanswered);
      // A token no target registered is no evidence for this one.
      page.paint("dispatch-act-1-9", 175);
      expect(await answerOf(waited)).toBe(unanswered);
      page.paint(token, 175);
      expect(await answerOf(waited)).toBe(true);
    } finally {
      await page.close();
    }
  });

  test("a frame target's wait ends on the frame recorded for it", async () => {
    const page = isolatedPage();
    try {
      armAndPress(page, answerArm("frame"));
      const waited = page.instrument.painted(15_000);
      page.document
        .querySelector("main")
        ?.insertAdjacentHTML("beforeend", '<p data-row="answer">Answer words</p>');
      // A frame before the answer records nothing for the target.
      page.frame(140);
      expect(await answerOf(waited)).toBe(unanswered);
      page.resource("/answer", 110, 150);
      page.frame(160);
      expect(await answerOf(waited)).toBe(true);
      expect(page.instrument.read().frames).toEqual([{ target: 0, at: 160 }]);
    } finally {
      await page.close();
    }
  });

  test("a wait on held content alone, or on no content, ends at once", async () => {
    const page = isolatedPage();
    try {
      const held: ActPaint = { mode: "held", selector: "p", text: "Held words", reads: [] };
      page.document.body.innerHTML = "<main><p>Held words</p></main>";
      for (const paints of [[held], []]) {
        page.instrument.arm({ input: "button", scope: "main", reads: [], paints });
        expect(await answerOf(page.instrument.painted(15_000))).toBe(true);
      }
    } finally {
      await page.close();
    }
  });

  test("a wait whose timeout passes first ends false", async () => {
    const page = isolatedPage();
    try {
      armAndPress(page, answerArm("element"));
      const waited = page.instrument.painted(15_000);
      page.elapse(14_999);
      expect(await answerOf(waited)).toBe(unanswered);
      page.elapse(1);
      expect(await answerOf(waited)).toBe(false);
    } finally {
      await page.close();
    }
  });

  test("a new arm ends the earlier arm's wait false and leaves its own waiting", async () => {
    const page = isolatedPage();
    try {
      armAndPress(page, answerArm("element"));
      const earlier = page.instrument.painted(15_000);
      page.instrument.arm(answerArm("element"));
      expect(await answerOf(earlier)).toBe(false);
      expect(await answerOf(page.instrument.painted(15_000))).toBe(unanswered);
    } finally {
      await page.close();
    }
  });
});
