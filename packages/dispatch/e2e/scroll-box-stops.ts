/** How a browser row reads the boxes that scroll on a page, and the Tab stops they make
 *  (dispatch://INFRA-5614).
 *
 *  Firefox makes a box that scrolls a Tab stop of its own, whether or not it holds controls;
 *  Chromium does so only for one that holds no focusable control and whose content runs past it
 *  (`e2e/playwright.config.ts`, the clause above the `firefox` project). So every such box must
 *  have a fitting role and an accessible name, or be kept from taking the focus
 *  (`tabindex="-1"`) where its controls are reachable without it. Three readers check that rule:
 *
 *  - `walkTabStops` presses Tab from the start of the page and records each element the focus
 *    rests on: what it is, its role, its accessible name, and whether it is a box that scrolls.
 *  - `expectNoUnnamedScrollStop` fails on each stop of one or more walks that is a box that
 *    scrolls with no fitting role or no name; `expectBoxIsNamedStop` fails unless a given box is
 *    a stop of a walk, with a fitting role and a name.
 *  - `sweepScrollBoxes` finds every box of the page whose computed overflow scrolls, by style
 *    rather than by a list of sites, and refuses each one that can take the focus with no fitting
 *    role or no name.
 *
 *  Everything the page answers is read by one function, `readInPage`, which runs in the page:
 *  Playwright sends a function to the page as its source, so the helpers it calls are declared
 *  inside it. */

import { expect, type Locator, type Page } from "@playwright/test";

import { settledValue } from "./settled";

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
  /** Each box that can take the focus with no fitting role or no name, described so a reader can
   *  find it: what it is, its role and name, what it holds, and the nearest box around it that
   *  carries an `id` or a `data-testid`. */
  readonly refused: readonly string[];
}

/** What `readInPage` is asked for: to start a Tab walk in the page's document, the element the
 *  focus rests on, the walk's number for the box it runs on, or the sweep. */
type PageRequest =
  | { readonly kind: "start" }
  | { readonly kind: "focus" }
  | { readonly kind: "box" }
  | { readonly kind: "sweep" };

/** A box the sweep judges, as the page reads it: one that scrolls, is drawn, and holds a control
 *  or overflows now. */
interface SweptBox {
  readonly description: string;
  readonly role: string;
  readonly name: string;
  /** Whether its own `tabindex` is `-1`, which keeps it from taking the focus. */
  readonly keptOut: boolean;
  /** The first control inside it that Tab can reach, described with its first words; null where
   *  it holds none, and then its content runs past it. */
  readonly holds: string | null;
  /** The nearest element around it that carries an `id` or a `data-testid`, described. */
  readonly around: string | null;
}

/** What `readInPage` answers, one shape for each request, carrying the request's own `kind`. */
type PageAnswer =
  | { readonly kind: "start" }
  | { readonly kind: "focus"; readonly stop: TabStop | null }
  | { readonly kind: "box"; readonly description: string; readonly id: number | null }
  | { readonly kind: "sweep"; readonly found: number; readonly judged: readonly SweptBox[] };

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
 * Answers `request` in the page, on `target`: the element a locator resolved, which only the
 * `box` request reads. Runs in the page, so everything it calls is declared here.
 *
 * A Tab walk numbers each element the focus rests on in a `WeakMap` it keeps on `window`, which
 * a new document drops. It writes nothing into the page's DOM: the editor reads a change to its
 * DOM as an edit (packages/dispatch/AGENTS.md).
 */
