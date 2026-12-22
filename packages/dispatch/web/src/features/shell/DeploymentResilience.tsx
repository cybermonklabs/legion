import {
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DISPATCH_WEB_BUILD_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { utf8Bytes } from "@legion/contracts/dispatch-text-rules";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { runningBuild } from "../../api/build";
import { REQUEST_DEADLINE_MS } from "../../api/client";
import { subscribeReload } from "../../api/event-compatibility";
import { useFootInset } from "../../hooks/useFootInset";
import { beginRead, endRead } from "../../lib/read-observation";
import {
  borderStrong,
  dismissButtonText,
  focusVisibleRing,
  primaryButtonBg,
  primaryButtonHoverBg,
  surfaceBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { writeStorage } from "../writes/write-storage";
import { reloadAfterSave, UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

// The tab's recovery reloads, as a JSON array of the epoch-millisecond times they started: a chunk
// that failed to download reloads the page while fewer than CHUNK_RELOAD_BUDGET of them fall in the
// last CHUNK_RELOAD_WINDOW_MS. `web/index.html`'s inline script keeps the same rule on the same key
// for a script or stylesheet that failed before any of this bundle ran, so the two share one
// budget whichever failed first. The budget renews, so a tab open across many deployments recovers
// from each, and a page whose assets fail on every load still stops after three reloads rather than
// reloading for ever. The earlier once-only key, `dispatch.reloaded-for-chunk`, is neither read nor
// written: a page of an older build in the same tab keeps spending it on its own.
const CHUNK_RELOADS_STORAGE_KEY = "dispatch.chunk-reloads";
const CHUNK_RELOAD_BUDGET = 3;
const CHUNK_RELOAD_WINDOW_MS = 5 * 60_000;
const VERSION_CHECK_INTERVAL_MS = 60_000;
// GET /api/v1/dashboard/builds answers `{serving, live}`: the entry chunk of the build the
// answering process serves, and the entry chunks of the builds every live server process serves.
const DASHBOARD_BUILDS_PATH = "/api/v1/dashboard/builds";

// The Navigation API, as much of it as this module uses: TypeScript's DOM library does not declare
// it yet, and a browser without it leaves `window.navigation` undefined.
interface NavigateEvent extends Event {
  readonly destination: { readonly sameDocument: boolean; readonly url: string };
  readonly downloadRequest: string | null;
}

interface Navigation {
  addEventListener(type: "navigate", listener: (event: NavigateEvent) => void): void;
  removeEventListener(type: "navigate", listener: (event: NavigateEvent) => void): void;
}

declare global {
  interface Window {
    readonly navigation?: Navigation;
  }
}

// Whether to offer the reload notice: only when every live server process serves one build, and it
// is not this tab's. One request answers it, from whichever process the load balancer picks, since
// every process reads the same registry; asking `/` instead named the build of that one process,
// so during a rolling update or a rollback, while two builds are live, a tab was told to reload
// into a page the next request could replace with its own build again. Anything but a 200 offers
// nothing: a 404 from a process older than the route (one of the two during a roll), a 401, a 5xx,
// and a network failure, which rejects and which the caller swallows. A page that names no entry
// chunk offers nothing either: the build ID it falls back to (`runningBuild`) is never a live entry
// path, so under `bun run dev` every focus would offer a reload. The check names the page's build,
// as every request of the page does (`DispatchApiClient.answered`).
//
// The request is held to the read deadline, its body included, so a check Dispatch never answers
// gives up rather than holding one of the browser's few connections to it for good (INFRA-258).
async function deploymentChanged(): Promise<boolean> {
  const running = runningBuild();
  // The check keeps its own fetch, out of the client's retries and its record of whether Dispatch
  // can be reached; it is a read of the page all the same (`lib/read-observation.ts`).
  const read = beginRead(DASHBOARD_BUILDS_PATH);
  let body = "";
  try {
    const response = await fetch(DASHBOARD_BUILDS_PATH, {
      cache: "no-store",
      ...(running === "" ? {} : { headers: { [DISPATCH_WEB_BUILD_HEADER]: running } }),
      signal: AbortSignal.timeout(REQUEST_DEADLINE_MS),
    });
    if (response.status !== 200) {
      return false;
    }
    body = await response.text();
  } finally {
    endRead(read, utf8Bytes(body));
  }
  const { live } = JSON.parse(body) as { live?: unknown };
  if (!Array.isArray(live) || live.length !== 1) {
    return false;
  }
  const [newest] = live;
  return (
    typeof newest === "string" && DASHBOARD_ENTRY_CHUNK_PATTERN.test(running) && newest !== running
  );
}

// Set from the start of a navigation away from this page (`beforeunload`, or the Navigation API's
// `navigate` to another document, since iOS Safari never fires `beforeunload`) until the page is
// plainly still the reader's: shown again (`pageshow`, which a back/forward-cache restore fires,
// or the tab becoming visible again), or pressed (a pointer or a key on it). WebKit and Firefox
// cancel the chunk downloads still in flight when a navigation starts, WebKit also refuses the ones
// the page starts after it, and Vite reports each as a failed chunk. Those are not a replaced
// deployment, and a reload then would replace the reader's navigation with a reload of the page
// they are leaving. A navigation can also not happen after all - cancelled at another page's leave
// prompt, stopped, or answered by the server with a download - and no event says so; the press or
// the return that follows is what ends the state, never a timer, since a refusal can arrive any
// number of tasks after the navigation started.
let leavingPage = false;

function markPageLeaving(): void {
  leavingPage = true;
}

// A route change inside the app is a navigation within this document. A link with `download`
// (Dispatch's Download version links) fires `navigate` to another document too, with
// `downloadRequest` set, and then downloads the file and leaves the page where it is. Firefox
// (Playwright's build, at least) then fires a second `navigate` for the same click, to the same
// URL with no `downloadRequest`, so that immediate navigation is skipped. Once the page is
// plainly still in use, the next navigation to that URL leaves like any other. iOS Safari fires
// `navigate` from 26.2, for a link followed or a form submitted but not for an address the reader
// types.
let lastDownloadUrl: string | undefined;

function markPageLeavingForAnotherDocument(event: NavigateEvent): void {
  if (event.destination.sameDocument) {
    return;
  }
  const download = lastDownloadUrl;
  lastDownloadUrl = undefined;
  if (event.downloadRequest !== null) {
    lastDownloadUrl = event.destination.url;
    return;
  }
  if (event.destination.url !== download) {
    leavingPage = true;
  }
}

function markPageStaying(): void {
  // A reload the reader turned down at a leave prompt - one an unconfirmed keyed send raises -
  // leaves the tab's budget as it was: the page is plainly still theirs, so nothing is spent. Such
  // a prompt follows `beforeunload`, so the page that was leaving is the one whose reload was
  // refused. A page that was not leaving has a recovery reload still waiting for the open
  // documents' save (`reloadAfterSave`), which the reader cannot stop and which will happen, so
  // that reload's record stays and `pagehide` spends it: a reader typing through the wait is the
  // case that wait exists for, and the reload it takes counts against the budget like any other.
  if (leavingPage) {
    chunkReloadAskedAt = undefined;
    chunkReloadTaken = false;
  }
  leavingPage = false;
  lastDownloadUrl = undefined;
  // A reload given up for a navigation that did not happen after all is still owed.
  if (chunkReloadOwed) {
    chunkReloadOwed = false;
    reloadForChunkFailure();
  }
}

function markPageStayingWhenVisible(): void {
  if (document.visibilityState === "visible") {
    markPageStaying();
  }
}

// The recovery reloads of this tab that started within the window before `now`. A value that does
// not parse as an array of times reads as none, and the next reload overwrites it.
function recentChunkReloads(now: number): number[] {
  let stored: unknown;
  try {
    stored = JSON.parse(window.sessionStorage.getItem(CHUNK_RELOADS_STORAGE_KEY) ?? "[]");
  } catch {
    return [];
  }
  if (!Array.isArray(stored)) {
    return [];
  }
  return stored.filter(
    (time): time is number => typeof time === "number" && now - time < CHUNK_RELOAD_WINDOW_MS
  );
}

/**
 * Spends one of the tab's recovery reloads at `now` and says whether one was left: true records
 * `now` (dropping the times that have left the window) and the caller reloads; false records
 * nothing, and so does a write the browser refuses (a full quota, a storage it denies the page),
 * since a reload no record counts could repeat for ever. The same rule as `web/index.html`'s
 * inline script, which shares the key and stops its own reload when the write fails.
 */
export function spendChunkReload(now: number): boolean {
  const recent = recentChunkReloads(now);
  if (recent.length >= CHUNK_RELOAD_BUDGET) {
    return false;
  }
  recent.push(now);
  try {
    window.sessionStorage.setItem(CHUNK_RELOADS_STORAGE_KEY, JSON.stringify(recent));
  } catch {
    return false;
  }
  return true;
}

// When a chunk failure asked for one of the tab's recovery reloads and the page has not gone yet;
// undefined otherwise. The reload is spent as the page goes (`pagehide`), at that time, rather than
// when it is asked for: the browser may never leave - a leave prompt the reader cancels, a reload
// something else stops - and a reload asked for and never taken would leave the budget one short
// with the failed chunk still on the page.
let chunkReloadAskedAt: number | undefined;

// Whether a chunk failure's reload was given up for a navigation the reader began during the wait
// for the save: asked again once the page is plainly still theirs (`markPageStaying`).
let chunkReloadOwed = false;

// Whether the reload asked for (`chunkReloadAskedAt`) has been taken: its wait for the open
// documents' save settled and it called `window.location.reload()`. A page that goes before that -
// the reader followed a link while the save was still settling - goes for the reader's navigation,
// not for the reload, so its `pagehide` spends nothing.
let chunkReloadTaken = false;

function spendAskedChunkReload(): void {
  const askedAt = chunkReloadAskedAt;
  if (askedAt === undefined || !chunkReloadTaken) {
    return;
  }
  chunkReloadAskedAt = undefined;
  chunkReloadTaken = false;
  // The ask wrote this record once already (`chunkReloadRecordable`). A storage that refuses it
  // now, between the ask and the page's going, keeps no record of this one reload; the reload
  // still happens, and the next load's ask finds the storage refusing and reloads nothing.
  spendChunkReload(askedAt);
}

/**
 * Whether the tab's record of recovery reloads takes one more at `now`: it writes the record with
 * `now` added, as the reload's spend at `pagehide` will, and then puts the record back as it was,
 * so nothing is spent before the page goes. A write the browser refuses (a full quota, a storage
 * it denies the page) answers false: a reload no record would count is one nothing bounds, so it
 * is not asked for, as `web/index.html`'s inline script reloads nothing it cannot record.
 */
function chunkReloadRecordable(now: number): boolean {
  try {
    const before = window.sessionStorage.getItem(CHUNK_RELOADS_STORAGE_KEY);
    window.sessionStorage.setItem(
      CHUNK_RELOADS_STORAGE_KEY,
      JSON.stringify([...recentChunkReloads(now), now])
    );
    if (before === null) window.sessionStorage.removeItem(CHUNK_RELOADS_STORAGE_KEY);
    else window.sessionStorage.setItem(CHUNK_RELOADS_STORAGE_KEY, before);
    return true;
  } catch {
    return false;
  }
}

// Reloads the page for a chunk that failed to download while online, from the tab's budget, once
// the open documents' input is saved (`reloadAfterSave`), and never where the tab could not record
// the reload (`chunkReloadRecordable`).
function reloadForChunkFailure(): void {
  if (leavingPage) {
    return;
  }
  // A chunk that fails to download while the browser is offline is a network outage, not a
  // replaced deployment: reloading now would swap the app for the browser's offline page.
  if (!navigator.onLine) {
    return;
  }
  if (chunkReloadAskedAt !== undefined) {
    return;
  }
  const now = Date.now();
  if (recentChunkReloads(now).length >= CHUNK_RELOAD_BUDGET || !chunkReloadRecordable(now)) {
    return;
  }
  chunkReloadAskedAt = now;
  void reloadAfterSave(() => {
    // The reader began leaving the page while the save settled - a link followed, a form sent, an
    // address typed. Their navigation stands: this reload would replace it, and the page they come
    // back to meets the same failure with the tab's budget as it was.
    if (leavingPage) {
      chunkReloadAskedAt = undefined;
      chunkReloadOwed = true;
      return false;
    }
    // A key press during the wait may have ended the ask (`markPageStaying`): the reload taken
    // now is spent all the same.
    chunkReloadAskedAt ??= now;
    chunkReloadTaken = true;
    return true;
  });
}

declare global {
  interface Window {
    /** Set while this bundle's chunk recovery runs: `web/index.html`'s inline script calls it for
     *  a script, module preload or stylesheet of this build that failed to download, in place of
     *  its own reload at once, so a reload waits for the open documents' save. */
    __dispatchChunkFailed?: () => void;
  }
}

// Vite dispatches `vite:preloadError` for a chunk or one of its stylesheets that failed to
// download, and throws the failure to the importer unless the event is default-prevented. A
// prevented failure of the chunk itself resolves the import with `undefined`, which the importer
// reads as a module and fails on with a TypeError that says nothing about the download; a
// prevented stylesheet failure loads the module without its styles. So the handler never
// prevents it: the importer always sees the failure itself, and the page also reloads from the
// tab's budget, never while it is being left. A failed chunk or stylesheet Vite preloaded through a
// `<link>` is seen first by `web/index.html`'s inline script, which hands it to this recovery
// (`window.__dispatchChunkFailed`) while it runs; whichever of the two asks first, the reload is
// asked for once (`chunkReloadAskedAt`) and waits for the save.
export function installChunkFailureRecovery(): () => void {
  const navigation = window.navigation;
  window.addEventListener("beforeunload", markPageLeaving);
  navigation?.addEventListener("navigate", markPageLeavingForAnotherDocument);
  window.addEventListener("pagehide", spendAskedChunkReload);
  window.addEventListener("pageshow", markPageStaying);
  // Captured on the window, so a handler that stops a press from propagating cannot hide it.
  window.addEventListener("pointerdown", markPageStaying, { capture: true });
  window.addEventListener("keydown", markPageStaying, { capture: true });
  document.addEventListener("visibilitychange", markPageStayingWhenVisible);
  window.addEventListener("vite:preloadError", reloadForChunkFailure);
  window.__dispatchChunkFailed = reloadForChunkFailure;

  return () => {
    window.removeEventListener("beforeunload", markPageLeaving);
    navigation?.removeEventListener("navigate", markPageLeavingForAnotherDocument);
    window.removeEventListener("pagehide", spendAskedChunkReload);
    window.removeEventListener("pageshow", markPageStaying);
    window.removeEventListener("pointerdown", markPageStaying, { capture: true });
    window.removeEventListener("keydown", markPageStaying, { capture: true });
    document.removeEventListener("visibilitychange", markPageStayingWhenVisible);
    window.removeEventListener("vite:preloadError", reloadForChunkFailure);
    if (window.__dispatchChunkFailed === reloadForChunkFailure) {
      delete window.__dispatchChunkFailed;
    }
    // Nothing of this recovery is left to spend a reload it asked for, so its record ends here.
    chunkReloadAskedAt = undefined;
    chunkReloadTaken = false;
    chunkReloadOwed = false;
    markPageStaying();
  };
}

// The other half of the offline-chunk policy above: the editor, Yjs, and Hocuspocus are
// code-split so the issue route does not pay for them until a document mounts. A chunk that
// fails to download while the browser is offline is retried once the network returns; Chromium
// caches a failed module fetch in its module map, so that retry can reject again, in which case
// the failure propagates like an online one and reaches `reloadForChunkFailure`, which reloads
// while the tab's budget lasts.
export async function importWhenOnline<T>(load: () => Promise<T>): Promise<T> {
  for (;;) {
    try {
      return await load();
    } catch (error) {
      if (navigator.onLine) {
        throw error;
      }
      await new Promise<void>((resolve) => {
        window.addEventListener("online", () => resolve(), { once: true });
      });
    }
  }
}

// The input types a reader types text into: a field of another type (a checkbox, a date, a
// colour) holds a choice the page's own state can show again, not words the reader would lose.
const TEXT_INPUT_TYPES: Readonly<Record<string, true>> = {
  email: true,
  number: true,
  password: true,
  search: true,
  tel: true,
  text: true,
  url: true,
};

// The editable regions a reader types into besides a field: `contenteditable` set to anything but
// "false", as the document editor sets it.
const EDITABLE_REGION = '[contenteditable]:not([contenteditable="false"])';

// An open dialog, which holds what the reader was doing even where no field in it holds text yet.
const OPEN_DIALOG = 'dialog[open], [role="dialog"], [role="alertdialog"], [aria-modal="true"]';

/**
 * Whether the page holds something a reload would throw away that no store keeps: an open dialog
 * (the create-issue dialog keeps its title and spec in its own fields), a text field that is not
 * empty, or an editable region with text in it. The draft stores keep only the composers' text
 * (`draft-store.ts`) and the write store only what the reader pressed (`write-storage.ts`), so a
 * page that reloads by itself (a retired build, below) does so only where this is false.
 */
function holdsUnkeptInput(): boolean {
  if (document.querySelector(OPEN_DIALOG) !== null) {
    return true;
  }
  for (const field of document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(
    "input, textarea"
  )) {
    const typed = field instanceof HTMLTextAreaElement || TEXT_INPUT_TYPES[field.type] === true;
    if (typed && !field.disabled && !field.readOnly && field.value !== "") {
      return true;
    }
  }
  for (const region of document.querySelectorAll(EDITABLE_REGION)) {
    if ((region.textContent ?? "").trim() !== "") {
      return true;
    }
  }
  return false;
}

/**
 * Offers a deliberate reload once every live server process serves one build other than the
 * page's. A page whose build Dispatch retired (`LIVE_SOCKET_BUILD_RETIRED_CLOSE`) reloads by itself
 * while it is hidden, holds no write still out and nothing typed or open that a reload would lose
 * (`holdsUnkeptInput`), and has a recovery reload left; any other retired page offers Reload, even
 * where the reader dismissed the notice before, since its live updates have stopped. It loads no
 * chunk ahead of a deploy: a tab that needs a chunk the new build no longer serves reloads
 * (`installChunkFailureRecovery`). The reload paths wait for open documents' input to be saved
 * or shown as not saved (`reloadAfterSave`).
 */
export function DeploymentResilience(): ReactNode {
  const [updateAvailable, setUpdateAvailable] = useState(false);
  // The Reload a person presses: a press whose save reported input the store refused leaves the
  // page showing that input with Copy text (`UnsavedInput`), and the next press reloads.
  const reload = usePersonReload();
  const dismissed = useRef(false);
  const lastVersionCheckAt = useRef(0);
  // The banner is the one float of the foot's banner layer (`hooks/useFootInset.ts` lists the
  // foot's layers and the elements in each). It stands 1rem above the page layer's property, which
  // the hook chooses so the banner lies over no page element and stays on the screen. It has no
  // floor. The hook holds its height, so the status corner keeps clear of it.
  const bannerRef = useRef<HTMLElement>(null);
  useFootInset(bannerRef, updateAvailable, "banner");

  useEffect(
    () =>
      subscribeReload((reason) => {
        const retired = reason === "build-retired";
        if (
          retired &&
          document.visibilityState === "hidden" &&
          !writeStorage().holdsUnconfirmed() &&
          !holdsUnkeptInput() &&
          spendChunkReload(Date.now())
        ) {
          void reloadAfterSave();
          return;
        }
        if (retired || !dismissed.current) setUpdateAvailable(true);
      }),
    []
  );

  useEffect(() => {
    const checkForUpdate = () => {
      const now = Date.now();
      if (now - lastVersionCheckAt.current < VERSION_CHECK_INTERVAL_MS) {
        return;
      }
      lastVersionCheckAt.current = now;
      void deploymentChanged()
        .then((changed) => {
          if (changed && !dismissed.current) {
            setUpdateAvailable(true);
          }
        })
        .catch(() => undefined);
    };

    window.addEventListener("focus", checkForUpdate);
    return () => window.removeEventListener("focus", checkForUpdate);
  }, []);

  if (!updateAvailable) {
    return null;
  }

  return (
    <section
      aria-label="A new version is available"
      className={`fixed right-4 bottom-[calc(var(--foot-page-inset,0px)_+_1rem)] left-4 z-50 mx-auto flex max-w-md items-center justify-between gap-3 rounded-xl border p-3 shadow-lg ${surfaceBg} ${borderStrong}`}
      ref={bannerRef}
      role="status"
    >
      <p className={`text-sm ${textSecondaryOnSurface}`}>
        {reload.held
          ? UNSAVED_HOLD_WORDS
          : "A new version is available - Reload to receive all updates"}
      </p>
      <div className="flex shrink-0 items-center gap-2">
        <button
          className={`rounded-lg px-3 py-1.5 text-sm font-semibold ${primaryButtonBg} ${primaryButtonHoverBg}`}
          onClick={reload.press}
          type="button"
        >
          Reload
        </button>
        <button
          aria-label="Dismiss update notice"
          className={`rounded-lg p-1.5 text-sm ${dismissButtonText} focus-visible:ring-2 ${focusVisibleRing}`}
          onClick={() => {
            dismissed.current = true;
            setUpdateAvailable(false);
          }}
          type="button"
        >
          Dismiss
        </button>
      </div>
    </section>
  );
}
