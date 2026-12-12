/** The branches of each function export of a module of classes: the argument that gives each, as
 *  written, and the class string it returns there. */
export type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

/**
 * Each class string an export of the module of classes `mod` holds, by the path a reader writes
 * it at: a class string, a plain record of them at any depth (`badgePrimary.bg`), and
 * each branch `functionBranches` gives a function export (`inputClasses(true)`). An array (the
 * contrast checks, the tints, a list of other exports), a colour pair (`THEME_COLORS` and an
 * app's other `*_COLORS` tables hold nothing else), a swatch and a function export with no
 * branches given hold none.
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

/** `token` split into its variants and its utility, at each `:` outside brackets and parentheses. */
export function variantsOf(token: string): { utility: string; variants: string[] } {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let at = 0; at < token.length; at++) {
    const char = token[at];
    if (char === "[" || char === "(") depth++;
    else if (char === "]" || char === ")") depth--;
    else if (char === ":" && depth === 0) {
      parts.push(token.slice(start, at));
      start = at + 1;
    }
  }
  return { utility: token.slice(start), variants: parts };
}

/** The alpha separator after a bracketed or parenthesized value, or -1 for no alpha. */
export function alphaSlash(value: string): number {
  const opening = value[0];
  const close =
    opening === "[" ? value.lastIndexOf("]") : opening === "(" ? value.lastIndexOf(")") : -1;
  return value.indexOf("/", close + 1);
}
