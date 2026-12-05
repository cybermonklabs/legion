/**
 * The page's own clock for an awaited save (`backlink-count-pages.e2e.ts`'s `awaited saves`): a
 * watch installed in the page as the last step before the act's last input, which stamps on the
 * page's `performance.now()` timeline the input event and the frame that draws the act's result,
 * so every act is timed by one clock and by no poll.
 *
 * Node's time to the act's locator expects is not the page's: a Playwright 1.64.1 expect checks
 * its locator once and then again after 0, 20, 50, 100, 100 and 500 ms
 * (`retryWithProgressAndBackoff`), so a result drawn just after a check is seen up to 50 or 100 ms
 * late (dispatch://INFRA-6776).
 *
 * What the watch stamps (`DrawnStamps`):
 *
 * - **The input.** The first `click`, `keydown` or `paste` after the install, by capturing
 *   listeners on `document`, which run before React's own listener on its root. Its stamp is the
 *   event's own `timeStamp`, for every act and on both servers (`CLICK_STAMP`), with its type. A
 *   press the watch makes itself (`DrawnWhen.opens`) is no input.
 * - **The drawn result.** A `MutationObserver` on the whole document (`subtree`, `childList`,
 *   `attributes`, `characterData`) evaluates the act's condition (`DrawnWhen`) at each of its
 *   callbacks. At the first callback where it holds, that moment is `changed_at`, and an animation
 *   frame is asked for: where the condition still holds in that frame's callback, the frame that
 *   draws it, its moment is `drawn_at` and the watch settles; where it does not, `changed_at` is
 *   dropped and the watch goes on.
 *
 * The read awaits a promise in the page that settles at `drawn_at`, so Node polls nothing, and
 * then stops the listeners and the observer. Each fault is an error that names the run: the
 * condition already holds at the install (the result was drawn before the input); no input event
 * was recorded; no drawn result was recorded within `DRAWN_TIMEOUT_MS` of the read; and the
 * condition no longer holds once the act's own locator expects have passed (`DrawnWatch.agree`),
 * so a condition that drifted from them cannot pass in silence.
 *
 * A condition is data: JSON that one fixed function in the page evaluates, with no `eval` and no
 * `new Function`. Each part names elements as a Playwright locator does (`DrawnTarget`) and holds
 * where the act's expect on that locator would pass (`toBeVisible`, `toBeHidden`, `toHaveCount`,
 * `toContainText`, `toHaveValue` below). Shown is what `toBeVisible` means: a non-empty box, not
 * `visibility: hidden`, and `Element.checkVisibility()`, as Playwright's `isElementVisible` reads
 * it. A text is Playwright's: an element's text nodes and its children's, with no script or style,
 * its white space collapsed. A role's accessible name is read more simply than Playwright reads it
 * (`DrawnTarget.name`), and `agree` is what holds the two to each other.
 */

import type { Page } from "@playwright/test";

/** Which stamp of the input an act's time starts from: the event's own, for every act on both
 *  servers. */
const CLICK_STAMP = "event.timeStamp";

/** How long the read waits for the drawn result before it fails the run naming the condition. */
const DRAWN_TIMEOUT_MS = 30_000;

/** A test of a text, as Playwright reads a string or a pattern, each with its white space
 *  collapsed first: `exact` the whole text, case kept (`exact: true`); `has` a part of it in any
 *  case (a string with no `exact`, and `hasText`); `pattern` a regular expression's source, with no
 *  flags. */
export type TextTest =
  | { readonly exact: string }
  | { readonly has: string }
  | { readonly pattern: string };

/**
 * The elements a part reads, as a Playwright locator names them: those `css` matches, inside the
 * elements `within` names where it is given (a chained locator) and else in the document, in
 * document order, each kept by every filter it gives, and with `first` only the first kept.
 */
export interface DrawnTarget {
  readonly css: string;
  readonly within?: DrawnTarget;
  /** Keeps an element that is shown, as Playwright's `:visible` does. */
  readonly visible?: boolean;
  /** Keeps an element the accessibility tree holds, as `getByRole` does: none that is not shown
   *  by its style, nor one inside `display: none` or under `aria-hidden="true"`. */
  readonly accessible?: boolean;
  /** Keeps an element whose accessible name passes: the text of the elements its
   *  `aria-labelledby` names, else its `aria-label`, else a field's labels, `title` or
   *  `placeholder`, else its own text with no part hidden from assistive technology where its
   *  role takes a name from its content (`fromContent`), else its `title`. */
  readonly name?: TextTest;
  /** Whether the role `name` reads takes a name from its content, as Playwright's `button` and
   *  `link` do; `byRole` sets it from the role. */
  readonly fromContent?: boolean;
  /** Keeps an element whose text passes (`hasText`, or `getByText`'s exact text). */
  readonly text?: TextTest;
  /** Keeps an element that holds one this names, itself included (Playwright's `has`). */
  readonly holding?: Omit<DrawnTarget, "first" | "within">;
  readonly first?: boolean;
}

