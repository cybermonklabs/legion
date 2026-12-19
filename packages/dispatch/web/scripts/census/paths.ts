/** How census groups match a repository path: by a prefix or an entry that covers it, and by the
 *  name a specifier, a built path or a literal in a file's text names it by. */

import { posix } from "node:path";

/** Whether `entry`, a directory ending in `/` or a path, covers `path`. */
export const covers = (entry: string, path: string) =>
  entry.endsWith("/") ? path.startsWith(entry) : path === entry || path.startsWith(`${entry}/`);

export function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** The name a specifier, a built path or a literal names `path` by: its file name, less the `.ts`
 *  or `.tsx` a specifier may leave out. */
export function specifierName(path: string): string {
  return posix.basename(path).replace(/\.tsx?$/, "");
}

/** A backslash escape a string or template literal can hold: `\x` and two hex digits, `\u` with
 *  braces or four hex digits, a legacy octal escape, a line continuation, or any other character
 *  escaped. */
const STRING_ESCAPE =
  /\\(?:x([0-9a-fA-F]{2})|u\{([0-9a-fA-F]+)\}|u([0-9a-fA-F]{4})|([0-3][0-7]{0,2}|[4-7][0-7]?)|(\r\n|[\n\r\u2028\u2029])|([\s\S]))/g;
const SINGLE_ESCAPES: Readonly<Record<string, string>> = {
  b: "\b",
  f: "\f",
  n: "\n",
  r: "\r",
  t: "\t",
  v: "\v",
};

/** `text` with each escape of `STRING_ESCAPE` decoded as TypeScript decodes it in a literal. */
export function unescaped(text: string): string {
  return text.replace(STRING_ESCAPE, (raw, hex, braced, unicode, octal, continuation, other) => {
    if (hex !== undefined) return String.fromCharCode(Number.parseInt(hex, 16));
    if (unicode !== undefined) return String.fromCharCode(Number.parseInt(unicode, 16));
    if (braced !== undefined) {
      const point = Number.parseInt(braced, 16);
      return point <= 0x10ffff ? String.fromCodePoint(point) : raw;
    }
    if (octal !== undefined) return String.fromCharCode(Number.parseInt(octal, 8));
    if (continuation !== undefined) return "";
    return SINGLE_ESCAPES[other] ?? other;
  });
}

/** Whether one of a file's spellings names one of `names` where a specifier, a built path or a
 *  literal would: right after a `/`, a quote or a backtick. */
export function namesOneOf(
  names: ReadonlySet<string>,
  spelled: (path: string) => readonly string[]
): (path: string) => boolean {
  if (names.size === 0) return () => false;
  const pattern = new RegExp(`[/"'\`](?:${[...names].map(escapeRegExp).join("|")})`);
  return (path) => spelled(path).some((spelling) => pattern.test(spelling));
}
