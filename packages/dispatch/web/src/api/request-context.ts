// What a dashboard page names of itself on every request and socket it makes, beside its build
// (`runningBuild`): the browser it runs in, the tab, and what each request is for. Dispatch writes
// each on the request's line (`web_build`, `web_browser`, `web_tab`, `web_read`), so a reading of
// the log can count the requests of one browser summed over its tabs, and tell a person's reads
// from the refreshes the page makes on its own. Dispatch grants nothing by any of them, and a page
// that sent none, or another person's, would be served the same.
import {
  DISPATCH_WEB_BROWSER_HEADER,
  DISPATCH_WEB_BUILD_HEADER,
  DISPATCH_WEB_READ_HEADER,
  type DISPATCH_WEB_READ_KINDS,
  DISPATCH_WEB_TAB_HEADER,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  WEB_SOCKET_BROWSER_PARAM,
  WEB_SOCKET_TAB_PARAM,
} from "@legion/contracts/dispatch-api-limits";

import { runningBuild } from "./build";

/** What a request is for, as it names it in `Dispatch-Web-Read`: `write` for every write, and the
 *  purpose of its read for a read. */
export type WebReadKind = (typeof DISPATCH_WEB_READ_KINDS)[number];

/** What a read is for: `initial`, a read of the page's first load; `interactive`, a read a
 *  person's own gesture started; `background`, a refresh no one asked for at that moment. */
export type ReadPurpose = Exclude<WebReadKind, "write">;

/** Where a background read comes from: `targeted`, a read some event, owner or timer of the page
 *  asked for on its own; `recovery`, a read of the whole-cache refresh after an incomplete replay
 *  (`refreshQueries` with no targets), which a targeted read is let start before. */
export type ReadOrigin = "targeted" | "recovery";

/**
 * The fetch of a query a read is made for, as `DispatchQueryClient` binds it to its query
 * function (`api/read-purpose.ts`): the query, by its hash, and two signals of what becomes of
 * that fetch while it waits to send. `promoted` aborts once a person's own read meets this fetch
 * while it is a background read: from then on its attempts name `interactive`
 * (`attemptReadKind`), and a wait for the background budget ends at once. `released` aborts once
 * the query leaves the cache - removed, or every query removed at a sign-out - so a wait to send
 * ends without sending. One request that answers the fetches of several queries, the batched read
 * of known sessions (`features/refs/known-sessions.ts`), carries an owner of its own over theirs,
 * whose `queryHash` lists their hashes.
 */
export interface ReadOwner {
  readonly queryHash: string;
  readonly promoted: AbortSignal;
  readonly released: AbortSignal;
}

/** The read context a client carries (`DispatchApiClient.reading`): the purpose each read made
 *  through it names, for a background read where it comes from, and, for a read
 *  `DispatchQueryClient` bound to a query's fetch, that fetch (`query`). It never changes: a read
 *  of another purpose goes through another client. */
export type ReadRequestContext =
  | { readonly purpose: "initial" | "interactive"; readonly query?: ReadOwner }
  | { readonly purpose: "background"; readonly origin: ReadOrigin; readonly query?: ReadOwner };

/** What an attempt of a read made under `context` names in `Dispatch-Web-Read`: its purpose,
 *  but `interactive` for a background read a person's read has met since (`ReadOwner.promoted`),
 *  which is theirs from its next attempt on. */
export function attemptReadKind(context: ReadRequestContext): ReadPurpose {
  return context.purpose === "background" && context.query?.promoted.aborted === true
    ? "interactive"
    : context.purpose;
}

/** Where the page keeps its browser's identifier: the origin's `localStorage`, which every tab of
 *  the browser shares and a reload keeps. */
const BROWSER_STORAGE_KEY = "dispatch.web-browser";

/** An identifier as `mintIdentifier` writes one. A kept value of any other shape - written by hand,
 *  or cut short - is no identifier of this page's, and the page mints one in its place. */
const IDENTIFIER = /^[0-9a-f]{32}$/;

/**
 * 128 random bits, written as 32 lowercase hex digits: letters and digits alone, so the request
 * line writes the identifier as it is, well inside the 256 bytes it keeps of one. Drawn from
 * `crypto.getRandomValues`, which every origin has. `crypto.randomUUID` exists only in a secure
 * context, and Dispatch opened over plain HTTP by a name other than loopback is not one, so an
 * identifier minted from it would throw there on the page's first request (`lib/send-key.ts`
 * mints its keys from the same source for the same reason).
 */
function mintIdentifier(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

/** This document's browser identifier once it has named one, and its tab identifier: module
 *  state, which every loaded document starts without and holds for its life. */
let browser: string | undefined;
let tab: string | undefined;

/**
 * The browser this page runs in: the identifier the origin's storage keeps, which every tab of the
 * browser names and a reload names again, or, where it keeps none, one minted now and kept there.
 * Read from the storage once and held for the document's life. Where the browser refuses the page
 * its storage - a profile that blocks site data - the page names the one it minted for its own
 * life, and the next load mints another.
 */
export function webBrowserIdentifier(): string {
  if (browser !== undefined) return browser;
  let kept: string | null = null;
  try {
    kept = window.localStorage.getItem(BROWSER_STORAGE_KEY);
  } catch {
    // The browser refuses the page its storage: nothing is kept to name.
  }
  if (kept !== null && IDENTIFIER.test(kept)) {
    browser = kept;
    return kept;
  }
  const minted = mintIdentifier();
  browser = minted;
  try {
    window.localStorage.setItem(BROWSER_STORAGE_KEY, minted);
  } catch {
    // The browser refuses the write: the page names `minted` for its own life all the same.
  }
  return minted;
}

/** The tab: an identifier this loaded document mints the first time it names one and keeps in no
 *  storage, so a reload and a duplicated tab, which copies the tab's `sessionStorage`, each name a
 *  tab of their own. */
export function webTabIdentifier(): string {
  tab ??= mintIdentifier();
  return tab;
}

/** What a request of `kind` names of the page, as headers: its build, where it names one
 *  (`runningBuild`), its browser, its tab, and `kind` in `Dispatch-Web-Read`. */
export function webRequestHeaders(kind: WebReadKind): Headers {
  const headers = new Headers();
  const build = runningBuild();
  if (build !== "") headers.set(DISPATCH_WEB_BUILD_HEADER, build);
  headers.set(DISPATCH_WEB_BROWSER_HEADER, webBrowserIdentifier());
  headers.set(DISPATCH_WEB_TAB_HEADER, webTabIdentifier());
  headers.set(DISPATCH_WEB_READ_HEADER, kind);
  return headers;
}

/** What a socket of the page names of it, as query parameters, since a browser sets no header on
 *  a websocket: its build, where it names one, its browser and its tab. A socket names no read. */
export function webSocketParameters(): Record<string, string> {
  const build = runningBuild();
  return {
    ...(build === "" ? {} : { [LIVE_SOCKET_WEB_BUILD_PARAM]: build }),
    [WEB_SOCKET_BROWSER_PARAM]: webBrowserIdentifier(),
    [WEB_SOCKET_TAB_PARAM]: webTabIdentifier(),
  };
}
