import { expect, type Locator, type Page } from "@playwright/test";

import { PARKED_SCROLLER } from "../web/src/components/scroll-box-names";
import { expectTimeout } from "./expect-timeout";

export interface TabStop {
  readonly id: number;
  readonly description: string;
  readonly role: string;
  readonly name: string;
  readonly scrollBox: boolean;
}

export interface ScrollBoxSweep {
  readonly found: number;
  readonly holdingControl: number;
  readonly overflowingEmpty: number;
  readonly stopsInWords: number;
  readonly refused: readonly string[];
}

interface SweptBox {
  readonly description: string;
  readonly role: string;
  readonly name: string;
  readonly keptOut: boolean;
  readonly inWords: boolean;
  readonly holds: string | null;
  readonly around: string | null;
  readonly rowKeysReach: boolean;
}

interface PageAnswers {
  readonly start: undefined;
  readonly startAtFocus: undefined;
  readonly focus: TabStop | null;
  readonly box: { readonly description: string; readonly id: number | null };
  readonly overflow: { readonly tall: boolean; readonly wide: boolean };
  readonly sweep: { readonly found: number; readonly judged: readonly SweptBox[] };
}

type PageRequest = keyof PageAnswers;

interface AskedOfPage {
  readonly asked: PageRequest;
  readonly parked: string;
  readonly settleMs: number;
  readonly what: string;
}

const UNFITTING_ROLES: Readonly<Record<string, true>> = {
  generic: true,
  none: true,
  presentation: true,
};

function namedFittingly({ name, role }: { readonly name: string; readonly role: string }): boolean {
  return UNFITTING_ROLES[role] !== true && name !== "";
}

function roleAndName({ name, role }: { readonly name: string; readonly role: string }): string {
  return `role ${role}, ${name === "" ? "no name" : `name "${name}"`}`;
}

function shownStop(stop: TabStop): string {
  return `${stop.description} (${roleAndName(stop)})`;
}

function askIn<K extends PageRequest>(
  target: Locator,
  request: K,
  what: string = request
): Promise<PageAnswers[K]> {
  const sent: AskedOfPage = {
    asked: request,
    parked: PARKED_SCROLLER,
    settleMs: expectTimeout,
    what,
  };
  return target.evaluate(async (element: Element, asking: AskedOfPage) => {
    const { asked, parked, settleMs, what } = asking;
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
      if (tag === "section") return name === "" ? "generic" : "region";
      if (tag === "form") return name === "" ? "generic" : "form";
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
    const firstControl = (box: Element): Element | null => {
      for (const control of box.querySelectorAll(`${NATIVE_CONTROLS}, ${EDITABLE}`)) {
        if (!control.matches(NATIVE_CONTROLS) && !editingHost(control)) continue;
        if (control.getAttribute("tabindex") === "-1") continue;
        if (control.matches(":disabled") || control.closest("[inert]") !== null) continue;
        if (drawn(control)) return control;
      }
      return null;
    };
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
    const reachedByRowKeys = (node: Element): boolean => {
      if (!node.hasAttribute(parked)) return false;
      const row = node.closest("[data-node-row], [data-spec-cell]");
      return row !== null && !row.contains(focused());
    };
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
          window.getSelection()?.collapse(document.body, 0);
          return undefined;
        }
        case "startAtFocus": {
          walks[WALK] = { ids: new WeakMap(), next: 0 };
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

function askPage<K extends PageRequest>(
  page: Page,
  request: K,
  what?: string
): Promise<PageAnswers[K]> {
  return askIn(page.locator(":root"), request, what);
}

const HELD_PRESSES = 8;

const BODY_PRESSES = 2;

const TEXT_THAT_KEEPS_TAB = '.ProseMirror[contenteditable="true"]:focus';

export async function walkTabStops(
  page: Page,
  {
    bound,
    from = "the page's start",
  }: { readonly bound: number; readonly from?: "the page's start" | "the focus" }
): Promise<readonly TabStop[]> {
  await askPage(page, from === "the focus" ? "startAtFocus" : "start");
  const stops: TabStop[] = [];
  let held: number | null = null;
  let presses = 0;
  for (let pressed = 1; pressed <= bound; pressed += 1) {
    if ((await page.locator(TEXT_THAT_KEEPS_TAB).count()) > 0) {
      await page.keyboard.press("Control+m");
    }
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

export async function tabStopFor(
  stops: readonly TabStop[],
  box: Locator,
  what: string
): Promise<TabStop> {
  const answer = await askIn(box, "box");
  const stop = stops.find((recorded) => recorded.id === answer.id);
  if (stop === undefined) {
    throw new Error(
      `${what}, ${answer.description}, is no stop of the Tab walk, whose stops are:\n` +
        stops.map(shownStop).join("\n")
    );
  }
  return stop;
}

export async function expectBoxIsNamedStop(
  stops: readonly TabStop[],
  box: Locator,
  what: string
): Promise<void> {
  const stop = await tabStopFor(stops, box, what);
  expect(
    namedFittingly(stop),
    `${what} is a Tab stop with no fitting role or no name: ${shownStop(stop)}`
  ).toBe(true);
}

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

type OverflowAxis = "x" | "y" | "either";

const AXIS_EXTENTS: Readonly<Record<OverflowAxis, string>> = {
  either: "box",
  x: "width",
  y: "height",
};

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
