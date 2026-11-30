import { afterEach, expect, test } from "bun:test";
import type { HtmlTagDescriptor, Plugin, Rollup } from "vite";

import { firstByteCode } from "../vite.config";
import { inboxAtLoad } from "./features/inbox/inbox-address";
import { routeIsInbox } from "./features/refs/routes";
import { codeMetaName, preloadAtFirstByte } from "./features/shell/first-byte-code";

// The code of the page an address draws as it loads, started at the page's first byte
// (dispatch://INFRA-2918, the architect's Option A): the build names each such page's whole
// import closure in the head (vite.config.ts's `firstByteCode`), and the head script preloads the
// one the address draws (`preloadAtFirstByte`).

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

/** The tags `plugin` writes into the head of a page `bundle` built (a build's post hook). */
function tagsOf(plugin: Plugin, bundle: Rollup.OutputBundle | undefined): HtmlTagDescriptor[] {
  const hook = plugin.transformIndexHtml;
  if (typeof hook !== "object" || hook === null || !("handler" in hook)) {
    throw new Error("the plugin writes no page");
  }
  return Reflect.apply(hook.handler, undefined, [
    "<head></head>",
    { bundle },
  ]) as HtmlTagDescriptor[];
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
  expect(tagsOf(firstByteCode(PAGES), bundle)).toEqual([
    {
      attrs: {
        content: "/assets/Inbox-b.js /assets/shared-c.js /assets/deep-e.js /assets/own-d.js",
        name: codeMetaName("inbox"),
      },
      injectTo: "head-prepend",
      tag: "meta",
    },
    {
      attrs: {
        content: "/assets/ProjectPage-f.js /assets/shared-c.js /assets/deep-e.js",
        name: codeMetaName("project-page"),
      },
      injectTo: "head-prepend",
      tag: "meta",
    },
  ]);
});

test("a build that holds a page's code in its entry fails, and the dev server names nothing", () => {
  const bundle = Object.fromEntries(
    [
      chunk("assets/index-a.js", PAGES.inbox, [], true),
      chunk("assets/ProjectPage-f.js", PAGES["project-page"], ["assets/index-a.js"]),
    ].map((one) => [one.fileName, one])
  ) as Rollup.OutputBundle;
  expect(() => tagsOf(firstByteCode(PAGES), bundle)).toThrow(PAGES.inbox);
  expect(tagsOf(firstByteCode(PAGES), undefined)).toEqual([]);
});

test("the head script preloads each chunk the build named for the page, as the build's own modules load", () => {
  const meta = document.createElement("meta");
  meta.name = codeMetaName("inbox");
  meta.content = "/assets/Inbox-b.js /assets/shared-c.js";
  document.head.append(meta);
  preloadAtFirstByte("inbox", document);
  const links = [...document.head.querySelectorAll<HTMLLinkElement>('link[rel="modulepreload"]')];
  expect(links.map((link) => new URL(link.href).pathname)).toEqual([
    "/assets/Inbox-b.js",
    "/assets/shared-c.js",
  ]);
  expect(links.map((link) => link.crossOrigin)).toEqual(["", ""]);
  // A page whose code the build did not name, as the dev server names none, preloads nothing.
  preloadAtFirstByte("project-page", document);
  expect(document.head.querySelectorAll('link[rel="modulepreload"]')).toHaveLength(2);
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
