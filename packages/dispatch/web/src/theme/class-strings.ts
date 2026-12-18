import * as classes from "./classes";
import * as shellClasses from "./shell-classes";

// The class strings the modules of classes hold, which the theme tests read and `check:classes`
// (classes-in-build-css.ts) holds to the built stylesheet. This module reads no file, so a test that
// imports it holds nothing of the build.

/** The branches of each function export of a module of classes: the argument that gives each, as
 *  written, and the class string it returns there. */
type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

/** `shell-classes.ts`'s function exports, by their branches. `inputClasses(recessed)` returns one
 *  of two literal strings chosen at runtime — both are static text in shell-classes.ts
 *  (Tailwind's scanner sees both), but neither is reachable by iterating the module's own
 *  exports, since the function itself is the export. */
export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ],
};

/**
 * Each class string an export of the module of classes `mod` holds, by the path a reader writes
 * it at: a class string, a plain record of them at any depth (`pageComposer.chipOff.ask`), and
 * each branch `functionBranches` gives a function export (`inputClasses(true)`). An array (the
 * contrast checks, the tints, a list of other exports), a colour pair (`PAGE_COLORS` and
 * `THEME_COLORS` hold nothing else), a swatch and a function export with no branches given hold
 * none.
 */
export function classStringsOf(
  mod: Readonly<Record<string, unknown>>,
  functionBranches: FunctionBranches = {}
): [path: string, value: string][] {
  const found: [path: string, value: string][] = [];
  const visit = (path: string, value: unknown): void => {
    if (typeof value === "string") {
      found.push([path, value]);
    } else if (
      typeof value === "object" &&
      value !== null &&
      !Array.isArray(value) &&
      !("oklch" in value) &&
      !("light" in value && "dark" in value)
    ) {
      for (const [key, nested] of Object.entries(value)) {
        visit(`${path}.${key}`, nested);
      }
    }
  };
  for (const [name, value] of Object.entries(mod)) {
    if (typeof value !== "function") {
      visit(name, value);
      continue;
    }
    for (const [label, branch] of functionBranches[name] ?? []) {
      found.push([`${name}(${label})`, branch]);
    }
  }
  return found;
}

/** Every class token an export of `classes.ts` or `shell-classes.ts` can produce. */
export function collectClassTokens(): Set<string> {
  const tokens = new Set<string>();
  for (const [, classString] of [
    ...classStringsOf(classes),
    ...classStringsOf(shellClasses, SHELL_CLASS_FUNCTION_BRANCHES),
  ]) {
    for (const token of classString.split(/\s+/)) {
      if (token.length > 0) {
        tokens.add(token);
      }
    }
  }
  return tokens;
}