function readInPage(target: Element, request: PageRequest): PageAnswer {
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

  const drawn = (element: Element): boolean =>
    element.checkVisibility({ visibilityProperty: true });
  const editingHost = (element: Element): boolean =>
    element instanceof HTMLElement &&
    element.isContentEditable &&
    !(element.parentElement?.isContentEditable ?? false);
  // The root's overflow scrolls the viewport, and so does the body's while the root's is
  // `visible`: neither box is a Tab stop of its own.
  const viewport = (element: Element): boolean => {
    if (element === document.documentElement) return true;
    if (element !== document.body) return false;
    const root = getComputedStyle(document.documentElement);
    return root.overflowX === "visible" && root.overflowY === "visible";
  };
  const scrollBox = (element: Element): boolean => {
    if (FORM_CONTROLS[element.localName] || editingHost(element) || viewport(element)) {
      return false;
    }
    const style = getComputedStyle(element);
    return [style.overflowX, style.overflowY].some(
      (overflow) => overflow === "auto" || overflow === "scroll"
    );
  };
  const textOf = (element: Element | null): string =>
    (element?.textContent ?? "").replace(/\s+/g, " ").trim();
  const nameOf = (element: Element): string => {
    const root = element.getRootNode();
    const scope = root instanceof ShadowRoot ? root : document;
    const labelled = (element.getAttribute("aria-labelledby") ?? "")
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
    const label = (element.getAttribute("aria-label") ?? "").replace(/\s+/g, " ").trim();
    if (label !== "") return label;
    return element instanceof HTMLTableElement ? textOf(element.caption) : "";
  };
  const roleOf = (element: Element, name: string): string => {
    const explicit = (element.getAttribute("role") ?? "").trim().split(/\s+/)[0] ?? "";
    if (explicit !== "") return explicit.toLowerCase();
    const tag = element.localName;
    // A section or a form is a landmark only while it has a name (HTML-AAM).
    if (tag === "section") return name === "" ? "generic" : "region";
    if (tag === "form") return name === "" ? "generic" : "form";
    // A header or a footer inside sectioning content is no landmark.
    if (tag === "header" || tag === "footer") {
      if (element.parentElement?.closest(SECTIONING) != null) return "generic";
      return tag === "header" ? "banner" : "contentinfo";
    }
    if (tag === "a" || tag === "area") return element.hasAttribute("href") ? "link" : "generic";
    return IMPLICIT_ROLES[tag] ?? "generic";
  };
  const describe = (element: Element): string => {
    const parts = [element.localName];
    if (element.id !== "") parts.push(`#${element.id}`);
    const testId = element.getAttribute("data-testid");
    if (testId !== null) parts.push(`[data-testid=${testId}]`);
    for (const { name, value } of [...element.attributes]) {
      if (!name.startsWith("data-") || name === "data-testid") continue;
      parts.push(value !== "" && value.length <= 40 ? `[${name}=${value}]` : `[${name}]`);
    }
    const classes = [...element.classList];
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
      for (const element of root.querySelectorAll("*")) {
        found.push(element);
        if (element.shadowRoot !== null) visit(element.shadowRoot);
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

  switch (request.kind) {
    case "start": {
      walks[WALK] = { ids: new WeakMap(), next: 0 };
      const active = focused();
      if (active instanceof HTMLElement || active instanceof SVGElement) active.blur();
      window.getSelection()?.removeAllRanges();
      return { kind: "start" };
    }
    case "focus": {
      const active = focused();
      if (active === null || active === document.body || active === document.documentElement) {
        return { kind: "focus", stop: null };
      }
      const walk = walks[WALK];
      if (walk === undefined) throw new Error("no Tab walk was started in this document");
      let id = walk.ids.get(active);
      if (id === undefined) {
        id = walk.next;
        walk.next += 1;
        walk.ids.set(active, id);
      }
      const name = nameOf(active);
      return {
        kind: "focus",
        stop: {
          description: describe(active),
          id,
          name,
          role: roleOf(active, name),
          scrollBox: scrollBox(active),
        },
      };
    }
    case "box":
      return {
        description: describe(target),
        id: walks[WALK]?.ids.get(target) ?? null,
        kind: "box",
      };
    case "sweep": {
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
          keptOut: box.getAttribute("tabindex") === "-1",
          name,
          role: roleOf(box, name),
        });
      }
      return { found, judged, kind: "sweep" };
    }
  }
}

/** Asks `readInPage` for `request` on `page`'s document. */
function askPage(page: Page, request: PageRequest): Promise<PageAnswer> {
  return page.locator(":root").evaluate(readInPage, request);
}

