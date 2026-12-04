/**
 * What a control row reads to hold a pill on its shared shape (INFRA-7677, R2). A pill takes its
 * shape from `components/` (`Pill.tsx`, `Chip.tsx`), and a host utility that set a padding, a font
 * size or a line height over that shape would draw a second pill under the shared name. So a row
 * expects every token of the shape on the element, and the element's sizing tokens to be exactly
 * the shape's (`expectShape`). A row also reaches its control by Tab from the stop before it
 * (`stopBefore`), so a control left out of the Tab order fails. The guard
 * `components/pill-shapes.test.ts` reads a class string's tokens and utilities here too
 * (`classTokens`, `utilityOf`).
 */

import { expect } from "bun:test";

/** The class tokens of `className`, in their order. */
export function classTokens(className: string): string[] {
  return className.split(/\s+/).filter((token) => token !== "");
}

/** A padding (`p-`, `px-`, `py-`, `pt-`, `pr-`, `pb-`, `pl-`, `ps-`, `pe-`), a font size
 *  (`text-xs` to `text-9xl`, or `text-[<n>px]` and `text-[<n>rem]`, with or without a line
 *  height after a `/`) or a line height (`leading-`). */
const SIZING_UTILITY =
  /^(?:p[xytrblse]?-|leading-|text-(?:xs|sm|base|lg|[2-9]?xl|\[\d+(?:\.\d+)?(?:px|rem)\])(?:\/\S+)?$)/;

/** The utility a class token sets: the token with its variants taken off (everything up to its
 *  last `:` outside square brackets and parentheses, as `md:`, `hover:` and `[&>*]:`), then its
 *  important mark, before or after, and its negative sign. `md:-px-1` and `[&>*]:px-2!` set
 *  `px-1` and `px-2`. A closing bracket with no opening one before it is read as text, so it
 *  cannot hide the `:` of a variant after it. */
export function utilityOf(token: string): string {
  let depth = 0;
  let start = 0;
  for (let index = 0; index < token.length; index++) {
    const character = token[index];
    if (character === "[" || character === "(") depth++;
    else if ((character === "]" || character === ")") && depth > 0) depth--;
    else if (character === ":" && depth === 0) start = index + 1;
  }
  return token.slice(start).replace(/^!?-?/, "").replace(/!$/, "");
}

/** The tokens of `className` that set a padding, a font size or a line height, sorted. Each keeps
 *  its variant (`md:py-1` stays `md:py-1`), so a host's `md:` padding over the shape counts. */
export function sizingUtilities(className: string): string[] {
  return classTokens(className)
    .filter((token) => SIZING_UTILITY.test(utilityOf(token)))
    .sort();
}

/** Expects `element` to hold every token of `shape`, and its padding, font size and line height
 *  tokens to be exactly `shape`'s. jest-dom's `toHaveClass` splits a class string on whitespace,
 *  as `classTokens` does. */
export function expectShape(element: Element, shape: string): void {
  expect(element).toHaveClass(shape);
  expect(sizingUtilities(element.className)).toEqual(sizingUtilities(shape));
}

/** The elements Tab stops on, as user-event finds them: a link, an enabled form control or
 *  button, and an element a page puts in the order with `tabindex="0"`. */
const TAB_STOPS =
  "a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex='0']";

/** The stop just before `control` among the stops `scope` holds, in document order: a row focuses
 *  it and presses Tab once. Throws where `control` is the first stop of `scope`. */
export function stopBefore(scope: ParentNode, control: HTMLElement): HTMLElement {
  const stops = [...scope.querySelectorAll<HTMLElement>(TAB_STOPS)];
  const before = stops[stops.indexOf(control) - 1];
  if (before === undefined) throw new Error("no stop stands before the control in its scope");
  return before;
}
