/** How a browser row reads the boxes that scroll on a page, and the Tab stops they make.
 *
 *  Firefox makes a box that scrolls a Tab stop of its own, whether or not it holds controls;
 *  Chromium does so only for one that holds no focusable control and whose content runs past it
 *  (`e2e/README.md`, "The Playwright configuration", the paragraph of `firefox`). So every such box must
 *  have a fitting role and an accessible name, or be kept from taking the focus
 *  (`tabindex="-1"`) where its content is reachable without it: through the controls it holds, or
 *  through the keys of a tree that brings the focus back to it. A box with no control that runs
 *  past its box and is kept out by `-1` alone has no keyboard path. Three readers check that rule,
 *  after a fourth reads a row's scope:
 *
 *  - `walkTabStops` presses Tab from the start of the page and records each element the focus
 *    rests on: what it is, its role, its accessible name, and whether it is a box that scrolls.
 *  - `expectNoUnnamedScrollStop` fails on each stop of one or more walks that is a box that
 *    scrolls with no fitting role or no name; `expectBoxIsNamedStop` fails unless a given box is
 *    a stop of a walk, with a fitting role and a name, and `expectMarkedBoxIsNamedStop` does so
 *    for a box the walk takes off the page, which it finds by an attribute in its description.
 *  - `sweepScrollBoxes` finds every box of the page whose computed overflow scrolls, by style
 *    rather than by a list of sites, and refuses each one that can take the focus with no fitting
 *    role or no name, and each one kept out of the tab order that holds no control, whose content
 *    runs past it and that no key of a tree reaches.
 *  - `expectRunsPast` fails unless the box a row names is drawn and its content runs past it, or
 *    does not, on one axis or either, so the walk that follows reads a box that takes the focus.
 *
 *  Everything the page answers is read by one function, `askIn`, which passes a function literal
 *  to `evaluate`: Playwright sends that function to the page as its source, so the helpers it
 *  calls are declared inside it. The two readings a page can still be changing under, the focus
 *  after a press and the sweep, settle inside that one call: read until two reads two frames apart
 *  agree, so a press of a walk costs the press and one call to the page. */

import { expect, type Locator, type Page } from "@playwright/test";

import { HELD_SCROLLER } from "../web/src/components/scroll-box-names";
import { expectTimeout } from "./expect-timeout";

/** One stop of a Tab walk: an element the focus rested on after a press of Tab. */
export interface TabStop {
  /** The element's number in the walk's document. `expectBoxIsNamedStop` finds a box's stop by
   *  it, so it holds only for the document the walk read. */
  readonly id: number;
  /** The element as a reader finds it: its tag, `#id`, `[data-testid=…]`, every other `data-*`
   *  attribute (with its value where that is short) and its first six classes. */
  readonly description: string;
  /** Its explicit `role`, or else the implicit role of its tag; a `div`, `span` or `pre` is
   *  `generic`. */
  readonly role: string;
  /** Its accessible name: `aria-labelledby` resolved to text, else `aria-label`, else a table's
   *  caption; empty where it has none. */
  readonly name: string;
  /** Whether its computed `overflow-x` or `overflow-y` is `auto` or `scroll`, and it is neither a
   *  form control nor the host of an editable region nor the page's own viewport. */
  readonly scrollBox: boolean;
}

/** What `sweepScrollBoxes` found on one page. */
export interface ScrollBoxSweep {
  /** The boxes that scroll and are drawn, whatever they hold. */
  readonly found: number;
  /** Of those, the boxes that hold a control a reader can Tab to. */
  readonly holdingControl: number;
  /** Of those, the boxes that hold no control and whose content runs past them now. */
  readonly overflowingEmpty: number;
  /** Of those, the boxes that hold no control, whose content runs past them now, that stay in the
   *  tab order (no `tabindex="-1"`) and are drawn inside a node's words (`[data-node-words]`): the
   *  Tab stops a reader lands on in a row's words, such as a code block in the focused row. A row
   *  that visits a page to read these boxes asserts this is not zero, so it cannot pass on a page
   *  that draws none. */
  readonly stopsInWords: number;
  /** Each box that can take the focus with no fitting role or no name, and each box kept out of
   *  the tab order that holds no control, whose content runs past it and that no key of a tree
   *  reaches, described so a reader can find it: what it is, its role and name, why it is refused,
   *  and the nearest box around it that carries an `id` or a `data-testid`. */
  readonly refused: readonly string[];
}

