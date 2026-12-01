/** What the load rows' act instruments (`e2e/load-instruments.ts`) read to find an act's result.
 *  An act's result is the first frame after its event whose document holds it, and the readings
 *  of Rows 4 and 5 run to that frame, so the instruments look for it in each frame's callback. A
 *  scan of every row of the view, at the event and again at every frame after it, is work inside
 *  the very window the row reads. So the instruments look only among the rows the page drew since
 *  the event and the rows whose own state the act changes: the frame they name is still the
 *  first whose document holds the result, and never a frame before it.
 *
 *  A page of happy-dom stands in for the browser: each case draws it frame by frame, and runs the
 *  init script's frame callback (`instrumentPage`) once per frame. A trusted press or key is an
 *  event whose `isTrusted` reads true, which the browser alone gives. Every document-wide query of
 *  the view's rows (`VIEW_ROW_SELECTOR`) from the event to the frame of the result is counted. */
import { expect, test } from "bun:test";
import { type Element as PageElement, Window as PageWindow } from "happy-dom";

import {
  AFTER_LOAD_ENTERS,
  FOLD_AT_THE_END,
  HEADER_SELECTORS,
  LOAD_ACTS,
  LOAD_ROW_SELECTOR,
  VIEW_ROW_SELECTOR,
} from "../issue-page-load";
import { TYPEFACE } from "../issue-page-typeface";
import {
  type ActStep,
  ANSWER_GROUP,
  BOX_GROUPS,
  instrumentPage,
  NAMED_GROUP,
  type PageConfig,
  ROWS_GROUP,
} from "../load-instruments";

/** The init script's config, as `installInstruments` gives it from the load rows' selectors. */
const PAGE_CONFIG: PageConfig = {
  answerGroup: ANSWER_GROUP,
  boxes: "none",
  groups: BOX_GROUPS,
  header: HEADER_SELECTORS,
  named: null,
  namedGroup: NAMED_GROUP,
  rows: LOAD_ROW_SELECTOR,
  rowsGroup: ROWS_GROUP,
  typeface: TYPEFACE,
  viewRow: BOX_GROUPS["view row's controls"].join(", "),
  viewRows: VIEW_ROW_SELECTOR,
};

