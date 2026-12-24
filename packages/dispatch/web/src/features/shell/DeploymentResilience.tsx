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
  leavingPage = false;
  lastDownloadUrl = undefined;
  chunkReloadAskedAt = undefined;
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

function spendAskedChunkReload(): void {
  const askedAt = chunkReloadAskedAt;
  if (askedAt === undefined) {
    return;
  }
  chunkReloadAskedAt = undefined;
  spendChunkReload(askedAt);
}

function reloadForChunkFailure(event: Event): void {
  if (event.defaultPrevented || leavingPage) {
    return;
  }
  if (!navigator.onLine) {
    return;
  }
  if (chunkReloadAskedAt !== undefined) {
    return;
  }
  if (recentChunkReloads(Date.now()).length >= CHUNK_RELOAD_BUDGET) {
    return;
  }
  chunkReloadAskedAt = Date.now();
  window.location.reload();
}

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

  return () => {
    window.removeEventListener("beforeunload", markPageLeaving);
    navigation?.removeEventListener("navigate", markPageLeavingForAnotherDocument);
    window.removeEventListener("pagehide", spendAskedChunkReload);
    window.removeEventListener("pageshow", markPageStaying);
    window.removeEventListener("pointerdown", markPageStaying, { capture: true });
    window.removeEventListener("keydown", markPageStaying, { capture: true });
    document.removeEventListener("visibilitychange", markPageStayingWhenVisible);
    window.removeEventListener("vite:preloadError", reloadForChunkFailure);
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

export function DeploymentResilience(): ReactNode {
  const [updateAvailable, setUpdateAvailable] = useState(false);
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
          window.location.reload();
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
        A new version is available - Reload to receive all updates
      </p>
      <div className="flex shrink-0 items-center gap-2">
        <button
          className={`rounded-lg px-3 py-1.5 text-sm font-semibold ${primaryButtonBg} ${primaryButtonHoverBg}`}
          onClick={() => window.location.reload()}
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