/** The element the focus rests on in `page`, as a stop, or null where it rests on the body. */
async function focusedStop(page: Page): Promise<TabStop | null> {
  const answer = await askPage(page, { kind: "focus" });
  if (answer.kind !== "focus") throw new Error(`the page answered ${answer.kind} for the focus`);
  return answer.stop;
}

/**
 * Presses Tab from the start of `page` and answers each stop the focus rests on, in order.
 *
 * It blurs the focused element first, so the walk starts where a reader who has focused nothing
 * starts. After each press the focus is read until two reads a poll apart agree (`settledValue`),
 * since a page can move the focus on from where the key put it. The walk ends when the focus
 * comes back to a stop it recorded, or rests on the page's body for the second time: Tab past the
 * last stop leaves the page, and the next comes back to the first. That stop need not be the
 * walk's first, since a page can take the focus back while nothing holds it (the new issue page
 * gives it to a row, `focusThePage` in `e2e/issue-page-g.ts`), and the walk then comes back to
 * that row. It fails when `bound` presses end neither way, rather than answer part of the page.
 *
 * The stops' ids hold for this document only: read a box against them before anything loads the
 * page again.
 */
export async function walkTabStops(
  page: Page,
  { bound }: { readonly bound: number }
): Promise<readonly TabStop[]> {
  await askPage(page, { kind: "start" });
  const stops: TabStop[] = [];
  let bodies = 0;
  for (let pressed = 1; pressed <= bound; pressed += 1) {
    await page.keyboard.press("Tab");
    const stop = await settledValue(`the focus after Tab ${pressed}`, () => focusedStop(page));
    if (stop === null) {
      bodies += 1;
      if (bodies === 2) return stops;
      continue;
    }
    if (stops.some((recorded) => recorded.id === stop.id)) return stops;
    stops.push(stop);
  }
  throw new Error(
    `the Tab walk pressed Tab ${bound} times and the focus came back neither to a stop it ` +
      `recorded nor to the page's body twice, after ${stops.length} stops: raise the bound`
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
  const answer = await box.evaluate(readInPage, { kind: "box" } as const);
  if (answer.kind !== "box") throw new Error(`the page answered ${answer.kind} for ${what}`);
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
 * Finds every box of `page` whose computed `overflow-x` or `overflow-y` is `auto` or `scroll`,
 * that is drawn (`checkVisibility`) and is neither a form control, nor the host of an editable
 * region, nor the viewport's own, in the document and its open shadow roots, and judges each:
 *
 * - a box that holds a control Tab can reach (a link, a button, a field, a `summary`, an element
 *   with a `tabindex`, an editable region; drawn, not disabled, not inert and not
 *   `tabindex="-1"`) passes only with `tabindex="-1"`, or with a fitting role and an accessible
 *   name, whether or not its content runs past it now: it takes the focus as soon as it does;
 * - a box that holds no such control takes the focus only while its content runs past it, so one
 *   that overflows now passes only on the same terms, and one that does not passes.
 *
 * The page is read until two reads a poll apart agree (`settledValue`); `what` names the page for
 * that wait's failure.
 */
export async function sweepScrollBoxes(page: Page, what: string): Promise<ScrollBoxSweep> {
  const { found, judged } = await settledValue(`the boxes that scroll on ${what}`, async () => {
    const answer = await askPage(page, { kind: "sweep" });
    if (answer.kind !== "sweep") throw new Error(`the page answered ${answer.kind} for the sweep`);
    return answer;
  });
  return {
    found,
    holdingControl: judged.filter((box) => box.holds !== null).length,
    overflowingEmpty: judged.filter((box) => box.holds === null).length,
    refused: judged
      .filter((box) => !box.keptOut && !namedFittingly(box))
      .map(
        (box) =>
          `${box.description} (${roleAndName(box)}; ` +
          `${box.holds === null ? "holds no control and its content runs past it" : `holds ${box.holds}`}` +
          `${box.around === null ? "" : `; inside ${box.around}`})`
      ),
  };
}
