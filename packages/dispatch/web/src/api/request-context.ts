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
import { uuidV4 } from "@legion/contracts/ids";

import type { AdmissionOrigin } from "./background-admission";
import { runningBuild } from "./build";

/** What a request is for, as it names it in `Dispatch-Web-Read`: `write` for every write, and the
 *  purpose of its read for a read. */
export type WebReadKind = (typeof DISPATCH_WEB_READ_KINDS)[number];

/** What a read is for: `initial`, a read of the page's first load; `interactive`, a read a
 *  person's own gesture started; `background`, a refresh no one asked for at that moment. */
export type ReadPurpose = Exclude<WebReadKind, "write">;

/** Where a background read comes from, as the budget of background starts orders it: `targeted`,
 *  a read some event, owner or timer of the page asked for on its own; `recovery`, a read of the
 *  whole-cache refresh after an incomplete replay (`refreshQueries` with no targets), which a
 *  targeted read is let start before. */
export type ReadOrigin = AdmissionOrigin;

/**
 * The fetch of a query a read is made for, as `DispatchQueryClient` binds it to its query
 * function (`api/read-purpose.ts`): four signals of what becomes of that fetch while it waits to
 * send, one call by which the read says that it has begun to compose its answer, and one by which
 * the client says that an attempt of it waits for its start.
 *
 * - `promoted` aborts once a person's own read meets this fetch while it is a background read:
 *   from then on its attempts name `interactive` (`attemptReadKind`), and a wait for the
 *   background budget ends at once.
 * - `released` aborts once the query leaves the cache - removed, or every query removed at a
 *   sign-out - so a wait to send ends without sending.
 * - `ended` aborts once this fetch is no longer its query's fetch out: it settled, TanStack gave
 *   it up (a cancel, a reset), or a newer fetch took its place (a `refetch()` or a
 *   `fetchNextPage()` that cancels the fetch out). A wait to send then ends without sending, and
 *   an attempt admitted meanwhile is not sent: TanStack would drop its answer.
 * - `targeted` aborts once a targeted refresh reaches this fetch while it is a recovery read
 *   (`retargetFetchOut` in `api/read-purpose.ts`): from then on its attempts wait for the budget
 *   as targeted ones (`attemptOrigin`).
 * - `composing` says that part of the fetch's answer may be composed from now on. The client
 *   calls it as it hands an attempt of the fetch to transport. `readingAs` calls it as the
 *   fetch's read is given to fetches of other queries, whose answers the fetch may build on. A
 *   background read no person's read has met, `targeted` or `recovery` alike, answers a targeted
 *   refresh that reaches it only while this has not been called (`retargetFetchOut` in
 *   `api/read-purpose.ts`).
 * - `held`, where the owner gives it, says that an attempt of a background read waits for the
 *   background budget to let it start (`admitted` in `api/client.ts`): nothing of that attempt
 *   is on the network until the client calls `composing` as it hands the attempt to transport.
 *
 * One request that answers the fetches of several queries, the batched read of known sessions
 * (`features/refs/known-sessions.ts`), carries an owner of its own over theirs. So does the live
 * agent view's read of a session's history, which no query makes: it gives `held`, so that a
 * person's read takes the place of the view's own read while that waits for its start
 * (`features/agent-view/useAgentStream.ts`). So does a background read of a GitHub snippet, which
 * no query makes either: it ends once no drawing waits on it (`readOutsideQueries` in
 * `api/read-purpose.ts`), and a drawing that joins it while a scope is open promotes it
 * (`joinOutsideRead`).
 */
export interface ReadOwner {
  readonly promoted: AbortSignal;
  readonly released: AbortSignal;
  readonly ended: AbortSignal;
  readonly targeted: AbortSignal;
  readonly composing: () => void;
  readonly held?: () => void;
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

/** Where an attempt of a background read made under `context` comes from, as the budget of
 *  background starts orders it: its origin, but `targeted` for a recovery read that a targeted
 *  refresh has reached since (`ReadOwner.targeted`). */
export function attemptOrigin(
  context: Extract<ReadRequestContext, { readonly purpose: "background" }>
): ReadOrigin {
  return context.query?.targeted.aborted === true ? "targeted" : context.origin;
}

/** Where the page keeps its browser's identifier: the origin's `localStorage`, which every tab of
 *  the browser shares and a reload keeps. */
const BROWSER_STORAGE_KEY = "dispatch.web-browser";

/**
 * An identifier as `uuidV4` writes one: a v4 UUID, lowercase hex digits and hyphens alone, so the
 * request line writes it as it is, well inside the 256 bytes it keeps of one. `uuidV4` draws it
 * from `crypto.getRandomValues`, which every origin has. `crypto.randomUUID` exists only in a
 * secure context, and Dispatch opened over plain HTTP by a name other than loopback is not one, so
 * an identifier minted from it would throw there on the page's first request (`lib/send-key.ts`
 * mints its keys through the same module, `@legion/contracts/ids`, for the same reason). A kept
 * value of any other shape - written by hand, or cut short - is no identifier of this page's, and
 * the page mints one in its place.
 */
const IDENTIFIER = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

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
  const minted = uuidV4();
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
  tab ??= uuidV4();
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