/** A box as `getBoundingClientRect` answers it. */
interface DrawnBox {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** The box at `x`, `y` of `width` by `height`. */
function boxAt(x: number, y: number, width: number, height: number): DrawnBox {
  return { bottom: y + height, height, left: x, right: x + width, top: y, width, x, y };
}

/** Draws `element` at `box`, which happy-dom, laying nothing out, answers as nothing; a box of no
 *  size is an element not drawn, which has no client rects. */
function drawAt(element: PageElement, box: DrawnBox): void {
  Object.assign(element, {
    getBoundingClientRect: () => box,
    getClientRects: () => (box.width === 0 && box.height === 0 ? [] : [box]),
  });
}

/** The measured step of `act` at `width`, whose result is of kind `kind`. */
function stepOf(width: 390 | 1440, act: string, kind: ActStep["result"]["kind"]): ActStep {
  const step = LOAD_ACTS[width]
    .find((each) => each.name === act)
    ?.steps.find((each) => each.measured && each.result.kind === kind);
  if (step === undefined) throw new Error(`the acts at ${width} px hold no ${act} read as ${kind}`);
  return step;
}

/**
 * Runs the init script on a happy-dom page whose body is `html`, its frames run one at a time by
 * `frame`, and hands `body` the page, its instruments, `frame`, a trusted `press` and `key`, and
 * `scans`: how many document-wide queries of the view's rows the instruments made so far. Puts
 * the globals back after.
 */
async function onPage(
  html: string,
  body: (page: {
    readonly document: PageWindow["document"];
    readonly frame: () => number;
    readonly instruments: NonNullable<Window["__loadInstruments"]>;
    readonly key: (on: PageElement, key: string) => void;
    readonly press: (on: PageElement) => void;
    readonly scans: () => number;
    readonly window: PageWindow;
  }) => Promise<void> | void
): Promise<void> {
  const window = new PageWindow({ height: 900, url: "http://dispatch.test/", width: 1440 });
  const document = window.document;
  document.body.innerHTML = html;
  // happy-dom has no font set: the page's holds no face of the typeface.
  Object.defineProperty(document, "fonts", {
    value: { addEventListener: () => {}, forEach: () => {} },
  });
  let scanned = 0;
  const query = document.querySelectorAll.bind(document);
  Object.defineProperty(document, "querySelectorAll", {
    value: (selector: string) => {
      if (selector === PAGE_CONFIG.viewRows) scanned += 1;
      return query(selector);
    },
  });
  const callbacks: ((time: number) => void)[] = [];
  const globals: Record<string, unknown> = {
    document,
    MutationObserver: window.MutationObserver,
    // The page observes no entry type here: no case reads a paint, a task or a request.
    PerformanceObserver: { supportedEntryTypes: [] },
    requestAnimationFrame: (callback: (time: number) => void) => callbacks.push(callback),
    window,
  };
  const saved = Object.keys(globals).map(
    (name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)] as const
  );
  const trusted = (type: string, init: Record<string, unknown> = {}) => {
    const event = new window.Event(type, { bubbles: true, ...init });
    Object.defineProperty(event, "isTrusted", { value: true });
    return event;
  };
  try {
    Object.assign(globalThis, globals);
    instrumentPage(PAGE_CONFIG);
    const instruments = (window as unknown as Window).__loadInstruments;
    if (instruments === undefined) throw new Error("the init script put nothing on the window");
    await body({
      document,
      // Runs one frame: the mutation observers' callbacks first, as the browser runs them at the
      // end of the task that drew, then the frame's callbacks. Answers the frame's index.
      frame: () => {
        for (const callback of callbacks.splice(0)) callback(performance.now());
        return instruments.record().frames.length - 1;
      },
      instruments,
      key: (on, key) => {
        on.dispatchEvent(trusted("keydown", { key }));
      },
      press: (on) => {
        on.dispatchEvent(trusted("pointerdown"));
      },
      scans: () => scanned,
      window,
    });
  } finally {
    for (const [name, descriptor] of saved) {
      if (descriptor === undefined) Reflect.deleteProperty(globalThis, name);
      else Object.defineProperty(globalThis, name, descriptor);
    }
    await window.happyDOM.close();
  }
}

/** The view row's controls at 1440 px, Conversation's pressed. */
const PRESETS = `
  <div data-filter-row data-testid="issue-presets">
    <button aria-pressed="true"><span data-preset-name>Conversation</span></button>
    <button aria-pressed="false" id="spec"><span data-preset-name>Spec</span></button>
  </div>`;

/** `count` rows of the outline, each drawn by a block of the spec, `r1` first. */
function outlineRows(count: number, from = 1): string {
  return Array.from(
    { length: count },
    (_, at) =>
      `<div data-node-row data-node-id="spec#b-r${from + at}" data-node-type="requirement" ` +
      `aria-level="1" tabindex="-1" id="r${from + at}"><span data-node-words>Row ${from + at}</span></div>`
  ).join("");
}