/** A box the sweep judges, as the page reads it: one that scrolls, is drawn, and holds a control
 *  or overflows now. */
interface SweptBox {
  readonly description: string;
  readonly role: string;
  readonly name: string;
  /** Whether its own `tabindex` is `-1`, which keeps it from taking the focus. */
  readonly keptOut: boolean;
  /** Whether it is drawn inside a node's words (`[data-node-words]`). */
  readonly inWords: boolean;
  /** The first control inside it that Tab can reach, described with its first words; null where
   *  it holds none, and then its content runs past it. */
  readonly holds: string | null;
  /** The nearest element around it that carries an `id` or a `data-testid`, described. */
  readonly around: string | null;
  /** Whether the keys of a tree bring a reader to it while `tabindex="-1"` keeps it out of the
   *  tab order: the page marks it `HELD_SCROLLER`, a row (`[data-node-row]` or
   *  `[data-spec-cell]`) is around it, and that row does not hold the focus now
   *  (`reachedByRowKeys`, in `askIn`). */
  readonly rowKeysReach: boolean;
}

/** What `askIn` answers for each request: nothing on `start`, the focused stop on `focus`, the
 *  walk's number for `target` on `box`, whether `target`'s content runs past its width and past
 *  its height on `overflow`, or the sweep on `sweep`. */
interface PageAnswers {
  readonly start: undefined;
  readonly focus: TabStop | null;
  readonly box: { readonly description: string; readonly id: number | null };
  readonly overflow: { readonly tall: boolean; readonly wide: boolean };
  readonly sweep: { readonly found: number; readonly judged: readonly SweptBox[] };
}

/** What `askIn` is asked for: to start a Tab walk in the page's document, the element the focus
 *  rests on, the walk's number for the box it runs on, whether that box's content runs past it,
 *  or the sweep. */
type PageRequest = keyof PageAnswers;

/** What `askIn` sends the page with its request: the request; the name of the mark the page puts
 *  on a scroller held out of the tab order for a row whose keys bring it back
 *  (`HELD_SCROLLER`), which the page's function cannot import; what is read, which names a
 *  `focus` or `sweep` reading that never settles in its failure; and how long such a reading may
 *  take to settle, in milliseconds. */
interface AskedOfPage {
  readonly asked: PageRequest;
  readonly heldScroller: string;
  readonly settleMs: number;
  readonly what: string;
}

/** The roles that say nothing of what a box is, so a box with one of them has no fitting role. */
const UNFITTING_ROLES: Readonly<Record<string, true>> = {
  generic: true,
  none: true,
  presentation: true,
};

/** Whether a box says what it is: a fitting role and a non-empty name. */
function namedFittingly({ name, role }: { readonly name: string; readonly role: string }): boolean {
  return UNFITTING_ROLES[role] !== true && name !== "";
}

/** How a box's role and name read in a failure. */
function roleAndName({ name, role }: { readonly name: string; readonly role: string }): string {
  return `role ${role}, ${name === "" ? "no name" : `name "${name}"`}`;
}

/** How a stop reads in a failure: its description, role and name. */
function shownStop(stop: TabStop): string {
  return `${stop.description} (${roleAndName(stop)})`;
}

/**
 * Answers `request` in the page, on `target`: the element a locator resolves, which only the
 * `box` and `overflow` requests read. Runs the function literal in the page, so everything it
 * calls is declared inside it. `what` names a `focus` or `sweep` reading in the failure of one
 * that never settles.
 *
 * A Tab walk numbers each element the focus rests on in a `WeakMap` it keeps on `window`, which
 * a new document drops. It writes nothing into the page's DOM: the editor reads a change to its
 * DOM as an edit (packages/dispatch/AGENTS.md).
 */
