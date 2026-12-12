import { expect, test } from "bun:test";
import { runInNewContext } from "node:vm";
import type { JSHandle, Page } from "@playwright/test";
import { Window as IsolatedWindow } from "happy-dom";

import { installScheduledReadTracker } from "../act-read-attribution";
import { installActTiming } from "../act-timing";
import type { WholeIssueSeed } from "../issue-layout-seed";
import {
  type DetailsDeclaration,
  type DetailsRecord,
  type DetailsResource,
  judgeDetailsOpening,
  watchDetailsOpening,
} from "../issue-page-details-ack";
import { declareDetailsOpening, detailsBodyErrors } from "../issue-page-details-declarations";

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
  const arm = {
    input: "button",
    scope: "aside",
    reads: resources.map(({ path }) => path),
    paints: resources.map((read, index) => ({
      id: `history:${index}`,
      mode: "element" as const,
      selector: `[data-row="${index}"]`,
      text: `Answer ${index}`,
      reads: [read.path],
    })),
  };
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
    declaration: { arm, stepsPath: STEPS },
    targets: [],
    timing: {
      armedAt: CLICK - 100,
      supported: ["event", "element", "resource"],
      input: [{ name: "click", at: CLICK }],
      events: [],
      resources,
      required: arm,
      frames: [],
      paints: resources.map((read, index) => ({
        token: `row-${index}`,
        renderTime: read.responseEnd + 1,
      })),
      content: resources.map((_read, index) => ({
        text: `Answer ${index}`,
        present: true,
        tokens: [`row-${index}`],
      })),
    },
    scheduled: {
      actStartedAt: CLICK,
      establishedGroupIds: [],
      fetches: resources.map((read, order) => ({
        at: read.startTime,
        returnedAt: read.startTime,
        order,
        path: read.path,
        method: "GET",
        duringAct: true,
        timerId: null,
        stack: "Details press",
      })),
      groups: [
        {
          id: 1,
          callbackId: 1,
          turn: 1,
          timerIds: [1, 2, 3, 4, 5, 6],
          finalized: true,
          producer: "history-catch-up",
        },
      ],
      timers: [2_000, 5_000, 15_000, 45_000, 120_000, 300_000].map((delayMs, index) => ({
        id: index + 1,
        callbackId: 1,
        groupId: 1,
        delayMs,
        scheduledAt: CLICK,
        scheduledBeforeAct: false,
        scheduledStack: "useCatchUp",
        firedAt: null,
        clearedAt: null,
        clearedOrder: null,
      })),
    },
  };
}

async function judgeProbe(
  probe: JSHandle<{ read(): DetailsRecord }>,
  sample: DetailsRecord,
  reads: readonly DetailsResource[] = sample.resources
) {
  return judgeDetailsOpening(
    {
      ...sample,
      resources: reads,
      timing: { ...sample.timing, resources: reads },
      scheduled: await probe.evaluate((watch) => watch.read().scheduled),
    },
    new Set()
  );
}