test("a press on a view finds its result in the first frame that draws a row since the event outside the view's busy place, and reads no row the page held at the event", async () => {
  const step = stepOf(1440, "a press on Spec", "view");
  await onPage(
    `<header data-identity-block>LAY-1</header>${PRESETS}
     <main data-issue-page><div data-issue-body id="stage">${outlineRows(300)}</div></main>`,
    async ({ document, frame, instruments, press, scans }) => {
      const spec = document.getElementById("spec");
      const stage = document.getElementById("stage");
      if (spec === null || stage === null) throw new Error("the page drew no Spec or no stage");
      drawAt(spec, boxAt(160, 97, 60, 33));
      frame();
      expect(instruments.arm(0, step, "now")).toBe(true);
      const before = scans();
      press(spec);
      // Spec's control reads as pressed, and rows the page held at the event change: one's words,
      // and one that React moves among its siblings, taken out and put back, as a keyed list
      // moves a child. None is a row drawn since the event.
      spec.setAttribute("aria-pressed", "true");
      document
        .querySelector('[aria-pressed="true"]:not(#spec)')
        ?.setAttribute("aria-pressed", "false");
      const changed = document.getElementById("r2");
      const moved = document.getElementById("r7");
      if (changed === null || moved === null) throw new Error("the outline drew no r2 or r7");
      changed.textContent = "Row 2, edited";
      stage.insertBefore(moved, stage.firstChild);
      frame();
      expect(instruments.shown(0), "a row the page held at the event read as the result").toBe(
        false
      );
      // The page takes the outline off and draws Spec's place busy, with a row in it: a row drawn
      // since the event, inside the busy place, is no result. A row drawn and taken off again
      // before the frame is in no frame's document.
      const old = [...stage.children];
      for (const row of old) row.remove();
      stage.innerHTML =
        '<div aria-busy="true" id="busy"><div data-node-row data-node-id="spec#b-s1" id="s1">S1</div></div>';
      const fleeting = document.createElement("div");
      fleeting.setAttribute("data-spec-statement", "");
      stage.append(fleeting);
      fleeting.remove();
      const loads = frame();
      expect(instruments.shown(0), "a row inside the busy place read as the result").toBe(false);
      // A row the page held at the event, put back: no row drawn since the event.
      stage.append(moved);
      frame();
      expect(instruments.shown(0), "a row put back read as drawn since the event").toBe(false);
      // The busy place turns idle: its row, drawn since the event, is the result in this frame.
      document.getElementById("busy")?.setAttribute("aria-busy", "false");
      const shows = frame();
      const act = instruments.record().acts[0];
      expect(act?.loading).toBe(loads);
      expect(act?.result).toBe(shows);
      expect(act?.rows, "the result's rows are not the row Spec drew").toHaveLength(1);
      expect(scans() - before, "the instruments read every row of the view").toBe(0);
    }
  );
});

test("a press on the paging control finds its result in the first frame that draws a row since the event, and the step after it aims at a row it drew", async () => {
  const act = AFTER_LOAD_ENTERS.find(
    (each) => each.paging !== undefined && each.on === "conversation"
  );
  const [paging, onRow] = act?.steps ?? [];
  if (paging?.result.kind !== "more" || onRow?.input.kind !== "press") {
    throw new Error("Row 5 makes no Enter on a row a paging control drew");
  }
  await onPage(
    `<header data-identity-block>LAY-1</header>${PRESETS}
     <main data-issue-page><div data-issue-body id="stage">${outlineRows(50)}
       <div data-tree-page aria-level="1"><button id="more">50 more</button></div></div></main>`,
    async ({ document, frame, instruments, press, scans, window }) => {
      const more = document.getElementById("more");
      const stage = document.getElementById("stage");
      if (more === null || stage === null) throw new Error("the page drew no paging control");
      drawAt(more, boxAt(400, 700, 120, 24));
      frame();
      expect(instruments.arm(0, paging, "now")).toBe(true);
      const before = scans();
      press(more);
      // A row of the first page changes its words: no row drawn since the event.
      const first = document.getElementById("r1");
      if (first === null) throw new Error("the outline drew no r1");
      first.textContent = "Row 1, edited";
      frame();
      expect(instruments.shown(0), "a row the page held at the event read as drawn").toBe(false);
      more.parentElement?.insertAdjacentHTML("beforebegin", outlineRows(10, 51));
      const shows = frame();
      expect(instruments.record().acts[0]?.result).toBe(shows);
      expect(scans() - before, "the instruments read every row of the view").toBe(0);
      // The press after it aims at the first row the paging control drew: every row is drawn 30
      // px tall in order, a press anywhere in one reaches it.
      const rows = [...stage.querySelectorAll("[data-node-row]")];
      for (const [at, row] of rows.entries()) drawAt(row, boxAt(378, 130 + 30 * at, 1000, 30));
      Object.defineProperty(document, "elementFromPoint", {
        value: (_x: number, y: number) => rows[Math.floor((y - 130) / 30)] ?? null,
      });
      Object.defineProperty(window, "innerHeight", { value: 4000 });
      expect(instruments.arm(1, onRow, "now")).toBe(true);
      const point = instruments.pressPoint();
      expect(point === null ? null : rows[Math.floor((point.y - 130) / 30)]?.id).toBe("r51");
    }
  );
});