function askIn<K extends PageRequest>(
  target: Locator,
  request: K,
  what: string = request
): Promise<PageAnswers[K]> {
  const sent: AskedOfPage = {
    asked: request,
    heldScroller: HELD_SCROLLER,
    settleMs: expectTimeout,
    what,
  };
  return target.evaluate(async (element: Element, asking: AskedOfPage) => {
    const { asked, heldScroller, settleMs, what } = asking;
    type Walk = { readonly ids: WeakMap<Element, number>; next: number };
    const walks = window as unknown as Record<string, Walk | undefined>;
    const WALK = "__dispatchE2eTabWalk";
    const FORM_CONTROLS: Readonly<Record<string, true>> = {
      button: true,
      input: true,
      select: true,
      textarea: true,
    };
    const NATIVE_CONTROLS =
      "a[href], area[href], button, input, select, textarea, iframe, summary, [tabindex]";
    const EDITABLE = '[contenteditable]:not([contenteditable="false"])';
    const SECTIONING = "article, aside, main, nav, section";
    const IMPLICIT_ROLES: Readonly<Record<string, string>> = {
      article: "article",
      aside: "complementary",
      blockquote: "blockquote",
      button: "button",
      details: "group",
      dialog: "dialog",
      fieldset: "group",
      figure: "figure",
      h1: "heading",
      h2: "heading",
      h3: "heading",
      h4: "heading",
      h5: "heading",
      h6: "heading",
      hr: "separator",
      img: "img",
      input: "textbox",
      li: "listitem",
      main: "main",
      menu: "list",
      nav: "navigation",
      ol: "list",
      optgroup: "group",
      option: "option",
      output: "status",
      p: "paragraph",
      progress: "progressbar",
      search: "search",
      select: "combobox",
      svg: "graphics-document",
      table: "table",
      tbody: "rowgroup",
      td: "cell",
      textarea: "textbox",
      tfoot: "rowgroup",
      th: "columnheader",
      thead: "rowgroup",
      tr: "row",
      ul: "list",
    };

    const drawn = (node: Element): boolean => node.checkVisibility({ visibilityProperty: true });
    const editingHost = (node: Element): boolean =>
      node instanceof HTMLElement &&
      node.isContentEditable &&
      !(node.parentElement?.isContentEditable ?? false);
    // The root's overflow scrolls the viewport, and so does the body's while the root's is
    // `visible`: neither box is a Tab stop of its own.
    const viewport = (node: Element): boolean => {
      if (node === document.documentElement) return true;
      if (node !== document.body) return false;
      const root = getComputedStyle(document.documentElement);
      return root.overflowX === "visible" && root.overflowY === "visible";
    };
    const scrollBox = (node: Element): boolean => {
      if (FORM_CONTROLS[node.localName] || editingHost(node) || viewport(node)) {
        return false;
      }
      const style = getComputedStyle(node);
      return [style.overflowX, style.overflowY].some(
        (overflow) => overflow === "auto" || overflow === "scroll"
      );
    };
    const textOf = (node: Element | null): string =>
      (node?.textContent ?? "").replace(/\s+/g, " ").trim();
    const nameOf = (node: Element): string => {
      const root = node.getRootNode();
      const scope = root instanceof ShadowRoot ? root : document;
      const labelled = (node.getAttribute("aria-labelledby") ?? "")
        .split(/\s+/)
        .filter((id) => id !== "")
        .map((id) => {
          const label = scope.getElementById(id);
          if (label === null) return "";
          return (label.getAttribute("aria-label") ?? "").trim() || textOf(label);
        })
        .join(" ")
        .trim();
      if (labelled !== "") return labelled;
      const label = (node.getAttribute("aria-label") ?? "").replace(/\s+/g, " ").trim();
      if (label !== "") return label;
      return node instanceof HTMLTableElement ? textOf(node.caption) : "";
    };
    const roleOf = (node: Element, name: string): string => {
      const explicit = (node.getAttribute("role") ?? "").trim().split(/\s+/)[0] ?? "";
      if (explicit !== "") return explicit.toLowerCase();
      const tag = node.localName;
      // A section or a form is a landmark only while it has a name (HTML-AAM).
      if (tag === "section") return name === "" ? "generic" : "region";
      if (tag === "form") return name === "" ? "generic" : "form";
      // A header or a footer inside sectioning content is no landmark.
      if (tag === "header" || tag === "footer") {
        if (node.parentElement?.closest(SECTIONING) != null) return "generic";
        return tag === "header" ? "banner" : "contentinfo";
      }
      if (tag === "a" || tag === "area") return node.hasAttribute("href") ? "link" : "generic";
      return IMPLICIT_ROLES[tag] ?? "generic";
    };
    const describe = (node: Element): string => {
      const parts = [node.localName];
      if (node.id !== "") parts.push(`#${node.id}`);
      const testId = node.getAttribute("data-testid");
      if (testId !== null) parts.push(`[data-testid=${testId}]`);
      for (const { name, value } of [...node.attributes]) {
        if (!name.startsWith("data-") || name === "data-testid") continue;
        parts.push(value !== "" && value.length <= 40 ? `[${name}=${value}]` : `[${name}]`);
      }
      const classes = [...node.classList];
      parts.push(...classes.slice(0, 6).map((name) => `.${name}`));
      if (classes.length > 6) parts.push("…");
      return parts.join("");
    };
    // The first control inside `box` that Tab can reach: drawn, not disabled, not inert, and not
    // kept out of the tab order by `tabindex="-1"`. An editable region counts by its host.
    const firstControl = (box: Element): Element | null => {
      for (const control of box.querySelectorAll(`${NATIVE_CONTROLS}, ${EDITABLE}`)) {
        if (!control.matches(NATIVE_CONTROLS) && !editingHost(control)) continue;
        if (control.getAttribute("tabindex") === "-1") continue;
        if (control.matches(":disabled") || control.closest("[inert]") !== null) continue;
        if (drawn(control)) return control;
      }
      return null;
    };
    // Every element of the document and of each open shadow root inside it.
    const everyElement = (): Element[] => {
      const found: Element[] = [];
      const visit = (root: Document | ShadowRoot): void => {
        for (const node of root.querySelectorAll("*")) {
          found.push(node);
          if (node.shadowRoot !== null) visit(node.shadowRoot);
        }
      };
      visit(document);
      return found;
    };
    const focused = (): Element | null => {
      let active = document.activeElement;
      while (active?.shadowRoot?.activeElement != null) active = active.shadowRoot.activeElement;
      return active;
    };
    // Whether the keys of a tree bring a reader to `node` while it is out of the tab order: it
    // carries the mark `HELD_SCROLLER`, a row (`[data-node-row]` or `[data-spec-cell]`) is
    // around it, and that row does not hold the focus. A marked scroller outside such a row is
    // never excused, and neither is one in the row that holds the focus: there every scroller
    // that runs past its box is already kept, so a mark there is no row's doing.
    const reachedByRowKeys = (node: Element): boolean => {
      if (!node.hasAttribute(heldScroller)) return false;
      const row = node.closest("[data-node-row], [data-spec-cell]");
      return row !== null && !row.contains(focused());
    };
    // The browser's own frames, timeouts and clock. A page clock (`page.clock`) puts its own
    // `requestAnimationFrame`, `setTimeout` and `performance` in the page's, and none of them runs
    // while it is paused, so a wait on them would never end. Playwright 1.64.1 keeps the browser's,
    // bound, in `__pwClock.builtins`, where `readHeader` (`e2e/ask-header-geometry.ts`) reads its
    // frames. Read only by a reading that settles, so a request that waits on nothing never
    // refuses a clock.
    const browserTimers = () => {
      const clock = Reflect.get(window, "__pwClock") as
        | {
            builtins?: {
              performance?: Performance;
              requestAnimationFrame?: typeof requestAnimationFrame;
              setTimeout?: typeof setTimeout;
            };
          }
        | undefined;
      const builtins = clock?.builtins;
      if (
        (clock !== undefined || Reflect.get(Date, "isFake") === true) &&
        (typeof builtins?.requestAnimationFrame !== "function" ||
          typeof builtins.setTimeout !== "function" ||
          builtins.performance === undefined)
      ) {
        throw new Error(
          `${what}: an installed page clock keeps no bound browser requestAnimationFrame, setTimeout or performance`
        );
      }
      return {
        clock: builtins?.performance ?? performance,
        frame: builtins?.requestAnimationFrame ?? requestAnimationFrame.bind(window),
        timeout: builtins?.setTimeout ?? setTimeout.bind(window),
      };
    };
    // What `read` answers once two reads two frames apart agree (`same`), read until `settleMs`
    // has passed and then failed with `what`. The page places a focus of its own, and lays out
    // what it draws, a frame after it decides to, and a focus asked of the frame after that lands
    // in the second (`focusThePage`, `e2e/issue-page-g.ts`): two frames are the page's own
    // measure of having come to rest, where a poll from outside waits a fixed 100 ms or more. A
    // frame is the browser's frame callbacks, or 100 ms where it draws none, as a frame WebKit
    // holds back is given up on (`settledScrollTop`, `e2e/frames.ts`).
    const settled = async <Reading>(
      read: () => Reading,
      same: (before: Reading, after: Reading) => boolean
    ): Promise<Reading> => {
      const timers = browserTimers();
      const frame = (): Promise<void> => {
        const drawn = Promise.withResolvers<void>();
        timers.frame(() => drawn.resolve());
        timers.timeout(drawn.resolve, 100);
        return drawn.promise;
      };
      const deadline = timers.clock.now() + settleMs;
      let last = read();
      for (;;) {
        await frame();
        await frame();
        const next = read();
        if (same(last, next)) return next;
        if (timers.clock.now() > deadline) {
          throw new Error(`${what}: two reads two frames apart never agreed`);
        }
        last = next;
      }
    };
    // The element the focus rests on and how it reads, with no number: the walk numbers only the
    // element a reading settles on.
    const focusReading = () => {
      const active = focused();
      if (active === null || active === document.body || active === document.documentElement) {
        return null;
      }
      const name = nameOf(active);
      return {
        active,
        shown: {
          description: describe(active),
          name,
          role: roleOf(active, name),
          scrollBox: scrollBox(active),
        },
      };
    };
    const sweep = (): PageAnswers["sweep"] => {
      let found = 0;
      const judged: SweptBox[] = [];
      for (const box of everyElement()) {
        if (!scrollBox(box) || !drawn(box)) continue;
        found += 1;
        const control = firstControl(box);
        // A box that holds no control takes the focus only while its content runs past it; one
        // that holds a control takes it as soon as its content does, so it is judged now.
        const overflows = box.scrollWidth > box.clientWidth || box.scrollHeight > box.clientHeight;
        if (control === null && !overflows) continue;
        const name = nameOf(box);
        const around = box.parentElement?.closest("[id], [data-testid]") ?? null;
        judged.push({
          around: around === null ? null : describe(around),
          description: describe(box),
          holds: control === null ? null : `${describe(control)} "${textOf(control).slice(0, 40)}"`,
          inWords: box.closest("[data-node-words]") !== null,
          keptOut: box.getAttribute("tabindex") === "-1",
          name,
          role: roleOf(box, name),
          rowKeysReach: reachedByRowKeys(box),
        });
      }
      return { found, judged };
    };

    const run = async (): Promise<PageAnswers[PageRequest]> => {
      switch (asked) {
        case "start": {
          walks[WALK] = { ids: new WeakMap(), next: 0 };
          const active = focused();
          if (active instanceof HTMLElement || active instanceof SVGElement) active.blur();
          // Firefox keeps its sequential focus navigation starting point on the element `blur` took
          // the focus from, and so does a selection with no range, so its next Tab would go on from
          // there; a selection collapsed at the start of the body moves that point to the start of
          // the document (measured). Chromium keeps its point either way, and comes back to the
          // first stop after the last (`walkTabStops`).
          window.getSelection()?.collapse(document.body, 0);
          return undefined;
        }
        case "focus": {
          const reading = await settled(
            focusReading,
            (before, after) =>
              before?.active === after?.active &&
              JSON.stringify(before?.shown) === JSON.stringify(after?.shown)
          );
          if (reading === null) return null;
          const walk = walks[WALK];
          if (walk === undefined) throw new Error("no Tab walk was started in this document");
          let id = walk.ids.get(reading.active);
          if (id === undefined) {
            id = walk.next;
            walk.next += 1;
            walk.ids.set(reading.active, id);
          }
          return { ...reading.shown, id };
        }
        case "box":
          return {
            description: describe(element),
            id: walks[WALK]?.ids.get(element) ?? null,
          };
        case "overflow":
          return {
            tall: element.scrollHeight > element.clientHeight,
            wide: element.scrollWidth > element.clientWidth,
          };
        case "sweep":
          return settled(
            sweep,
            (before, after) => JSON.stringify(before) === JSON.stringify(after)
          );
      }
    };
    return (await run()) as PageAnswers[K];
  }, sent);
}