/** What a part's elements must be, by the Playwright expect it stands for. Each one but `count`
 *  wants one element, as a locator with no `first` is strict. */
export type DrawnTest =
  | { readonly is: "count"; readonly count: number }
  | { readonly is: "hidden" }
  | { readonly is: "text"; readonly contains: string }
  | { readonly is: "value"; readonly pattern: string }
  | { readonly is: "visible" };

/** One part of a condition: its elements, and what they must be. */
export interface DrawnPart {
  readonly target: DrawnTarget;
  readonly test: DrawnTest;
}

/** The condition that an act's result is drawn, which holds where every part holds. */
export interface DrawnWhen {
  /** A short sentence the run's line prints, and every fault names. */
  readonly name: string;
  readonly parts: readonly DrawnPart[];
  /** Where the result shows only in a list a press opens, as the Version list does: the watch
   *  presses `press` itself, as a synthetic `click()`, at the first frame where every part of
   *  `when` holds, and only from then reads `parts`. */
  readonly opens?: { readonly press: DrawnTarget; readonly when: readonly DrawnPart[] };
}

/** What the watch stamped, in ms of the page's `performance.now()`. */
export interface DrawnStamps {
  readonly click_stamp: typeof CLICK_STAMP;
  /** The input event's type: `click`, `keydown` or `paste`. */
  readonly input: string;
  /** The input event's own `timeStamp`. */
  readonly input_at: number;
  /** The condition's name. */
  readonly drawn: string;
  /** The observer callback that found the condition holding and asked for the frame that drew
   *  it. */
  readonly changed_at: number;
  /** The frame after it, which draws the result. */
  readonly drawn_at: number;
}

/** A watch installed in the page (`watchDrawn`). */
export interface DrawnWatch {
  /** Waits in the page until the result is drawn, stops the watch, and answers its stamps. */
  readonly read: () => Promise<DrawnStamps>;
  /** Fails unless the condition holds now, once the act's own locator expects have passed. */
  readonly agree: () => Promise<void>;
  /** The page's `performance.now()` sampled as the install's last step, so right before the
   *  act's input. */
  readonly installedAt: number;
}

/** What the watch keeps in the page, by `performance.now()`, until it is read. */
interface DrawnRecord {
  changed_at: number | null;
  drawn_at: number | null;
  fault: string | null;
  input: string | null;
  input_at: number | null;
}

interface DrawnWatchWindow extends Window {
  __dispatchDrawnWatch?:
    | {
        readonly holds: () => boolean;
        readonly record: DrawnRecord;
        readonly settled: Promise<void>;
        readonly stop: () => void;
      }
    | undefined;
}

/** The roles a condition names, each by the elements that take it with no `role` of their own
 *  and those whose `role` names it. A form and a section take theirs only with a name, which every
 *  condition gives them. */
const ROLE_SELECTORS = {
  button:
    'button:not([role]), input[type="button"]:not([role]), input[type="submit"]:not([role]), [role="button"]',
  dialog: 'dialog:not([role]), [role="dialog"]',
  form: 'form:not([role]), [role="form"]',
  link: 'a[href]:not([role]), area[href]:not([role]), [role="link"]',
  list: 'ol:not([role]), ul:not([role]), menu:not([role]), [role="list"]',
  listbox: '[role="listbox"]',
  region: 'section:not([role]), [role="region"]',
  textbox:
    'textarea:not([role]), input:not([type]):not([role]), input[type="text"]:not([role]), input[type="email"]:not([role]), input[type="tel"]:not([role]), input[type="url"]:not([role]), [role="textbox"]',
  tree: '[role="tree"]',
} as const;

/** `value` as a CSS string: JSON's escapes of `"` and `\` are CSS's too. */
export function cssString(value: string): string {
  return JSON.stringify(value);
}

/** The elements `css` matches, as `page.locator(css)` names them. */
export function byCss(css: string, more: Omit<DrawnTarget, "css"> = {}): DrawnTarget {
  return { ...more, css };
}

/** The element whose `data-testid` is `id`, as `getByTestId(id)` names it. */
export function byTestId(id: string, more: Omit<DrawnTarget, "css"> = {}): DrawnTarget {
  return byCss(`[data-testid=${cssString(id)}]`, more);
}

