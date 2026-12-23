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

const CHUNK_RELOADS_STORAGE_KEY = "dispatch.chunk-reloads";
const CHUNK_RELOAD_BUDGET = 3;
const CHUNK_RELOAD_WINDOW_MS = 5 * 60_000;
const VERSION_CHECK_INTERVAL_MS = 60_000;
const DASHBOARD_BUILDS_PATH = "/api/v1/dashboard/builds";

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

async function deploymentChanged(): Promise<boolean> {
  const running = runningBuild();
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

let leavingPage = false;

function markPageLeaving(): void {
  leavingPage = true;
}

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

// `<link>` is seen first by `web/index.html`'s inline script, which hands it to this recovery
// (`window.__dispatchChunkFailed`) while it runs; whichever of the two asks first, the reload is
// asked for once (`chunkReloadAskedAt`) and waits for the save.
export function installChunkFailureRecovery(): () => void {
  const navigation = window.navigation;
  window.addEventListener("beforeunload", markPageLeaving);
  navigation?.addEventListener("navigate", markPageLeavingForAnotherDocument);
  window.addEventListener("pagehide", spendAskedChunkReload);
  window.addEventListener("pageshow", markPageStaying);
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

const TEXT_INPUT_TYPES: Readonly<Record<string, true>> = {
  email: true,
  number: true,
  password: true,
  search: true,
  tel: true,
  text: true,
  url: true,
};

const EDITABLE_REGION = '[contenteditable]:not([contenteditable="false"])';

const OPEN_DIALOG = 'dialog[open], [role="dialog"], [role="alertdialog"], [aria-modal="true"]';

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
      className={`fixed right-4 bottom-[calc(var(--foot-layer-inset,0px)_+_1rem)] left-4 z-50 mx-auto flex max-w-md items-center justify-between gap-3 rounded-xl border p-3 shadow-lg ${surfaceBg} ${borderStrong}`}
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