/** Asks `askIn` for `request` on `page`'s document; `what` names a reading that never settles. */
function askPage<K extends PageRequest>(
  page: Page,
  request: K,
  what?: string
): Promise<PageAnswers[K]> {
  return askIn(page.locator(":root"), request, what);
}

/** How many presses in a row a Tab walk lets the focus rest on one element before it ends there.
 *  Firefox, as Playwright drives it, never takes the focus out of the document: each press past
 *  the last stop leaves the focus on that stop (measured: 22 presses of 22 on a page of buttons,
 *  127 of 127 on the Delivery page). A native control's own fields hold the focus for a few
 *  presses while `document.activeElement` stays the control: in Firefox and in Chromium a date
 *  or a time input holds it for 4, a `datetime-local` input for 7, the most of any measured, so
 *  8 is one more. */
const HELD_PRESSES = 8;

/** How many presses in a row a Tab walk lets the focus rest on the body before it ends: Chromium
 *  rests there for 1 press between the last stop and the first, and Firefox for none (measured
 *  on a page of buttons), so 2 is one more. */
const BODY_PRESSES = 2;

/**
 * Presses Tab from the start of `page` and answers each stop the focus rests on, in order: the
 * page's whole Tab cycle, wherever the focus was before.
 *
 * It blurs the focused element and collapses the selection at the start of the body first
 * (`askIn`'s `start`), so the walk starts where a reader who has focused nothing on a page
 * just loaded starts. After each press the focus is read in the page until two reads two frames
 * apart agree (`askIn`'s `focus`), since a page can move the focus on from where the key put it,
 * a frame after the key. Then:
 *
 * - a press that leaves the focus on the element the press before left it on is the same stop,
 *   and records nothing: a date input holds the focus for four presses, its month, day and year
 *   fields and one more part, while `document.activeElement` stays the input;
 * - the walk ends when the focus comes back to a stop it recorded earlier that is not the stop
 *   just before: the cycle closed. Chromium comes back to the first stop after the last, through
 *   the body. The stop it comes back to need not be the walk's first, since a page can take the
 *   focus back while nothing holds it (the new issue page gives it to a row, `focusThePage` in
 *   `e2e/issue-page-g.ts`), and the walk then comes back to that row;
 * - it ends when the focus rests on one element for `HELD_PRESSES` presses in a row: the last
 *   stop of a document the focus does not leave, as in Firefox, whose walk started at the
 *   document's start and so has read every stop;
 * - it ends when `BODY_PRESSES` presses in a row rest on the body: a page with no stop at all, or
 *   a focus that stays out of the document.
 *
 * It fails when `bound` presses end none of these ways, rather than answer part of the page.
 *
 * The stops' ids hold for this document only: read a box against them before anything loads the
 * page again.
 */