/** The elements of `role` whose accessible name passes `name`, as `getByRole(role, { name })`
 *  names them: of these roles, a `button`'s and a `link`'s name is read from their content where
 *  no label gives one, as Playwright reads it. */
export function byRole(
  role: keyof typeof ROLE_SELECTORS,
  name: TextTest,
  more: Omit<DrawnTarget, "accessible" | "css" | "fromContent" | "name"> = {}
): DrawnTarget {
  return {
    ...more,
    accessible: true,
    css: ROLE_SELECTORS[role],
    fromContent: role === "button" || role === "link",
    name,
  };
}

/** Holds where `expect(target).toBeVisible()` would pass. */
export function toBeVisible(target: DrawnTarget): DrawnPart {
  return { target, test: { is: "visible" } };
}

/** Holds where `expect(target).toBeHidden()` would pass: no element, or one not shown. */
export function toBeHidden(target: DrawnTarget): DrawnPart {
  return { target, test: { is: "hidden" } };
}

/** Holds where `expect(target).toHaveCount(count)` would pass; with 0, the elements are gone. */
export function toHaveCount(target: DrawnTarget, count: number): DrawnPart {
  return { target, test: { count, is: "count" } };
}

/** Holds where `expect(target).toContainText(contains)` would pass: the text holds it, case kept. */
export function toContainText(target: DrawnTarget, contains: string): DrawnPart {
  return { target, test: { contains, is: "text" } };
}

/** Holds where `expect(target).toHaveValue(pattern)` would pass: a field's value matches it. */
export function toHaveValue(target: DrawnTarget, pattern: RegExp): DrawnPart {
  if (pattern.flags !== "") throw new Error(`the pattern ${pattern} takes no flags here`);
  return { target, test: { is: "value", pattern: pattern.source } };
}

/**
 * Installs the watch of `when` in `page`, untimed, as the last step before the act's last input,
 * and answers what reads it. `run` names the run in every fault. Fails at once where `when`
 * already holds, since the result was then drawn before the input.
 */
