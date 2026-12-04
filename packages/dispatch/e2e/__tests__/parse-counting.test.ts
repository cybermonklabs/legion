import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { runInNewContext } from "node:vm";

import { counted } from "../parse-counting";

// `e2e/parse-counting.ts` rewrites the JavaScript Vite emits, so these rows read what Vite
// emitted: every distinct place a production build of the head names one of the three readers,
// with up to 40 characters of minified code on each side. `emitted.txt` was captured from the
// production build of commit cfa21c30e5a0 (every caller on the reading module, so the bundle
// emits the reading module's `.storedReading(` call site), from `packages/dispatch` of a checkout
// of that commit:
//
//   bun run build:contracts &&
//   bunx vite build --config web/vite.config.ts --manifest --sourcemap --outDir "$run/dist" &&
//   grep -ohE '.{0,40}\b(parseMarkdown|setMarkdown|storedReading)\b.{0,40}' "$run/dist"/assets/*.js |
//   sort -u > e2e/__fixtures__/parse-counting/emitted.txt
//
// It holds 91 lines: 3 `.parseMarkdown(` calls, 2 `.setMarkdown(` calls and 1 `.storedReading(`
// call; every other line is a Milkdown node spec's `parseMarkdown:` field, a method declaration
// or a name read without a call. A build that renames a reader, or one whose callers never reach
// the reading module, emits no call of it, and the first row fails on such a capture rather than
// letting the others pass over nothing. Capture it again after a change to the readers' callers.

const emitted = readFileSync(
  fileURLToPath(new URL("../__fixtures__/parse-counting/emitted.txt", import.meta.url)),
  "utf8"
)
  .split("\n")
  .filter((line) => line !== "");

/** Each reader the counter counts, and the kind its calls count as. */
const kinds = { parseMarkdown: "display", setMarkdown: "editor", storedReading: "stored" } as const;
type Reader = keyof typeof kinds;
const readers = Object.keys(kinds) as Reader[];

/** How many times `line` calls `reader` through a receiver: `.reader(`. */
function callsIn(line: string, reader: Reader): number {
  return line.split(`.${reader}(`).length - 1;
}

const callLines = emitted.filter((line) => readers.some((reader) => callsIn(line, reader) > 0));
const otherLines = emitted.filter((line) => !callLines.includes(line));

describe("the counter's rewrite of the JavaScript Vite emits", () => {
  test("the captured fixture holds at least one emitted call of each reader (`parseMarkdown`, `setMarkdown`, `storedReading`)", () => {
    expect(readers.filter((reader) => !emitted.some((line) => callsIn(line, reader) > 0))).toEqual(
      []
    );
  });

  test("each emitted call of a reader becomes the counted call of its kind", () => {
    // Each line as the counter should serve it: every call of a reader through a receiver turned
    // into the same call through the counting property of its kind, and nothing else touched.
    const missed = callLines.filter((line) => {
      const served = readers.reduce(
        (text, reader) =>
          text.replaceAll(`.${reader}(`, `[globalThis.__dispatchCountParse("${kinds[reader]}")](`),
        line
      );
      return !counted(line).code.endsWith(`\n${served}`);
    });
    expect(missed).toEqual([]);

    // A counted call is still the call it was: it reaches the receiver's own method with the
    // same arguments and answers what that method answers, and it adds one to its kind alone.
    for (const reader of readers) {
      const receiver = {
        parseMarkdown: (text: string) => `display read ${text}`,
        setMarkdown: (text: string) => `editor read ${text}`,
        storedReading: (text: string) => `stored read ${text}`,
      };
      const page: { __dispatchParseCounts?: Record<string, number> } & Record<string, unknown> = {
        receiver,
      };
      const answer = runInNewContext(counted(`receiver.${reader}("**a**");`).code, page);
      expect(answer).toBe(receiver[reader]("**a**"));
      expect({ ...page.__dispatchParseCounts }).toEqual({
        display: 0,
        editor: 0,
        stored: 0,
        workerRequests: 0,
        [kinds[reader]]: 1,
      });
    }
  });

  test("an emitted declaration, or a name that is no call, is left as it is", () => {
    // Both shapes are in the capture, so the row reads each of them.
    expect(otherLines.some((line) => line.includes("parseMarkdown:{"))).toBe(true);
    expect(
      otherLines.some((line) => /\b(parseMarkdown|setMarkdown|storedReading)\b(?!\()/.test(line))
    ).toBe(true);
    expect(otherLines.filter((line) => counted(line).code !== line)).toEqual([]);
  });

  test("the rewrite counts its call sites by kind", () => {
    const calls = (reader: Reader) =>
      emitted.reduce((total, line) => total + callsIn(line, reader), 0);
    expect(counted(emitted.join("\n")).rewritten).toEqual({
      display: calls("parseMarkdown"),
      editor: calls("setMarkdown"),
      stored: calls("storedReading"),
    });
  });

  test("a script with no call site is served unchanged, with no prelude", () => {
    const script = otherLines.join("\n");
    expect(counted(script).code).toBe(script);
  });
});
