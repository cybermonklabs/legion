import { afterEach, expect, test } from "bun:test";
import type { Plugin, Rollup } from "vite";

import { firstByteCode } from "../vite.config";
import { inboxAtLoad } from "./features/inbox/inbox-address";
import { routeIsInbox } from "./features/refs/routes";
import { codeMetaName, ENTRY_META, preloadAtFirstByte } from "./features/shell/first-byte-code";

// The code of the page an address draws as it loads, started at the page's first byte
// (dispatch://INFRA-2918, the architect's Option A): the build names the entry's chunk and each
// such page's whole import closure in the head (vite.config.ts's `firstByteCode`), and the head
// script preloads the entry and then the one the address draws (`preloadAtFirstByte`).

afterEach(() => {
  for (const element of document.head.querySelectorAll("meta, link")) element.remove();
});

/** A chunk of a bundle: its file, the page module it holds (none for a shared chunk), whether it
 *  is the entry, and the chunks it imports. */
function chunk(fileName: string, page: string | null, imports: string[], isEntry = false) {
  return {
    // Rollup gives a chunk it shares no facade, so the plugin finds a page's chunk by its modules.
    facadeModuleId: null,
    fileName,
    imports,
    isEntry,
    moduleIds: page === null ? [] : [page],
    type: "chunk",
  } as unknown as Rollup.OutputChunk;
}

/** A page's head before the build writes into it: its charset first, then the head script. */
const PAGE = '<head>\n    <meta charset="UTF-8" />\n    <script></script>\n</head>';

/** The page `plugin` writes for one `bundle` built (a build's post hook), from `PAGE`. */
function pageOf(plugin: Plugin, bundle: Rollup.OutputBundle | undefined): string {
  const hook = plugin.transformIndexHtml;
  if (typeof hook !== "object" || hook === null || !("handler" in hook)) {
    throw new Error("the plugin writes no page");
  }
  return Reflect.apply(hook.handler, undefined, [PAGE, { bundle }]) as string;
}

const PAGES = { inbox: "/web/src/Inbox.tsx", "project-page": "/web/src/ProjectPage.tsx" };

test("the build names each page's chunk and every chunk it imports but the entry, each once", () => {
  const bundle = Object.fromEntries(
    [
      chunk("assets/index-a.js", "/web/src/main.tsx", [], true),
      chunk("assets/Inbox-b.js", PAGES.inbox, [
        "assets/index-a.js",
        "assets/shared-c.js",
        "assets/own-d.js",
      ]),
      chunk("assets/shared-c.js", null, ["assets/index-a.js", "assets/deep-e.js"]),
      chunk("assets/own-d.js", null, ["assets/shared-c.js"]),
      chunk("assets/deep-e.js", null, []),
      chunk("assets/ProjectPage-f.js", PAGES["project-page"], [
        "assets/index-a.js",
        "assets/shared-c.js",
      ]),
      chunk("assets/Other-g.js", "/web/src/Other.tsx", ["assets/index-a.js"]),
    ].map((one) => [one.fileName, one])
  ) as Rollup.OutputBundle;
  expect(pageOf(firstByteCode(PAGES), bundle)).toBe(
    [
      "<head>",
      '    <meta charset="UTF-8" />',
      `    <meta name="${ENTRY_META}" content="/assets/index-a.js" />`,
      `    <meta name="${codeMetaName("inbox")}" content="/assets/Inbox-b.js /assets/shared-c.js /assets/deep-e.js /assets/own-d.js" />`,
      `    <meta name="${codeMetaName("project-page")}" content="/assets/ProjectPage-f.js /assets/shared-c.js /assets/deep-e.js" />`,
      "    <script></script>",
      "</head>",
    ].join("\n")
  );
});

