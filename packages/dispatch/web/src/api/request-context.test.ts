import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";

import type * as RequestContext from "./request-context";

// A page names its browser and its tab on every request and socket (`request-context.ts`). Each
// row loads the module afresh as a page load evaluates it, so a load holds no state of an earlier
// one but what the browser's storage keeps: Bun evaluates a module again under a query of its own,
// and each load keeps its own instance beside the earlier ones, as a tab still open does. Every
// row starts with a browser that has kept nothing, and leaves none.

beforeEach(forgetTheBrowser);
afterEach(forgetTheBrowser);

function forgetTheBrowser(): void {
  window.localStorage.clear();
  window.sessionStorage.clear();
}

/** A document of this page loaded afresh, named `label` in its module's query. A static import
 *  cannot stand in: it is one instance for the whole file, where each load here is another. */
async function loadDocument(label: string): Promise<typeof RequestContext> {
  return (await import(
    `./request-context.ts?${label}-${Bun.nanoseconds()}`
  )) as typeof RequestContext;
}

/** The browser and the tab a loaded document names. */
function identifiersOf(document: typeof RequestContext): { browser: string; tab: string } {
  return { browser: document.webBrowserIdentifier(), tab: document.webTabIdentifier() };
}

/** Every value the origin's two storages hold, the browser's (`localStorage`) and the tab's
 *  (`sessionStorage`). */
function storedValues(): string[] {
  return [window.localStorage, window.sessionStorage].flatMap((storage) =>
    Array.from({ length: storage.length }, (_, index) => {
      const key = storage.key(index);
      return key === null ? "" : (storage.getItem(key) ?? "");
    })
  );
}

/** An identifier safe to write on the request line: 22–128 letters, digits, `_` or `-`.
 *  These checks leave its encoding open and keep its length well under the line's 256 bytes. */
const IDENTIFIER = /^[0-9A-Za-z_-]{22,128}$/;

// The browser identifier is kept in the origin's storage, so a reload names the browser it named
// before. The tab identifier is the loaded document's own and kept in neither storage, so the
// reloaded document, which a reload hands the same storages, names a tab of its own.
test("the browser id survives a reload and the tab id does not", async () => {
  const first = identifiersOf(await loadDocument("first"));
  const reloaded = await loadDocument("reloaded");
  const after = identifiersOf(reloaded);

  expect(first.browser).toMatch(IDENTIFIER);
  expect(first.tab).toMatch(IDENTIFIER);
  expect(after.browser, "the reload names another browser").toBe(first.browser);
  expect(after.tab, "the reload names the tab of the document it replaced").not.toBe(first.tab);
  expect(after.tab).toMatch(IDENTIFIER);
  expect(
    storedValues().filter((value) => value.includes(first.tab) || value.includes(after.tab)),
    "a storage keeps a tab identifier"
  ).toEqual([]);
  // What the reloaded document names on its requests and its sockets is the same two.
  const headers = reloaded.webRequestHeaders("initial");
  expect({
    browser: headers.get("Dispatch-Web-Browser"),
    tab: headers.get("Dispatch-Web-Tab"),
    read: headers.get("Dispatch-Web-Read"),
  }).toEqual({ browser: after.browser, tab: after.tab, read: "initial" });
  expect(reloaded.webSocketParameters()).toEqual({
    web_browser: after.browser,
    web_tab: after.tab,
  });
});

// A duplicated tab starts with a copy of its tab's `sessionStorage`, which here is this window's
// own, and the browser's `localStorage`, and loads the page afresh while the tab it was duplicated
// from stays open. It is the same browser and another tab.
test("a duplicated tab mints its own tab id", async () => {
  const tab = await loadDocument("tab");
  const original = identifiersOf(tab);
  const duplicate = await loadDocument("duplicate");
  const copy = identifiersOf(duplicate);

  expect(copy.browser, "the duplicate names another browser").toBe(original.browser);
  expect(
    copy.tab,
    `two tabs of one identifier: the duplicate names ${copy.tab}, the tab it was duplicated from ${original.tab}`
  ).not.toBe(original.tab);
  expect(copy.tab).toMatch(IDENTIFIER);
  // The tab still open names its own after the duplicate loaded, on its requests and its sockets.
  expect(identifiersOf(tab)).toEqual(original);
  expect(tab.webRequestHeaders("background").get("Dispatch-Web-Tab")).toBe(original.tab);
  expect(tab.webSocketParameters().web_tab).toBe(original.tab);
  expect(duplicate.webSocketParameters().web_tab).toBe(copy.tab);
});

// This suite's page is http://dispatch.test (`register-dom.ts`): plain HTTP by a name other than
// loopback, which is no secure context, and a browser gives such a page no `crypto.randomUUID`.
// The page draws each identifier's 128 bits from `crypto.getRandomValues`, which every origin
// has, one draw for each.
test("the identifiers are minted on a plain-HTTP origin without crypto.randomUUID", async () => {
  expect(window.location.protocol).toBe("http:");
  const ownRandomUUID = Object.getOwnPropertyDescriptor(crypto, "randomUUID");
  Object.defineProperty(crypto, "randomUUID", { configurable: true, value: undefined });
  const drawn = spyOn(crypto, "getRandomValues");
  try {
    const loaded = await loadDocument("plain-http");
    const minted = identifiersOf(loaded);

    expect(minted.browser).toMatch(IDENTIFIER);
    expect(minted.tab).toMatch(IDENTIFIER);
    expect(minted.tab).not.toBe(minted.browser);
    expect(
      drawn.mock.calls.map(([array]) => (array as ArrayBufferView | null)?.byteLength ?? 0)
    ).toEqual([16, 16]);
    // A request and a socket of the page name them.
    expect(loaded.webRequestHeaders("write").get("Dispatch-Web-Browser")).toBe(minted.browser);
    expect(loaded.webSocketParameters()).toEqual({
      web_browser: minted.browser,
      web_tab: minted.tab,
    });
  } finally {
    drawn.mockRestore();
    if (ownRandomUUID === undefined) Reflect.deleteProperty(crypto, "randomUUID");
    else Object.defineProperty(crypto, "randomUUID", ownRandomUUID);
  }
});

// A browser that refuses the page its storage - a profile that blocks site data - keeps no
// browser identifier, so the page holds the one it minted for its own life: every request of the
// document names one browser, and the next load, which finds nothing kept, mints another.
test("a page whose storage refuses keeps one browser id for its own life", async () => {
  const own = Object.getOwnPropertyDescriptor(window, "localStorage");
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    get() {
      throw new DOMException("The page may not use its storage.", "SecurityError");
    },
  });
  try {
    const loaded = await loadDocument("refused");
    const browser = loaded.webBrowserIdentifier();
    expect(browser).toMatch(IDENTIFIER);
    expect(loaded.webRequestHeaders("initial").get("Dispatch-Web-Browser")).toBe(browser);
    expect(loaded.webSocketParameters().web_browser).toBe(browser);
    expect(identifiersOf(await loadDocument("refused-again")).browser).not.toBe(browser);
  } finally {
    if (own !== undefined) Object.defineProperty(window, "localStorage", own);
    else Reflect.deleteProperty(window, "localStorage");
  }
});
