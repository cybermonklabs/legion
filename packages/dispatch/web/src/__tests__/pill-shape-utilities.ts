/**
 * What a control row reads to hold a pill on its shared shape (INFRA-7677, R2). A pill takes its
 * shape from `components/` (`Pill.tsx`, `Chip.tsx`), and a host utility that set a padding, a font
 * size or a line height over that shape would draw a second pill under the shared name. So a row
 * expects every token of the shape on the element, and the element's sizing tokens to be exactly
 * the shape's. A row also reaches its control by Tab from the stop before it (`stopBefore`), so a
 * control the change left out of the Tab order fails.
 */

/** The class tokens of `className`, in their order. */
export function classTokens(className: string): string[] {
  return className.split(/\s+/).filter((token) => token !== "");
}

/** A padding (`p-`, `px-`, `py-`, `pt-`, `pr-`, `pb-`, `pl-`, `ps-`, `pe-`), a font size
 *  (`text-xs` to `text-9xl`, or `text-[<n>px]` and `text-[<n>rem]`, with or without a line
 *  height after a `/`) or a line height (`leading-`). */
const SIZING_UTILITY =
  /^(?:p[xytrblse]?-|leading-|text-(?:xs|sm|base|lg|[2-9]?xl|\[\d+(?:\.\d+)?(?:px|rem)\])(?:\/\S+)?$)/;

/** `token` with its variants taken off (`md:`, `narrow-or-short:`, `[&>*]:`: everything up to
 *  its last `:` outside brackets and parentheses), then a leading `!` or `-` and a trailing `!`. */
function utilityOf(token: string): string {
  let depth = 0;
  let start = 0;
  for (let index = 0; index < token.length; index++) {
    const character = token[index];
    if (character === "[" || character === "(") depth++;
    else if (character === "]" || character === ")") depth--;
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