test("a build that holds a page's code in its entry, or a page with no charset element, fails, and the dev server names nothing", () => {
  const bundle = Object.fromEntries(
    [
      chunk("assets/index-a.js", PAGES.inbox, [], true),
      chunk("assets/ProjectPage-f.js", PAGES["project-page"], ["assets/index-a.js"]),
    ].map((one) => [one.fileName, one])
  ) as Rollup.OutputBundle;
  expect(() => pageOf(firstByteCode(PAGES), bundle)).toThrow(PAGES.inbox);
  expect(pageOf(firstByteCode(PAGES), undefined)).toBe(PAGE);

  const plugin = firstByteCode({ inbox: PAGES.inbox, "project-page": PAGES.inbox });
  const hook = plugin.transformIndexHtml as { handler: (...args: unknown[]) => string };
  const valid = Object.fromEntries(
    [
      chunk("assets/index-a.js", "/web/src/main.tsx", [], true),
      chunk("assets/Inbox-b.js", PAGES.inbox, []),
    ].map((one) => [one.fileName, one])
  );
  expect(() => hook.handler("<head><script></script></head>", { bundle: valid })).toThrow(
    "no <meta charset>"
  );
});

/** Writes into the head the meta element `name` naming `paths`, as a build does. */
function named(name: string, paths: string): void {
  const meta = document.createElement("meta");
  meta.name = name;
  meta.content = paths;
  document.head.append(meta);
}

/** Each module preload in the head, in order: its path and its priority. */
function preloads(): { path: string; priority: string | null }[] {
  return [...document.head.querySelectorAll<HTMLLinkElement>('link[rel="modulepreload"]')].map(
    (link) => ({ path: new URL(link.href).pathname, priority: link.getAttribute("fetchpriority") })
  );
}

test("the head script preloads the entry first, then each chunk the build named for the page at low priority", () => {
  named(ENTRY_META, "/assets/index-a.js");
  named(codeMetaName("inbox"), "/assets/Inbox-b.js /assets/shared-c.js");
  preloadAtFirstByte("inbox", document);
  expect(preloads()).toEqual([
    { path: "/assets/index-a.js", priority: "high" },
    { path: "/assets/Inbox-b.js", priority: "low" },
    { path: "/assets/shared-c.js", priority: "low" },
  ]);
  // As the build's own module scripts and preloads are fetched.
  const links = [...document.head.querySelectorAll<HTMLLinkElement>('link[rel="modulepreload"]')];
  expect(links.map((link) => link.crossOrigin)).toEqual(["", "", ""]);

  // A second page's code asks for no chunk again, the entry's included.
  named(codeMetaName("project-page"), "/assets/ProjectPage-f.js /assets/shared-c.js");
  preloadAtFirstByte("project-page", document);
  expect(preloads().map((one) => one.path)).toEqual([
    "/assets/index-a.js",
    "/assets/Inbox-b.js",
    "/assets/shared-c.js",
    "/assets/ProjectPage-f.js",
  ]);
});

test("a page whose code the build did not name, as the dev server names none, preloads nothing, the entry included", () => {
  named(ENTRY_META, "/assets/index-a.js");
  preloadAtFirstByte("project-page", document);
  expect(preloads()).toEqual([]);
});

test("the addresses that draw the Inbox as they load are the router's Inbox addresses and /replies", () => {
  const inbox = [
    "/",
    "/credentials",
    "/credentials/",
    "/credentials/record-alice",
    "/Credentials/record-alice",
  ];
  const elsewhere = [
    "/credentials/machine",
    "/credentials/machine/",
    "/projects/CORE/evals",
    "/issues/CORE-1",
    "/answers",
    "/agents",
    "/settings",
  ];
  for (const path of inbox) {
    expect(inboxAtLoad(path), path).toBe(true);
    expect(routeIsInbox(path), path).toBe(true);
  }
  for (const path of elsewhere) {
    expect(inboxAtLoad(path), path).toBe(false);
    expect(routeIsInbox(path), path).toBe(false);
  }
  // `/replies` leads to the Inbox in the commit after its first.
  expect(inboxAtLoad("/replies")).toBe(true);
  expect(inboxAtLoad("/replies/")).toBe(true);
});