export async function walkTabStops(
  page: Page,
  { bound }: { readonly bound: number }
): Promise<readonly TabStop[]> {
  await askPage(page, "start");
  const stops: TabStop[] = [];
  // The id of the element the press before left the focus on, null for the body, and how many
  // presses in a row have left it there.
  let held: number | null = null;
  let presses = 0;
  for (let pressed = 1; pressed <= bound; pressed += 1) {
    await page.keyboard.press("Tab");
    const stop = await askPage(page, "focus", `the focus after Tab ${pressed}`);
    const id = stop === null ? null : stop.id;
    presses = id === held ? presses + 1 : 1;
    held = id;
    if (stop === null) {
      if (presses === BODY_PRESSES) return stops;
      continue;
    }
    if (presses === HELD_PRESSES) return stops;
    if (presses > 1) continue;
    if (stops.some((recorded) => recorded.id === stop.id)) return stops;
    stops.push(stop);
  }
  throw new Error(
    `the Tab walk pressed Tab ${bound} times, after ${stops.length} stops, and the focus came ` +
      `back to no stop it recorded, rested on no element for ${HELD_PRESSES} presses in a row ` +
      `and on the body for no ${BODY_PRESSES}: raise the bound`
  );
}

/**
 * Fails on each stop of `walks` that is a box that scrolls with no fitting role (one other than
 * `generic`, `none` or `presentation`) or no accessible name, and on a walk that recorded no stop
 * at all, which would pass without reading a page. `walks` names each walk by where it ran, and
 * the failure names each offending stop by that and by its description.
 */