test("j finds its result in the first frame whose focus is on the next row drawn after the one it was on, past rows not drawn, and k on the one before", async () => {
  const next = stepOf(1440, "j", "ring");
  const previous = stepOf(1440, "k", "ring");
  const nextKey = next.input.kind === "key" ? next.input.key : null;
  const previousKey = previous.input.kind === "key" ? previous.input.key : null;
  if (nextKey === null || previousKey === null) throw new Error("j or k is no key");
  await onPage(
    `<header data-identity-block>LAY-1</header>${PRESETS}
     <main data-issue-page><div data-issue-body id="stage">${outlineRows(300)}</div></main>`,
    async ({ document, frame, instruments, key, scans, window }) => {
      const row = (id: string) => {
        const found = document.getElementById(id);
        if (!(found instanceof window.HTMLElement)) throw new Error(`the outline drew no ${id}`);
        return found;
      };
      // Rows r4 and r5 are folded away: in the document, and drawn nowhere.
      for (let at = 1; at <= 300; at += 1) {
        const hidden = at === 4 || at === 5;
        drawAt(row(`r${at}`), hidden ? boxAt(0, 0, 0, 0) : boxAt(378, 100 + 40 * at, 1000, 40));
      }
      row("r3").focus();
      frame();
      expect(instruments.arm(0, next, "now")).toBe(true);
      const before = scans();
      key(row("r3"), nextKey);
      frame();
      expect(instruments.shown(0), "the focus still on r3 read as a step").toBe(false);
      row("r7").focus();
      frame();
      expect(instruments.shown(0), "the focus two rows on read as a step").toBe(false);
      row("r6").focus();
      const shows = frame();
      expect(instruments.record().acts[0]?.result).toBe(shows);
      expect(scans() - before, "the instruments read every row of the view").toBe(0);

      expect(instruments.arm(1, previous, "now")).toBe(true);
      const back = scans();
      key(row("r6"), previousKey);
      frame();
      expect(instruments.shown(1), "the focus still on r6 read as a step back").toBe(false);
      row("r3").focus();
      const shown = frame();
      expect(instruments.record().acts[1]?.result).toBe(shown);
      expect(scans() - back, "the instruments read every row of the view").toBe(0);
    }
  );
});

test("a fold finds its result in the first frame whose pressed row reads folded, which a change of another row or of its words does not make", async () => {
  const fold = stepOf(1440, "a fold", "expanded");
  await onPage(
    `<header data-identity-block>LAY-1</header>${PRESETS}
     <main data-issue-page><div data-issue-body id="stage">${Array.from(
       { length: 300 },
       (_, at) =>
         `<div data-node-row data-node-id="spec#b-r${at + 1}" aria-expanded="true" id="r${at + 1}">` +
         `<button data-node-bullet id="bullet${at + 1}"></button>Row ${at + 1}</div>`
     ).join("")}</div></main>`,
    async ({ document, frame, instruments, press, scans }) => {
      const element = (id: string) => {
        const found = document.getElementById(id);
        if (found === null) throw new Error(`the outline drew no ${id}`);
        return found;
      };
      for (let at = 1; at <= 300; at += 1) {
        drawAt(element(`r${at}`), boxAt(378, 100 + 40 * at, 1000, 40));
        drawAt(element(`bullet${at}`), boxAt(380, 110 + 40 * at, 16, 16));
      }
      frame();
      expect(instruments.arm(0, fold, "now")).toBe(true);
      expect(instruments.pressPoint()).not.toBeNull();
      const before = scans();
      press(element("bullet1"));
      element("r2").setAttribute("aria-expanded", "false");
      frame();
      expect(instruments.shown(0), "another row folded read as the fold").toBe(false);
      element("r1").append(" (edited)");
      frame();
      expect(instruments.shown(0), "the row's words read as the fold").toBe(false);
      element("r1").setAttribute("aria-expanded", "false");
      const shows = frame();
      expect(instruments.record().acts[0]?.result).toBe(shows);
      expect(scans() - before, "the instruments read every row of the view").toBe(0);
    }
  );
});

