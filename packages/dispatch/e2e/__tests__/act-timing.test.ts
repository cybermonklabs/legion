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
  let now = 90;
  const pendingFetches: {
    readonly path: string;
    readonly startTime: number;
    readonly resolve: (response: Response) => void;
  }[] = [];
  const resource = (path: string, startTime: number, responseEnd: number) =>
    delivered.get("resource")?.([
      { entryType: "resource", name: `http://test.invalid${path}`, startTime, responseEnd },
    ]);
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
    fetch: (input: RequestInfo | URL) => {
      const address =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(address, "http://test.invalid");
      const { promise, resolve } = Promise.withResolvers<Response>();
      pendingFetches.push({
        path: `${url.pathname}${url.search}`,
        startTime: now,
        resolve,
      });
      return promise;
    },
    Element: page.Element,
    HTMLElement: page.HTMLElement,
    location: { href: "http://test.invalid/" },
    MutationObserver: page.MutationObserver,
    PerformanceObserver: RecordingObserver,
    performance: { now: () => now, setResourceTimingBufferSize: () => {} },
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
    fetch: (path: string, at: number, init?: RequestInit) => {
      now = at;
      const response = scope.fetch(path, init);
      const pending = pendingFetches.pop();
      if (pending === undefined) throw new Error("The fetch was not sent");
      return {
        response,
        answer: (responseEnd: number, body: Response) => {
          now = responseEnd;
          pending.resolve(body);
          resource(pending.path, pending.startTime, responseEnd);
        },
      };
    },
    resource,
    paint: (token: string, renderTime: number, element?: Element | null) =>
      delivered.get("element")?.([
        { entryType: "element", identifier: token, renderTime, element },
      ]),
    now: (at: number) => {
      now = at;
    },
    trustedPress: (target: Element, at: number) => {
      now = at;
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

interface StrictTimingPage {
  readonly document: IsolatedWindow["document"];
  readonly instrument: NonNullable<Window["__dispatchActTiming"]>;
  paint(token: string, renderTime: number, element?: Element | null): void;
}

describe("strict Details element provenance", () => {
  const strictArm = (): ActArm => ({
    input: "button",
    scope: "main",
    reads: [],
    paints: [
      {
        mode: "element",
        elementProvenance: "inserted-after-click",
        selector: "[data-owner]",
        text: "Answer words",
        reads: [],
      },
    ],
  });
  const verdict = (page: StrictTimingPage) =>
    judgeActTiming(page.instrument.read(), 200, { contentOnly: true });
  const owner = (page: StrictTimingPage) => {
    const element = page.document.querySelector("[data-owner]");
    if (element === null) throw new Error("The owning span was not inserted");
    return element as unknown as Element;
  };
  const emit = (page: StrictTimingPage, element: Element, nativeElement = element) => {
    const token = element.getAttribute("elementtiming");
    if (token === null) throw new Error("The element was not annotated before paint");
    page.paint(token, 175, nativeElement);
  };

  test("a newly inserted owning span with its own native identity and words is accepted", async () => {
    const page = isolatedPage();
    try {
      armAndPress(page, strictArm());
      page.now(110);
      page.document
        .querySelector("main")
        ?.insertAdjacentHTML("beforeend", "<span data-owner><a>Answer words</a></span>");
      await page.mutated();
      const span = owner(page);
      expect(span.querySelector("a")?.getAttribute("elementtiming")).toBeNull();
      const waited = page.instrument.painted(1_000);
      emit(page, span);
      expect(await waited).toBe(true);
      expect(verdict(page)).toMatchObject({
        pass: true,
        rows: [{ mode: "element", at: 175, from: "act", ms: 75 }],
      });
      expect(page.instrument.read().paints[0]?.element).toMatchObject({
        insertedAfterClick: true,
        insertedAt: 110,
        registeredAt: 110,
        textContent: "Answer words",
      });
    } finally {
      await page.close();
    }
  });

  test.each(["prepress", "reinserted", "before-click-delivery"] as const)(
    "a %s block earns no credit after the press",
    async (kind) => {
      const page = isolatedPage();
      try {
        page.document.body.innerHTML = "<main><button>Open</button></main>";
        page.instrument.arm(strictArm());
        page.now(95);
        page.document
          .querySelector("main")
          ?.insertAdjacentHTML("beforeend", "<span data-owner>Answer words</span>");
        const retained = page.document.querySelector("[data-owner]");
        if (retained === null) throw new Error("The owning span was not inserted");
        const span = owner(page);
        if (kind !== "before-click-delivery") await page.mutated();
        if (kind === "reinserted") retained.remove();
        const button = page.document.querySelector("button");
        if (button === null) throw new Error("No Details control");
        page.trustedPress(button as unknown as Element, 100);
        page.now(110);
        if (kind === "reinserted") page.document.querySelector("main")?.append(retained);
        await page.mutated();
        if (kind === "before-click-delivery") {
          // Capture drained the prepress insertion without registering a native-paint token.
          // Missing registration is failing evidence; do not manufacture an entry for it.
          expect(span.getAttribute("elementtiming")).toBeNull();
          const snapshot = page.instrument.read();
          expect(snapshot.content[0]).toMatchObject({ present: true, tokens: [] });
          expect(snapshot.paints).toEqual([]);
        } else {
          emit(page, span);
          expect(page.instrument.read().paints[0]?.element?.insertedAfterClick).toBe(false);
        }
        expect(verdict(page).pass).toBe(false);
        expect(verdict(page).rows).toEqual([]);
      } finally {
        await page.close();
      }
    }
  );

  test.each([
    "wrong-element",
    "missing-element",
    "missing-entry",
    "wrong-text",
    "prepress-render",
    "before-registration",
  ] as const)("%s cannot supply a strict owning span's native paint", async (kind) => {
    const page = isolatedPage();
    try {
      armAndPress(page, strictArm());
      page.now(110);
      page.document
        .querySelector("main")
        ?.insertAdjacentHTML("beforeend", "<span data-owner><a>Answer words</a></span>");
      await page.mutated();
      const span = owner(page);
      const token = span.getAttribute("elementtiming");
      if (token === null) throw new Error("No owning-span token");
      if (kind === "wrong-text") span.textContent = "Other words";
      if (kind === "wrong-element") page.paint(token, 175, span.querySelector("a"));
      else if (kind === "missing-element") page.paint(token, 175);
      else if (kind === "prepress-render") page.paint(token, 99, span);
      else if (kind === "before-registration") page.paint(token, 105, span);
      else if (kind !== "missing-entry") emit(page, span);
      // A later selector/text match is not retroactive native evidence.
      if (kind === "wrong-text") span.textContent = "Answer words";
      expect(verdict(page).pass).toBe(false);
      expect(verdict(page).rows).toEqual([]);
      const waited = page.instrument.painted(1);
      page.elapse(1);
      expect(await waited).toBe(false);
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

const BODIES = "/api/v1/issues/CORE-1/handoffs/bodies";
const BATCH = `${BODIES}?ids=implement%2Cplan`;

/** Declarations are fixed independently of the eventual request's membership and order. */
function batchReading(change: Partial<ActSnapshot> = {}): ActSnapshot {
  const paints: ActPaint[] = [
    {
      id: "plan:phase",
      selector: '[data-id="plan"] [data-field="phase"]',
      text: "plan",
      reads: [],
      mode: "element",
      batch: { rule: "bodies", member: "plan" },
    },
    {
      id: "plan:schema",
      selector: '[data-id="plan"] [data-field="schema"]',
      text: "1",
      reads: [],
      mode: "element",
      batch: { rule: "bodies", member: "plan" },
    },
    {
      id: "implement:phase",
      selector: '[data-id="implement"] [data-field="phase"]',
      text: "implement",
      reads: [],
      mode: "element",
      batch: { rule: "bodies", member: "implement" },
    },
    {
      id: "implement:schema",
      selector: '[data-id="implement"] [data-field="schema"]',
      text: "1",
      reads: [],
      mode: "element",
      batch: { rule: "bodies", member: "implement" },
    },
    {
      id: "implement:summary",
      selector: '[data-id="implement"] [data-field="summary"]',
      text: "The page on today's data.",
      reads: [],
      mode: "element",
      batch: { rule: "bodies", member: "implement" },
    },
  ];
  return reading({
    resources: [{ path: BATCH, startTime: 110, responseEnd: 150 }],
    paints: paints.map((_paint, index) => ({ token: `body-${index}`, renderTime: 175 })),
    content: paints.map((paint, index) => ({
      text: paint.text,
      present: true,
      tokens: [`body-${index}`],
    })),
    required: {
      input: "button",
      scope: "main",
      reads: [],
      paints,
      batches: [{ id: "bodies", pathname: BODIES, members: ["plan", "implement"] }],
    },
    ...change,
  });
}

describe("predeclared conditional batch ownership", () => {
  test("the actual ordered full batch binds every field without changing its declared target", () => {
    const seen = batchReading();
    const verdict = judgeActTiming(seen);
    expect(verdict.pass).toBe(true);
    expect(verdict.rows).toHaveLength(5);
    expect(verdict.bindings).toMatchObject([
      {
        rule: "bodies",
        status: "triggered",
        paths: [BATCH],
        occurrences: [{ members: ["implement", "plan"], responseEnd: 150 }],
      },
    ]);
    expect(verdict.rows.every((row) => row.mode === "element" && row.ms === 25)).toBe(true);
  });

  test("an absent request is not triggered, not exercised body-paint evidence", () => {
    const verdict = judgeActTiming(batchReading({ resources: [], paints: [], content: [] }));
    expect(verdict.rows).toEqual([]);
    expect(verdict.bindings).toEqual([
      {
        rule: "bodies",
        status: "not triggered",
        paths: [],
        occurrences: [],
      },
    ]);
  });

  test("a recorded pending request activates its fields and fails its absent answer", () => {
    const verdict = judgeActTiming(
      batchReading({
        startedReads: [{ path: BATCH, startTime: 110 }],
        resources: [],
      })
    );
    expect(verdict.pass).toBe(false);
    expect(verdict.bindings?.[0]?.status).toBe("triggered");
    expect(verdict.errors).toContain(`Batch request has no completed answer: ${BATCH}`);
    expect(verdict.errors).toContain("Required content has no completed answer: plan");
  });

  test.each([
    `${BODIES}?ids=unknown`,
    `${BODIES}?ids=plan%2Cplan`,
    `${BODIES}?ids=plan&ids=implement`,
    `${BODIES}?ids=plan&other=1`,
  ])("unknown or malformed ownership cannot pass: %s", (path) => {
    expect(
      judgeActTiming(
        batchReading({
          resources: [{ path, startTime: 110, responseEnd: 150 }],
        })
      ).pass
    ).toBe(false);
  });

  test("repeating a URL or moving an ID to another batch cannot excuse the occurrence", () => {
    for (const path of [BATCH, `${BODIES}?ids=plan`]) {
      const verdict = judgeActTiming(
        batchReading({
          resources: [
            { path: BATCH, startTime: 110, responseEnd: 150 },
            { path, startTime: 301, responseEnd: 320 },
          ],
        })
      );
      expect(verdict.pass).toBe(false);
      expect(verdict.errors).toContain(`Repeated batch member for bodies: ${path}`);
      expect(verdict.errors).toContain(`act→request ${path}: 201 ms > 200 ms`);
    }
  });

  test("no body field borrows a header or another field's correct-looking paint", () => {
    const seen = batchReading();
    for (const token of ["header", "body-1"]) {
      const verdict = judgeActTiming({
        ...seen,
        paints: seen.paints.map((entry, index) => (index === 0 ? { ...entry, token } : entry)),
      });
      expect(verdict.pass).toBe(false);
      expect(verdict.rows).toHaveLength(4);
    }
    expect(judgeActTiming({ ...seen, paints: seen.paints.slice(0, -1) }).pass).toBe(false);
  });

  test.each([200, 201])("body paint keeps its absolute answer bound: %s", (delay) => {
    const seen = batchReading();
    expect(
      judgeActTiming({
        ...seen,
        paints: seen.paints.map((entry) => ({ ...entry, renderTime: 150 + delay })),
      }).pass
    ).toBe(delay === 200);
  });

  test("ambiguous rules fail instead of choosing the one whose content painted", () => {
    const seen = batchReading();
    const batches = seen.required.batches;
    if (batches === undefined) throw new Error("The batch rules were not declared");
    expect(
      judgeActTiming({
        ...seen,
        required: {
          ...seen.required,
          batches: [...batches, { id: "other", pathname: BODIES, members: ["plan"] }],
        },
      }).pass
    ).toBe(false);
  });

  test("a held dependency needs provenance and a new element still needs post-act paint", () => {
    const seen = reading();
    const held = {
      path: "/required",
      startTime: 20,
      responseEnd: 50,
      provenance: "prepress GET response 0, status 200",
    };
    const snapshot = {
      ...seen,
      resources: [],
      required: { ...seen.required, heldReads: [held] },
      paints: [{ token: "actual-row", renderTime: 125 }],
    };
    expect(judgeActTiming(snapshot)).toMatchObject({
      pass: true,
      rows: [{ from: "act", ms: 25, mode: "element" }],
    });
    expect(
      judgeActTiming({ ...snapshot, paints: [{ token: "actual-row", renderTime: 75 }] }).pass
    ).toBe(false);
    expect(
      judgeActTiming({
        ...snapshot,
        required: { ...snapshot.required, heldReads: [{ ...held, provenance: "" }] },
      }).pass
    ).toBe(false);
    const caused = judgeActTiming({
      ...snapshot,
      resources: [{ path: "/required", startTime: 301, responseEnd: 320 }],
      paints: [{ token: "actual-row", renderTime: 325 }],
    });
    expect(caused.errors).toContain("act→request /required: 201 ms > 200 ms");
  });
});

test("a conditional body waits for the wrapped GET's answer and its own paint without leaking sends across arms", async () => {
  const page = isolatedPage();
  try {
    const { instrument } = page;
    const path = `${BODIES}?ids=plan`;
    const arm: ActArm = {
      input: "button",
      scope: "main",
      reads: [],
      paints: [
        {
          id: "plan:summary",
          mode: "element",
          selector: '[data-row="plan"]',
          text: "Plan body words",
          reads: [],
          batch: { rule: "bodies", member: "plan" },
        },
      ],
      batches: [{ id: "bodies", pathname: BODIES, members: ["plan"] }],
    };
    armAndPress(page, arm);
    page.fetch("/unrelated?ids=plan", 105);
    page.fetch(path, 106, { method: "POST" });
    expect(await answerOf(instrument.painted(15_000))).toBe(true);
    expect(judgeActTiming(instrument.read())).toMatchObject({
      pass: true,
      rows: [],
      bindings: [{ rule: "bodies", status: "not triggered", paths: [], occurrences: [] }],
    });

    const request = page.fetch(path, 110);
    const waited = instrument.painted(15_000);
    // A send activates the body before Resource Timing can report its answer.
    expect(await answerOf(waited)).toBe(unanswered);
    const pending = judgeActTiming(instrument.read());
    expect(pending.pass).toBe(false);
    expect(pending.bindings).toMatchObject([
      {
        rule: "bodies",
        status: "triggered",
        paths: [path],
        occurrences: [{ path, members: ["plan"], startTime: 110, responseEnd: 0 }],
      },
    ]);
    expect(pending.errors).toContain(`Batch request has no completed answer: ${path}`);

    request.answer(150, new Response('<p data-row="plan">Plan body words</p>'));
    expect(await answerOf(waited)).toBe(unanswered);
    const main = page.document.querySelector("main");
    if (main === null) throw new Error("The content scope was not drawn");
    main.insertAdjacentHTML("beforeend", await (await request.response).text());
    await page.mutated();
    const token = main.querySelector('[data-row="plan"]')?.getAttribute("elementtiming");
    if (token === undefined || token === null)
      throw new Error("The conditional body was not registered");
    expect(await answerOf(waited)).toBe(unanswered);
    page.paint("dispatch-act-1-unregistered", 175);
    expect(await answerOf(waited)).toBe(unanswered);
    page.paint(token, 175);
    expect(await answerOf(waited)).toBe(true);
    expect(judgeActTiming(instrument.read())).toMatchObject({
      pass: true,
      errors: [],
      rows: [{ text: "Plan body words", from: "answer", mode: "element", at: 175, ms: 25 }],
      bindings: [
        {
          rule: "bodies",
          status: "triggered",
          paths: [path],
          occurrences: [{ path, members: ["plan"], startTime: 110, responseEnd: 150 }],
        },
      ],
    });

    instrument.arm(arm);
    const button = main.querySelector("button");
    if (button === null) throw new Error("The control was not drawn");
    page.trustedPress(button as unknown as Element, 200);
    // With no new GET, the old send must not require this arm's body or paint.
    expect(await answerOf(instrument.painted(15_000))).toBe(true);
    expect(judgeActTiming(instrument.read())).toMatchObject({
      pass: true,
      rows: [],
      bindings: [{ rule: "bodies", status: "not triggered", paths: [], occurrences: [] }],
    });
  } finally {
    await page.close();
  }
});