export function expectNoUnnamedScrollStop(
  walks: Readonly<Record<string, readonly TabStop[]>>
): void {
  for (const [where, stops] of Object.entries(walks)) {
    expect(stops.length, `${where}: the Tab walk recorded no stop`).toBeGreaterThan(0);
  }
  const unnamed = Object.entries(walks).flatMap(([where, stops]) =>
    stops
      .filter((stop) => stop.scrollBox && !namedFittingly(stop))
      .map((stop) => `${where}: ${shownStop(stop)}`)
  );
  expect(
    unnamed,
    `${unnamed.length} Tab stop(s) that are boxes which scroll, with no fitting role or no name`
  ).toEqual([]);
}

/**
 * Fails unless `box` is one of the walk's `stops`, with a fitting role and an accessible name.
 * `what` names the box for the failure. Read it on the page `walkTabStops` walked, before any
 * load: a stop is found by its element.
 *
 * Chromium makes a box that holds a focusable control no Tab stop of its own, so a row that runs
 * there as well claims this only of a box the page itself puts in the tab order (`tabindex="0"`).
 */
export async function expectBoxIsNamedStop(
  stops: readonly TabStop[],
  box: Locator,
  what: string
): Promise<void> {
  const answer = await askIn(box, "box");
  const stop = stops.find((recorded) => recorded.id === answer.id);
  if (stop === undefined) {
    throw new Error(
      `${what}, ${answer.description}, is no stop of the Tab walk, whose stops are:\n` +
        stops.map(shownStop).join("\n")
    );
  }
  expect(
    namedFittingly(stop),
    `${what} is a Tab stop with no fitting role or no name: ${shownStop(stop)}`
  ).toBe(true);
}