export async function watchDrawn(page: Page, run: string, when: DrawnWhen): Promise<DrawnWatch> {
  const installedAt = await page.evaluate(
    ({ run, when }) => {
      /** Playwright's white space: no zero-width space or soft hyphen, the rest collapsed. */
      const normal = (text: string): string =>
        text
          .replace(/[\u200b\u00ad]/g, "")
          .trim()
          .replace(/\s+/g, " ");
      const passes = (raw: string, test: TextTest): boolean => {
        const text = normal(raw);
        if ("exact" in test) return text === normal(test.exact);
        if ("has" in test) return text.toLowerCase().includes(normal(test.has).toLowerCase());
        return new RegExp(test.pattern).test(text);
      };
      /** Playwright's text of a node: its text nodes and its children's, a button input's value
       *  and a shadow root's, with no script or style. */
      function textOf(node: Node): string {
        if (node instanceof HTMLInputElement && ["button", "reset", "submit"].includes(node.type)) {
          return node.value;
        }
        if (node instanceof Element && ["NOSCRIPT", "SCRIPT", "STYLE"].includes(node.nodeName)) {
          return "";
        }
        let text = "";
        for (let child = node.firstChild; child !== null; child = child.nextSibling) {
          if (child.nodeType === Node.TEXT_NODE) text += child.nodeValue ?? "";
          else if (child.nodeType === Node.ELEMENT_NODE) text += textOf(child);
        }
        if (node instanceof Element && node.shadowRoot !== null) text += textOf(node.shadowRoot);
        return text;
      }
      /** Whether `element`'s style shows it, as Playwright's `isElementVisible` reads a style:
       *  `Element.checkVisibility()`, and not `visibility: hidden` or `collapse`. */
      const styleShows = (element: Element): boolean =>
        element.checkVisibility({ visibilityProperty: true });
      /** Playwright's `isElementVisible`: a `display: contents` element is shown where a child
       *  element is or a child text draws a non-empty box, and any other where its style shows it
       *  and its box is not empty. */
      function shown(element: Element): boolean {
        const style = getComputedStyle(element);
        if (style.display === "contents") {
          for (let child = element.firstChild; child !== null; child = child.nextSibling) {
            if (child instanceof Element) {
              if (shown(child)) return true;
              continue;
            }
            if (child.nodeType !== Node.TEXT_NODE) continue;
            const range = document.createRange();
            range.selectNode(child);
            const box = range.getBoundingClientRect();
            if (box.width > 0 && box.height > 0) return true;
          }
          return false;
        }
        if (!styleShows(element)) return false;
        const box = element.getBoundingClientRect();
        return box.width > 0 && box.height > 0;
      }
      /** Whether `element` leaves itself out of the accessibility tree: by `aria-hidden` or by
       *  `display: none`, each of which holds for everything inside it too. */
      const leftOut = (element: Element): boolean =>
        element.getAttribute("aria-hidden")?.toLowerCase() === "true" ||
        getComputedStyle(element).display === "none";
      /** Whether `getByRole` leaves `element` out, as hidden from assistive technology. A
       *  `display: contents` element has no box of its own for the style check to read, so each
       *  ancestor is read for both ways out; any other that passes the style check has a box, so
       *  no ancestor is `display: none`, and only `aria-hidden` is left to read. */
      const ariaHidden = (element: Element): boolean => {
        const contents = getComputedStyle(element).display === "contents";
        if (!contents && !styleShows(element)) return true;
        for (let at: Element | null = element; at !== null; at = at.parentElement) {
          if (contents ? leftOut(at) : at.getAttribute("aria-hidden")?.toLowerCase() === "true") {
            return true;
          }
        }
        return false;
      };
      /** The text of `node` that names it from its content: no part left out of the tree. */
      function contentText(node: Node): string {
        let text = "";
        for (let child = node.firstChild; child !== null; child = child.nextSibling) {
          if (child.nodeType === Node.TEXT_NODE) text += child.nodeValue ?? "";
          else if (child instanceof HTMLImageElement) text += leftOut(child) ? "" : child.alt;
          else if (child instanceof Element && !leftOut(child)) text += contentText(child);
        }
        return text;
      }
      /** The accessible name of `element`, which its own content gives only where `fromContent`
       *  (`DrawnTarget.name`). */
      const nameOf = (element: Element, fromContent: boolean): string => {
        const named = (element.getAttribute("aria-labelledby") ?? "").split(/\s+/).flatMap((id) => {
          const label = id === "" ? null : document.getElementById(id);
          return label === null ? [] : [textOf(label)];
        });
        if (named.length > 0) return named.join(" ");
        const label = element.getAttribute("aria-label") ?? "";
        if (label.trim() !== "") return label;
        if (
          element instanceof HTMLInputElement ||
          element instanceof HTMLTextAreaElement ||
          element instanceof HTMLSelectElement
        ) {
          const labels = [...(element.labels ?? [])].map(textOf);
          if (labels.length > 0) return labels.join(" ");
          return element.title || (element.getAttribute("placeholder") ?? "");
        }
        return (fromContent ? contentText(element) : "") || element.getAttribute("title") || "";
      };
      function keeps(target: Omit<DrawnTarget, "first" | "within">, element: Element): boolean {
        const { holding } = target;
        return (
          (target.name === undefined ||
            passes(nameOf(element, target.fromContent === true), target.name)) &&
          (target.text === undefined || passes(textOf(element), target.text)) &&
          (target.visible !== true || shown(element)) &&
          (target.accessible !== true || !ariaHidden(element)) &&
          (holding === undefined ||
            [
              ...(element.matches(holding.css) ? [element] : []),
              ...element.querySelectorAll(holding.css),
            ].some((inner) => keeps(holding, inner)))
        );
      }
      function resolve(target: DrawnTarget): Element[] {
        const scopes: readonly ParentNode[] =
          target.within === undefined ? [document] : resolve(target.within);
        const found = new Set<Element>();
        for (const scope of scopes) {
          for (const element of scope.querySelectorAll(target.css)) found.add(element);
        }
        const ordered = [...found];
        // Each scope's matches come in document order already; only a union of several is not.
        if (scopes.length > 1) {
          ordered.sort((a, b) =>
            a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
          );
        }
        const kept = ordered.filter((element) => keeps(target, element));
        return target.first === true ? kept.slice(0, 1) : kept;
      }
      function holdsPart({ target, test }: DrawnPart): boolean {
        const found = resolve(target);
        const one = found.length === 1 ? found[0] : undefined;
        switch (test.is) {
          case "count":
            return found.length === test.count;
          case "hidden":
            return found.length === 0 || (one !== undefined && !shown(one));
          case "text":
            return one !== undefined && normal(textOf(one)).includes(normal(test.contains));
          case "value":
            return (
              (one instanceof HTMLInputElement ||
                one instanceof HTMLTextAreaElement ||
                one instanceof HTMLSelectElement) &&
              new RegExp(test.pattern).test(one.value)
            );
          case "visible":
            return one !== undefined && shown(one);
        }
      }
      const holds = (parts: readonly DrawnPart[]): boolean => parts.every(holdsPart);

      if (holds(when.parts)) {
        throw new Error(
          `${run}: ${when.name} already holds at the install, so the result was drawn before the input`
        );
      }
      if (when.opens !== undefined && holds(when.opens.when)) {
        throw new Error(
          `${run}: the list ${when.name} reads would be opened at the install, before the input`
        );
      }
      const record: DrawnRecord = {
        changed_at: null,
        drawn_at: null,
        fault: null,
        input: null,
        input_at: null,
      };
      const settled = Promise.withResolvers<void>();
      /** `step`, run where the watch has not settled yet: a step that throws settles it with the
       *  fault, so the read fails at once rather than at its deadline. */
      const guarded = (step: () => void) => () => {
        if (record.drawn_at !== null || record.fault !== null) return;
        try {
          step();
        } catch (error) {
          record.fault = `${run}: ${when.name} could not be read: ${String(error)}`;
          settled.resolve();
        }
      };
      // The press the watch makes itself, which no act's input is.
      let pressing = false;
      let opened = when.opens === undefined;
      let opening = false;
      const check = guarded(() => {
        const { opens } = when;
        if (!opened && opens !== undefined) {
          if (opening || !holds(opens.when)) return;
          opening = true;
          requestAnimationFrame(
            guarded(() => {
              opening = false;
              if (!holds(opens.when)) return;
              const presses = resolve(opens.press);
              const [press] = presses;
              if (presses.length !== 1 || !(press instanceof HTMLElement)) {
                throw new Error(
                  `the press that opens its list found ${presses.length} elements, want one`
                );
              }
              opened = true;
              pressing = true;
              press.click();
              pressing = false;
            })
          );
          return;
        }
        if (record.changed_at !== null || !holds(when.parts)) return;
        record.changed_at = performance.now();
        requestAnimationFrame(
          guarded(() => {
            if (holds(when.parts)) {
              record.drawn_at = performance.now();
              settled.resolve();
            } else {
              record.changed_at = null;
            }
          })
        );
      });
      const onInput = (event: Event) => {
        if (pressing || record.input !== null) return;
        record.input = event.type;
        record.input_at = event.timeStamp;
      };
      const inputs = ["click", "keydown", "paste"] as const;
      for (const type of inputs) document.addEventListener(type, onInput, { capture: true });
      const observer = new MutationObserver(check);
      observer.observe(document.documentElement, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      (window as DrawnWatchWindow).__dispatchDrawnWatch = {
        holds: () => holds(when.parts),
        record,
        settled: settled.promise,
        stop: () => {
          observer.disconnect();
          for (const type of inputs) {
            document.removeEventListener(type, onInput, { capture: true });
          }
        },
      };
      // The page's clock as the install's last step, so the caller pairs it with its own clock
      // read right after (`DrawnWatch.installedAt`).
      return performance.now();
    },
    { run, when }
  );
  return {
    agree: async () => {
      await page.evaluate(
        ({ name, run }) => {
          const held = window as DrawnWatchWindow;
          const watch = held.__dispatchDrawnWatch;
          if (watch === undefined) throw new Error(`${run}: the page holds no watch of ${name}`);
          held.__dispatchDrawnWatch = undefined;
          if (!watch.holds()) {
            throw new Error(
              `${run}: ${name} does not hold once the act's own locator expects have passed, so it drifted from them`
            );
          }
        },
        { name: when.name, run }
      );
    },
    installedAt,
    read: async () => {
      const stamps = await page.evaluate(
        async ({ name, run, timeoutMs }) => {
          const watch = (window as DrawnWatchWindow).__dispatchDrawnWatch;
          if (watch === undefined) throw new Error(`${run}: the page holds no watch of ${name}`);
          // The read's deadline, past which the run fails naming the condition; it waits for
          // nothing, since the watch settles the moment the result is drawn.
          const late = Promise.withResolvers<void>();
          const timer = window.setTimeout(late.resolve, timeoutMs);
          await Promise.race([watch.settled, late.promise]);
          window.clearTimeout(timer);
          watch.stop();
          const { changed_at, drawn_at, fault, input, input_at } = watch.record;
          if (fault !== null) throw new Error(fault);
          if (changed_at === null || drawn_at === null) {
            throw new Error(
              `${run}: no drawn result was recorded within ${timeoutMs / 1000} s of the save: ${name} never held`
            );
          }
          if (input === null || input_at === null) {
            throw new Error(
              `${run}: no input event (click, keydown or paste) was recorded before ${name}`
            );
          }
          return { changed_at, drawn_at, input, input_at };
        },
        { name: when.name, run, timeoutMs: DRAWN_TIMEOUT_MS }
      );
      return { click_stamp: CLICK_STAMP, drawn: when.name, ...stamps };
    },
  };
}
