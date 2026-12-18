import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { runInNewContext } from "node:vm";
import type { BrowserContext, Route } from "@playwright/test";

import { counted, countParses, rewrittenParseCallSites } from "../parse-counting";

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
    expect(counted(emitted.join("\n")).sites).toEqual({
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

// Like e2e/__tests__/traffic.test.ts, this file drives a helper of the suite through a stand-in
// for the part of the browser the helper touches - two contexts and the routes of their scripts -
// so it starts no browser. `countParses` (the rows of `parse-count.e2e.ts`) rewrites an `/assets/`
// file once for the whole worker and serves that rewrite to every context that asks for the file
// after the first (`keptRewrites`, `e2e/kept-assets.ts`). The kept fetch goes through the route
// of the context that asked first, so it fails where that context closes before the answer
// comes, and a context still open that took it would fail its own page's load with the other
// context's error. The browser rows reach that only on a timing none of them sets up, so this row
// sets it up: the context that asks first closes before its answer, and the other context's load
// of the same file must still be served the counted file, fetched through its own route.

/** The handler `countParses` routes the scripts of a context through. */
type Load = (route: Route) => Promise<void>;

/** What a stand-in route was fulfilled with. */
interface Fulfilled {
  readonly body?: Buffer | string;
  readonly headers?: Record<string, string>;
  readonly status?: number;
}

/** A stand-in context with `countParses` installed, and the load it routes its scripts through. */
async function countedContext(): Promise<{ context: BrowserContext; load: Load }> {
  let load: Load | undefined;
  const context = {
    addInitScript: async () => {},
    // `countParses` records each script a page asks for (`readScriptRequests`); no stand-in
    // request reaches it here.
    on: () => {},
    route: async (_pattern: unknown, handler: Load) => {
      load = handler;
    },
  } as unknown as BrowserContext;
  await countParses(context);
  if (load === undefined) throw new Error("countParses routed no script of the context");
  return { context, load };
}

/** A stand-in route that asks for `url` and fetches it with `fetch`, and what it was fulfilled
 *  with. */
function standInRoute(
  url: string,
  fetch: () => Promise<unknown>
): { fulfilled: Fulfilled[]; route: Route } {
  const fulfilled: Fulfilled[] = [];
  const route = {
    fetch,
    fulfill: async (options: Fulfilled) => {
      fulfilled.push(options);
    },
    request: () => ({ method: () => "GET", url: () => url }),
  } as unknown as Route;
  return { fulfilled, route };
}

test("a kept /assets/ fetch whose context closed fails no other context's load of the same file", async () => {
  // An address of this row's own: the module keeps the rewrite of an `/assets/` file for the
  // whole worker.
  const url = `http://127.0.0.1/assets/index-${randomUUID()}.js`;
  // Three parse call sites, which the rewrite counts.
  const source = "a.parseMarkdown(x); b.setMarkdown(y); c.parseMarkdown(z);";
  const closing = await countedContext();
  const open = await countedContext();
  const closed = Promise.withResolvers<never>();
  const first = standInRoute(url, () => closed.promise);
  const second = standInRoute(url, async () => ({
    dispose: async () => {},
    headers: () => ({ "content-type": "text/javascript" }),
    status: () => 200,
    text: async () => source,
    url: () => url,
  }));

  // The closing context asks for the file first, so its fetch is the one kept; the open context
  // asks while that fetch is still out, so it takes the kept fetch. Then the closing context
  // closes before its answer comes.
  const closingLoad = closing.load(first.route);
  const openLoad = open.load(second.route);
  closed.reject(new Error("route.fetch: Target page, context or browser has been closed"));
  const [closingSettled, openSettled] = await Promise.allSettled([closingLoad, openLoad]);

  expect(closingSettled.status, "the load of the context that closed did not fail").toBe(
    "rejected"
  );
  expect(openSettled, "the open context's load failed with the context that closed").toEqual({
    status: "fulfilled",
    value: undefined,
  });
  expect(second.fulfilled, "the open context's route was not answered once").toHaveLength(1);
  const [served] = second.fulfilled;
  expect(served?.status, "the open context's route was not answered 200").toBe(200);
  const body = String(served?.body);
  expect(body, "the open context was served a file the rewrite did not count").toContain(
    "__dispatchCountParse"
  );
  expect(body, "the open context was served a parse call site the rewrite left plain").not.toMatch(
    /\.(parseMarkdown|setMarkdown)\(/
  );
  expect(
    rewrittenParseCallSites(open.context),
    "the open context's count is not the file's three call sites"
  ).toBe(3);
});