/**
 * Fails unless one of the walk's `stops` is a box whose description holds `marker`, an attribute
 * the page puts on that box alone (`[data-editor-box]`), with a fitting role and an accessible
 * name. For a box the walk itself takes off the page, which `expectBoxIsNamedStop` cannot find
 * once it is gone: a row's editor box is drawn only while that row is edited, and Tab out of the
 * box ends the editing. `what` names the box for the failure.
 */
export function expectMarkedBoxIsNamedStop(
  stops: readonly TabStop[],
  marker: string,
  what: string
): void {
  const stop = stops.find((recorded) => recorded.description.includes(marker));
  if (stop === undefined) {
    throw new Error(
      `${what} is no stop of the Tab walk, no description of whose stops holds ${marker}; ` +
        `the stops are:\n${stops.map(shownStop).join("\n")}`
    );
  }
  expect(
    namedFittingly(stop),
    `${what} is a Tab stop with no fitting role or no name: ${shownStop(stop)}`
  ).toBe(true);
}

/** Why the sweep refuses `box`, or null where it passes.
 *
 *  A box with a `tabindex` of `-1` is out of the tab order, and its content has a keyboard path
 *  only through what it holds or through the keys of a tree: it passes where it holds a control
 *  Tab can reach, or where `rowKeysReach` holds: the page marked it `HELD_SCROLLER`, and a row
 *  is around it that does not hold the focus. One that holds no control and runs past its box
 *  is refused otherwise, since nothing then takes a reader to its end. Any other box passes only
 *  with a fitting role and a name. */