test("a fold at the end of the drawn outline scrolls the window to the document's end, folds the last row in the viewport whose children are drawn under it, and counts the rows drawn below it since its event", async () => {
  await onPage(
    `<header data-identity-block>LAY-1</header>${PRESETS}
     <main data-issue-page><div data-issue-body id="stage">${[
       ["a", 1, true],
       ["a1", 2, false],
       ["b", 1, true],
       ["b1", 2, false],
       ["c", 1, true],
     ]
       .map(
         ([key, level, open], at) =>
           `<div data-node-row data-row-key="${key}" aria-level="${level}" id="r${at + 1}"` +
           `${open ? ` aria-expanded="true"><button data-node-bullet id="bullet${at + 1}"></button>` : ">"}` +
           `Row ${key}</div>`
       )
       .join("")}</div></main>`,
    async ({ document, frame, instruments, press, scans, window }) => {
      const element = (id: string) => {
        const found = document.getElementById(id);
        if (found === null) throw new Error(`the outline drew no ${id}`);
        return found;
      };
      // A document 3,000 px tall, the window at its top.
      let scrollY = 0;
      Object.defineProperty(document.documentElement, "scrollHeight", { value: 3_000 });
      Object.defineProperty(window, "scrollY", { get: () => scrollY });
      Object.defineProperty(window, "scrollTo", {
        value: (to: ScrollToOptions) => {
          scrollY = Math.min(to.top ?? 0, 3_000 - window.innerHeight);
        },
      });
      frame();
      expect(
        instruments.reveal(FOLD_AT_THE_END),
        "a press before the window stood at the end"
      ).toBe(false);
      expect(scrollY, "the window was not scrolled to the end").toBe(3_000 - window.innerHeight);
      // At the end, each row stands in the viewport: `c`'s children are still to come.
      for (let at = 1; at <= 5; at += 1) {
        drawAt(element(`r${at}`), boxAt(4, 100 * at, 1000, 100));
        if (at % 2 === 1) drawAt(element(`bullet${at}`), boxAt(8, 100 * at + 8, 16, 16));
      }
      expect(instruments.arm(0, FOLD_AT_THE_END, "now")).toBe(true);
      expect(
        instruments.pressPoint(),
        "the press is not on the last row with drawn children"
      ).toEqual({ x: 16, y: 316 });
      expect(instruments.record().acts[0]?.aimed).toBe("row b");
      expect(instruments.drawnBelow(0), "rows counted before the press's event").toBeNull();
      const before = scans();
      press(element("bullet3"));
      element("r4").remove();
      element("r3").setAttribute("aria-expanded", "false");
      // A slice draws a row under the folded row, and one above it.
      const drawn = (key: string) => {
        const made = document.createElement("div");
        made.setAttribute("data-node-row", "");
        made.setAttribute("data-row-key", key);
        return made;
      };
      element("stage").append(drawn("d"));
      element("stage").prepend(drawn("z"));
      const shows = frame();
      expect(instruments.record().acts[0]?.result).toBe(shows);
      expect(instruments.drawnBelow(0), "the rows drawn under the folded row").toBe(1);
      expect(scans() - before, "the instruments read every row of the view").toBe(0);
    }
  );
});