/** The real page instruments and serialized watch, with native callbacks driven by the row. */
function isolatedOpening(supplied?: DetailsDeclaration) {
  const window = new IsolatedWindow({ url: "http://test.invalid" });
  window.HTMLElement.prototype.checkVisibility = () => true;
  const button = window.document.createElement("button");
  button.textContent = "Details";
  const history = window.document.createElement("section");
  history.dataset.testid = "issue-history";
  history.setAttribute("aria-busy", "true");
  const drawer = window.document.createElement("aside");
  drawer.dataset.testid = "desktop-margin-shell";
  drawer.append(history);
  window.document.body.append(button, drawer);
  let now = CLICK - 100;
  let nextHandle = 1;
  let nextFrame: ((at: number) => void) | undefined;
  const listeners: { readonly type: string; readonly listener: (event: object) => void }[] = [];
  const callbacks = new Map<number, () => void>();
  const microtasks: (() => void)[] = [];
  const deliveries = new Map<string, Set<(entries: PerformanceEntry[]) => void>>();
  class Observer {
    static readonly supportedEntryTypes = ["event", "element", "resource"];
    readonly #callback: (list: { getEntries(): PerformanceEntry[] }) => void;
    #type: string | undefined;
    readonly #deliver = (entries: PerformanceEntry[]) =>
      this.#callback({ getEntries: () => entries });
    constructor(callback: (list: { getEntries(): PerformanceEntry[] }) => void) {
      this.#callback = callback;
    }
    observe({ type }: { type: string }) {
      this.#type = type;
      const callbacks = deliveries.get(type) ?? new Set<(entries: PerformanceEntry[]) => void>();
      callbacks.add(this.#deliver);
      deliveries.set(type, callbacks);
    }
    disconnect() {
      if (this.#type !== undefined) deliveries.get(this.#type)?.delete(this.#deliver);
    }
    takeRecords(): PerformanceEntry[] {
      return [];
    }
  }
  const scope = {
    addEventListener: (type: string, listener: (event: object) => void) => {
      listeners.push({ type, listener });
    },
    cancelAnimationFrame: () => {
      nextFrame = undefined;
    },
    clearTimeout: (handle: number) => callbacks.delete(handle),
    document: window.document,
    Element: window.Element,
    fetch: () => Promise.resolve(new Response("{}")),
    HTMLElement: window.HTMLElement,
    location: window.location,
    MutationObserver: window.MutationObserver,
    performance: { now: () => now, setResourceTimingBufferSize: () => undefined },
    PerformanceObserver: Observer,
    queueMicrotask: (callback: () => void) => microtasks.push(callback),
    requestAnimationFrame: (callback: (at: number) => void) => {
      nextFrame = callback;
      return 1;
    },
    setTimeout: (callback: () => void) => {
      const handle = nextHandle++;
      callbacks.set(handle, callback);
      return handle;
    },
  } as unknown as Window & typeof globalThis;
  installActTiming(scope);
  installScheduledReadTracker(scope);
  const declaration: DetailsDeclaration = supplied ?? {
    arm: {
      input: "button",
      scope: '[data-testid="desktop-margin-shell"]',
      reads: [],
      paints: [
        {
          id: "history:0",
          mode: "element",
          selector: '[data-row="0"]',
          text: "Answer 0",
          reads: [],
        },
      ],
    },
    stepsPath: STEPS,
  };
  const page = {
    async evaluateHandle(callback: (argument: unknown) => unknown, argument: unknown) {
      const watch: unknown = runInNewContext(`(${callback.toString()})(argument)`, {
        ...scope,
        AbortController,
        argument,
        innerHeight: 900,
        innerWidth: 1440,
        URL,
        window: scope,
      });
      return { evaluate: (read: (value: unknown) => unknown) => read(watch) };
    },
  } as unknown as Page;
  const readSteps = () => {
    void scope.fetch(STEPS);
  };
  return {
    page,
    declaration,
    history,
    drawer,
    now: (at: number) => {
      now = at;
    },
    mutated: () => window.happyDOM.waitUntilComplete(),
    paint: (element: Element, renderTime: number, nativeElement: Element | null = element) => {
      const entry = {
        identifier: element.getAttribute("elementtiming"),
        renderTime,
        element: nativeElement,
      } as unknown as PerformanceEntry;
      for (const deliver of deliveries.get("element") ?? []) deliver([entry]);
    },
    resource: (path: string, startTime: number, responseEnd: number) => {
      const entry = {
        name: `http://test.invalid${path}`,
        startTime,
        responseEnd,
        initiatorType: "fetch",
        toJSON: () => ({ name: path, startTime, responseEnd }),
      } as unknown as PerformanceEntry;
      for (const deliver of deliveries.get("resource") ?? []) deliver([entry]);
    },
    press: () => {
      now = CLICK;
      for (const { type, listener } of listeners) {
        if (type === "click") listener({ isTrusted: true, target: button, timeStamp: CLICK });
      }
    },
    frame: (at: number) => {
      now = at;
      const callback = nextFrame;
      nextFrame = undefined;
      if (callback === undefined) throw new Error("No frame was requested");
      callback(at);
    },
    fetch: (path: string, at: number) => {
      now = at;
      return scope.fetch(path);
    },
    scheduleCatchUp: () => {
      const handles = [2_000, 5_000, 15_000, 45_000, 120_000, 300_000].map((delay) =>
        scope.setTimeout(readSteps, delay)
      );
      for (const callback of microtasks.splice(0)) callback();
      const first = handles[0];
      if (first === undefined) throw new Error("No catch-up timer was scheduled");
      return first;
    },
    fire: (handle: number, at: number) => {
      const callback = callbacks.get(handle);
      if (callback === undefined) throw new Error(`Timer ${handle} is not pending`);
      callbacks.delete(handle);
      now = at;
      callback();
      for (const microtask of microtasks.splice(0)) microtask();
    },
    close: () => window.happyDOM.close(),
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

test("a prior URL and a repeated URL never exempt a caused occurrence", () => {
  const sample = record([resource(LOG, 10, 190), resource(LOG, 300, 310)]);
  const reading = judgeDetailsOpening(sample, new Set([LOG]));
  expect(reading.requests.map(({ judged }) => judged)).toEqual([true, true]);
  expect(reading.errors).toContain(`${LOG} was sent 300 ms after click`);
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
    const page = isolatedOpening();
    const probe = await watchDetailsOpening(page.page, page.declaration);
    try {
      page.press();
      page.scheduleCatchUp();
      page.frame(CLICK + 16);
      page.history.removeAttribute("aria-busy");
      page.history.innerHTML =
        state === "failed"
          ? '<p role="alert">The history could not be read.</p>'
          : state === "loading"
            ? "<p>Loading history…</p>"
            : "";
      page.frame(CLICK + 32);
      const sampled = await probe.evaluate((watch) => watch.read());
      expect(sampled.frames.map((frame) => frame.historyDrawn)).toEqual([false, false]);
      const reading = judgeDetailsOpening(sampled, new Set());
      expect(reading.errors).toContain("Details never drew its history's entries");
      expect(reading.errors).toContain('Required content not drawn: [data-row="0"]: Answer 0');
      if (state === "failed")
        expect(page.history.textContent).toBe("The history could not be read.");
      if (state === "loading") expect(page.history.textContent).toBe("Loading history…");
      if (state === "empty") expect(page.history.childElementCount).toBe(0);
      const entry = page.history.ownerDocument.createElement("li");
      entry.dataset.historyEntry = "event:1";
      entry.dataset.row = "0";
      entry.textContent = "Answer 0";
      page.history.replaceChildren(entry);
      page.frame(CLICK + 48);
      expect(await probe.evaluate((watch) => watch.drawn(0))).toBe(true);
      const drawn = await probe.evaluate((watch) => watch.read());
      expect(drawn.frames.at(-1)?.historyDrawn).toBe(true);
    } finally {
      await probe.evaluate((watch) => watch.stop());
      await page.close();
    }
  }
);

test.each([
  ["missing", []],
  ["wrong-target", [{ token: "another-target", renderTime: CLICK + 60 }]],
  ["late", [{ token: "row-0", renderTime: CLICK + 251 }]],
] as const)(
  "%s Element Timing fails despite a fast generic mutation and frame",
  (_name, paints) => {
    const sample = record([resource(LOG, 10, 50)]);
    const reading = judgeDetailsOpening(
      {
        ...sample,
        timing: { ...sample.timing, paints },
      },
      new Set()
    );
    expect(reading.errors.length).toBeGreaterThan(0);
    expect(reading.content?.pass).toBe(false);
  }
);

test("history content requires every log/runs/handoff answer", () => {
  const sample = record([resource(LOG, 10, 50), resource(STEPS, 11, 60)]);
  const paint = sample.timing.required.paints[0];
  if (paint === undefined) throw new Error("The history content target was not declared");
  const reading = judgeDetailsOpening(
    {
      ...sample,
      timing: {
        ...sample.timing,
        required: {
          ...sample.timing.required,
          paints: [{ ...paint, reads: [LOG, STEPS, HANDOFFS] }],
        },
      },
    },
    new Set()
  );
  expect(reading.errors).toContain("Required content has no completed answer: Answer 0");
});

test("an unmatched producer remains visible and fails, including a non-API font", () => {
  const sample = record([resource(LOG, 10, 50)]);
  const reading = judgeDetailsOpening(
    {
      ...sample,
      resources: [...sample.resources, { ...resource("/font.woff2", 20, 40), initiator: "css" }],
      scheduled: { ...sample.scheduled, fetches: [] },
    },
    new Set()
  );
  expect(reading.requests).toHaveLength(2);
  expect(reading.errors).toContain("unknown resource producer: css /font.woff2");
  expect(reading.errors.some((error) => error.startsWith(`unknown GET producer: ${LOG}`))).toBe(
    true
  );
});

test("an available generic frame never selects FRAME for a newly drawn element", () => {
  const sample = record([resource(LOG, 10, 50)]);
  const reading = judgeDetailsOpening(
    {
      ...sample,
      timing: { ...sample.timing, paints: [], frames: [{ target: 0, at: CLICK + 60 }] },
    },
    new Set()
  );
  expect(reading.content?.pass).toBe(false);
  expect(reading.rows).toEqual([]);
});

test.each([
  ["/font.woff2", "css"],
  ["/later.js", "script"],
  ["/picture.png", "img"],
  [LOG, "xmlhttprequest"],
] as const)(
  "an unattributed %s occurrence keeps its raw resource and send bound",
  (path, initiator) => {
    const sample = record([resource(LOG, 10, 50)]);
    const reading = judgeDetailsOpening(
      {
        ...sample,
        resources: [...sample.resources, { ...resource(path, 201, 210), initiator }],
      },
      new Set([path])
    );
    expect(reading.requests).toHaveLength(2);
    expect(reading.requests[1]).toMatchObject({ path, judged: true, delay: 201 });
    expect(reading.errors).toContain(`unknown resource producer: ${initiator} ${path}`);
    expect(reading.errors).toContain(`${path} was sent 201 ms after click`);
  }
);

test("a still-pending caused occurrence remains a failed original-click reading", () => {
  const sample = record([resource(LOG, 10, 50)]);
  const pending = {
    at: CLICK + 201,
    returnedAt: CLICK + 201,
    order: 10,
    path: HANDOFFS,
    method: "GET",
    duringAct: true,
    timerId: null,
    stack: "dependent opening read",
  };
  const reading = judgeDetailsOpening(
    {
      ...sample,
      scheduled: { ...sample.scheduled, fetches: [...sample.scheduled.fetches, pending] },
    },
    new Set()
  );
  expect(reading.errors).toContain(`${HANDOFFS} was sent 201 ms after click`);
  expect(reading.errors).toContain(`${HANDOFFS} has no completed Resource Timing answer`);
  expect(reading.requests[1]).toMatchObject({
    path: HANDOFFS,
    answeredAt: null,
    pending: true,
    judged: true,
    delay: 201,
    provenance: pending,
  });
  expect(reading.attribution?.actCaused).toContainEqual(pending);
});

test.each([
  { bodies: [{ id: "unknown", body: '{"phase":"plan","schemaVersion":1}' }] },
  { bodies: [{ id: "plan", body: '{"phase":"plan"}' }] },
  { bodies: [{ id: "plan", body: '{"phase":"plan","schemaVersion":1,"extra":"uncovered"}' }] },
  { bodies: [{ id: "plan", body: null }] },
  { bodies: [null] },
  { bodies: [] },
])("a returned body cannot omit, add or replace a predeclared field or owner: %j", (body) => {
  const errors = detailsBodyErrors(
    {
      key: "CORE-1",
      handoffs: [{ id: "plan", body: '{"phase":"plan","schemaVersion":1}' }],
    },
    [{ path: "/api/v1/issues/CORE-1/handoffs/bodies?ids=plan", status: 200, body }]
  );
  expect(errors.length).toBeGreaterThan(0);
});

test("only the intact scheduled steps occurrence is passed over by the Details consumer", async () => {
  const page = isolatedOpening();
  const probe = await watchDetailsOpening(page.page, page.declaration);
  try {
    page.press();
    await page.fetch(STEPS, CLICK + 10);
    const timer = page.scheduleCatchUp();
    page.fire(timer, CLICK + 2_010);
    const sample = record([resource(STEPS, 10, 50)]);
    const reads = [resource(STEPS, 10, 50), resource(STEPS, 2_010, 2_050)];
    const read = () => judgeProbe(probe, sample, reads);
    const independent = await read();
    expect(independent.requests).toMatchObject([
      { path: STEPS, judged: true, delay: 10 },
      {
        path: STEPS,
        judged: false,
        passedOver: "independently scheduled history catch-up",
        provenance: { timerId: 1 },
      },
    ]);
    expect(independent.errors).toEqual([]);

    await page.fetch(STEPS, CLICK + 2_200);
    reads.push(resource(STEPS, 2_200, 2_250));
    const direct = await read();
    expect(direct.requests[2]).toMatchObject({ path: STEPS, judged: true, delay: 2_200 });
    expect(direct.errors).toContain(`${STEPS} was sent 2200 ms after click`);

    const restarted = page.scheduleCatchUp();
    page.fire(restarted, CLICK + 4_200);
    reads.push(resource(STEPS, 4_200, 4_250));
    const restart = await read();
    expect(restart.requests[3]).toMatchObject({ path: STEPS, judged: true, delay: 4_200 });
    expect(restart.errors).toContain(`${STEPS} was sent 4200 ms after click`);
    expect(restart.errors).toContain("Details restarted its history catch-up producer");
  } finally {
    await probe.evaluate((watch) => watch.stop());
    await page.close();
  }
});

test.each(["upload", "pin"] as const)(
  "the %s declaration credits only its newly inserted owning flex-item span",
  async (kind) => {
    const heldPaths = [
      "/api/v1/issues/CORE-1/comments",
      "/api/v1/issues/CORE-1/messages",
      "/api/v1/issues/CORE-1/asks?state=all",
    ];
    const seed = {
      key: "CORE-1",
      repository: "acme/web",
      handoffs: [],
      pinnedEventId: 7,
      pinnedEvent: { type: "issue.created", id: 7 },
    } as unknown as WholeIssueSeed;
    const declared = declareDetailsOpening(
      seed,
      heldPaths.map((path) => ({ path, status: 200, body: [] })),
      heldPaths.map((path) => resource(path, -300, -200))
    );
    const target = declared.arm.paints.find((paint) =>
      kind === "upload" ? paint.id === "history:upload" : paint.id === "pin:7"
    );
    if (target === undefined) throw new Error(`No ${kind} target was declared`);
    const declaration: DetailsDeclaration = {
      ...declared,
      arm: { ...declared.arm, input: "button", paints: [target] },
    };
    const page = isolatedOpening(declaration);
    const probe = await watchDetailsOpening(page.page, declaration);
    try {
      page.press();
      page.scheduleCatchUp();
      page.frame(CLICK + 16);
      for (const path of target.reads) {
        await page.fetch(path, CLICK + 20);
        page.resource(path, CLICK + 20, CLICK + 30);
      }
      page.now(CLICK + 40);
      page.history.innerHTML = '<li data-history-entry="event:1">History entry</li>';
      if (kind === "upload") {
        page.history.insertAdjacentHTML(
          "beforeend",
          '<li data-history-uploads="1"><ul><li data-history-entry="file:1">' +
            "<span><a>shot.png</a></span><button>Pin</button></li></ul></li>"
        );
      } else {
        page.drawer.insertAdjacentHTML(
          "beforeend",
          '<section data-testid="issue-pins"><ul><li data-pin="event:7">' +
            "<span><span data-node-words>Issue created</span></span>" +
            "<a>History</a><button>Unpin</button></li></ul></section>"
        );
      }
      await page.mutated();
      const span = page.drawer.querySelector(target.selector);
      if (span === null) throw new Error(`The ${kind} owner did not match`);
      expect(span.tagName).toBe("SPAN");
      expect(span.textContent).toContain(kind === "upload" ? "shot.png" : "Issue created");
      expect(span.getAttribute("elementtiming")).not.toBeNull();
      const inner = span.firstElementChild;
      if (inner === null) throw new Error("The owning span has no inner text element");
      expect(inner.getAttribute("elementtiming")).toBeNull();
      page.paint(span as unknown as Element, CLICK + 60, inner as unknown as Element);
      page.frame(CLICK + 64);
      const wrong = judgeDetailsOpening(await probe.evaluate((watch) => watch.read()), new Set());
      expect(wrong.rows).toEqual([]);
      expect(wrong.content?.pass).toBe(false);
      page.paint(span as unknown as Element, CLICK + 70);
      const right = judgeDetailsOpening(await probe.evaluate((watch) => watch.read()), new Set());
      expect(right.errors).toEqual([]);
      expect(right.rows).toMatchObject([
        { text: target.text, mode: "element", at: CLICK + 70, ms: 40 },
      ]);
    } finally {
      await probe.evaluate((watch) => watch.stop());
      await page.close();
    }
  }
);

test.each([false, true])(
  "a pending independent occurrence cannot lend its exemption or answer to a later same-URL read (completed: %s)",
  async (completed) => {
    const page = isolatedOpening();
    const probe = await watchDetailsOpening(page.page, page.declaration);
    try {
      page.press();
      await page.fetch(STEPS, CLICK + 10);
      const timer = page.scheduleCatchUp();
      page.fire(timer, CLICK + 2_010);
      const sample = record([resource(STEPS, 10, 50)]);
      const reads = [...sample.resources];
      const read = () => judgeProbe(probe, sample, reads);
      const pending = await read();
      expect(pending.requests).toMatchObject([
        {
          path: STEPS,
          sentAt: CLICK + 10,
          answeredAt: CLICK + 50,
          pending: false,
          judged: true,
          delay: 10,
          provenance: { order: 0, timerId: null },
        },
        {
          path: STEPS,
          sentAt: CLICK + 2_010,
          answeredAt: null,
          pending: true,
          judged: false,
          passedOver: "independently scheduled history catch-up",
          provenance: { order: 1, timerId: 1, at: CLICK + 2_010 },
        },
      ]);
      expect(pending.attribution?.actCaused).toMatchObject([{ order: 0, timerId: null }]);
      expect(pending.attribution?.independentlyScheduled).toMatchObject([
        { order: 1, timerId: 1, producer: "history-catch-up", groupId: 1 },
      ]);
      expect(pending.attribution?.unknown).toEqual([]);
      expect(pending.errors).toEqual([]);

      await page.fetch(STEPS, CLICK + 2_200);
      if (completed) reads.push(resource(STEPS, 2_200, 2_250));
      const later = await read();
      expect(later.requests).toHaveLength(3);
      expect(later.requests.find(({ sentAt }) => sentAt === CLICK + 2_010)).toMatchObject({
        answeredAt: null,
        pending: true,
        judged: false,
        passedOver: "independently scheduled history catch-up",
        provenance: { order: 1, timerId: 1 },
      });
      expect(later.requests.find(({ sentAt }) => sentAt === CLICK + 2_200)).toMatchObject({
        path: STEPS,
        answeredAt: completed ? CLICK + 2_250 : null,
        pending: !completed,
        judged: true,
        delay: 2_200,
        provenance: { order: 2, timerId: null },
      });
      expect(later.attribution?.independentlyScheduled).toHaveLength(1);
      expect(later.errors).toEqual([
        `${STEPS} was sent 2200 ms after click`,
        ...(completed ? [] : [`${STEPS} has no completed Resource Timing answer`]),
        `unknown GET producer: ${STEPS}: an extra steps read has no catch-up timer provenance`,
      ]);
    } finally {
      await probe.evaluate((watch) => watch.stop());
      await page.close();
    }
  }
);

test("reordered same-URL answers keep each occurrence's own completion", async () => {
  const page = isolatedOpening();
  const probe = await watchDetailsOpening(page.page, page.declaration);
  try {
    page.press();
    await page.fetch(STEPS, CLICK + 10);
    const timer = page.scheduleCatchUp();
    page.fire(timer, CLICK + 2_010);
    const sample = record([resource(STEPS, 10, 2_500)]);
    const reads = [resource(STEPS, 2_010, 2_050), ...sample.resources];
    const reading = await judgeProbe(probe, sample, reads);
    expect(reading.requests).toMatchObject([
      {
        sentAt: CLICK + 10,
        answeredAt: CLICK + 2_500,
        pending: false,
        judged: true,
        provenance: { order: 0, timerId: null },
      },
      {
        sentAt: CLICK + 2_010,
        answeredAt: CLICK + 2_050,
        pending: false,
        judged: false,
        provenance: { order: 1, timerId: 1 },
      },
    ]);
    expect(reading.errors).toEqual([]);
  } finally {
    await probe.evaluate((watch) => watch.stop());
    await page.close();
  }
});

test("ambiguous same-URL native timing stays visible and fails without borrowing either fetch", async () => {
  const page = isolatedOpening();
  const probe = await watchDetailsOpening(page.page, page.declaration);
  try {
    page.press();
    // Coarsened browser clocks can give successive synchronous calls the same boundaries.
    await page.fetch(LOG, CLICK + 10);
    await page.fetch(LOG, CLICK + 10);
    page.scheduleCatchUp();
    const sample = record([resource(LOG, 10, 50)]);
    const reading = await judgeProbe(probe, sample);
    expect(reading.requests).toMatchObject([
      {
        path: LOG,
        answeredAt: CLICK + 50,
        pending: false,
        judged: true,
        provenance: undefined,
      },
      {
        path: LOG,
        answeredAt: null,
        pending: true,
        judged: true,
        provenance: { order: 0, timerId: null },
      },
      {
        path: LOG,
        answeredAt: null,
        pending: true,
        judged: true,
        provenance: { order: 1, timerId: null },
      },
    ]);
    expect(reading.attribution?.matchedGets).toEqual([]);
    expect(reading.errors).toEqual([
      `${LOG} has no completed Resource Timing answer`,
      `${LOG} has no completed Resource Timing answer`,
      `unknown GET producer: ${LOG}: ambiguous window.fetch call intervals for this network GET`,
    ]);
  } finally {
    await probe.evaluate((watch) => watch.stop());
    await page.close();
  }
});