function refusal(box: SweptBox): string | null {
  if (box.keptOut) {
    if (box.holds !== null || box.rowKeysReach) return null;
    return "kept out with tabindex -1, holds no control and its content runs past it: no keyboard path";
  }
  if (namedFittingly(box)) return null;
  return box.holds === null
    ? "holds no control and its content runs past it"
    : `holds ${box.holds}`;
}

/**
 * Finds every box of `page` whose computed `overflow-x` or `overflow-y` is `auto` or `scroll`,
 * that is drawn (`checkVisibility`) and is neither a form control, nor the host of an editable
 * region, nor the viewport's own, in the document and its open shadow roots, and judges each:
 *
 * - a box that holds a control Tab can reach (a link, a button, a field, a `summary`, an element
 *   with a `tabindex`, an editable region; drawn, not disabled, not inert and not
 *   `tabindex="-1"`) passes only with `tabindex="-1"`, or with a fitting role and an accessible
 *   name, whether or not its content runs past it now: it takes the focus as soon as it does;
 * - a box that holds no such control takes the focus only while its content runs past it, so one
 *   that overflows now passes only with a fitting role and an accessible name, and one that does
 *   not passes. It does not pass with `tabindex="-1"`: kept out of the tab order, it holds nothing
 *   a reader can reach and its content has no keyboard path. The one exception is a scroller the
 *   page marks `HELD_SCROLLER` with a row (`[data-node-row]` or `[data-spec-cell]`) around it
 *   that does not hold the focus now (`reachedByRowKeys`, in `askIn`'s `sweep`).
 *
 * It also counts the boxes that hold no control, run past their box now, stay in the tab order
 * and sit inside a node's words (`stopsInWords`), so a row that visits a page for such a box can
 * assert the page drew one.
 *
 * It reads the page, in one call to it, until two reads two frames apart agree (`askIn`'s
 * `sweep`); `what` names the page for that wait's failure.
 */
export async function sweepScrollBoxes(page: Page, what: string): Promise<ScrollBoxSweep> {
  const { found, judged } = await askPage(page, "sweep", `the boxes that scroll on ${what}`);
  return {
    found,
    holdingControl: judged.filter((box) => box.holds !== null).length,
    overflowingEmpty: judged.filter((box) => box.holds === null).length,
    refused: judged.flatMap((box) => {
      const why = refusal(box);
      return why === null
        ? []
        : [
            `${box.description} (${roleAndName(box)}; ${why}` +
              `${box.around === null ? "" : `; inside ${box.around}`})`,
          ];
    }),
    stopsInWords: judged.filter((box) => box.holds === null && !box.keptOut && box.inWords).length,
  };
}

/** The way a box's content runs past it that `expectRunsPast` reads: sideways (`x`), up and down
 *  (`y`), or either. */
type OverflowAxis = "x" | "y" | "either";

/** What a failure of `expectRunsPast` calls the extent each axis reads. */
const AXIS_EXTENTS: Readonly<Record<OverflowAxis, string>> = {
  either: "box",
  x: "width",
  y: "height",
};

/**
 * Fails unless `box` is drawn, and its content runs past it on `axis` (`runsPast`, the default)
 * or does not, read until it holds: a table or a diagram lays itself out after the page has drawn
 * it, and a list grows as its reads answer. A box that scrolls and holds no control takes the
 * focus only while its content runs past it, so one that cannot is a box no reader lands on, and
 * a row reads this of the box it names before it walks the page. `what` names the box for the
 * failure.
 */
export async function expectRunsPast(
  box: Locator,
  what: string,
  { axis, runsPast = true }: { readonly axis: OverflowAxis; readonly runsPast?: boolean }
): Promise<void> {
  await expect(box, `${what} is not drawn`).toBeVisible();
  await expect
    .poll(
      async () => {
        const { tall, wide } = await askIn(box, "overflow");
        return { either: tall || wide, x: wide, y: tall }[axis];
      },
      {
        message: `${what}: its content ${runsPast ? "does not run" : "runs"} past its ${AXIS_EXTENTS[axis]}`,
      }
    )
    .toBe(runsPast);
}
