import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import { utf8Bytes } from "@legion/contracts/dispatch-text-rules";
import { Button, innermostModal, NOTICE_LAYER } from "@legion/design/ui";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { runningEntry } from "../../api/build";
import { REQUEST_DEADLINE_MS } from "../../api/client";
import {
  requireBuildReload,
  subscribeEndedRoute,
  subscribeReload,
} from "../../api/event-compatibility";
import { backgroundRead, waitForStart } from "../../api/read-purpose";
import { webRequestHeaders } from "../../api/request-context";
import { focusOwnStop } from "../../components/focus-place";
import { useFootInset } from "../../hooks/useFootInset";
import { beginRead, endRead } from "../../lib/read-observation";
import { borderStrong, surfaceBg, textSecondaryOnSurface } from "../../theme/shell-classes";
import { writeStorage } from "../writes/write-storage";
import { focusOnDocument } from "./roving";
import { reloadAfterSave, UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

const CHUNK_RELOADS_STORAGE_KEY = "dispatch.chunk-reloads";
const CHUNK_RELOAD_BUDGET = 3;
const CHUNK_RELOAD_WINDOW_MS = 5 * 60_000;
const VERSION_CHECK_INTERVAL_MS = 60_000;
const CHECKS_WHILE_ROLLING = 10;
const DASHBOARD_BUILDS_PATH = "/api/v2/dashboard-builds";

interface NavigateEvent extends Event {
  readonly destination: { readonly sameDocument: boolean; readonly url: string };
  readonly downloadRequest: string | null;
}

interface Navigation {
  addEventListener(type: "navigate", listener: (event: NavigateEvent) => void): void;
  removeEventListener(type: "navigate", listener: (event: NavigateEvent) => void): void;
}

type Deployment = "changed" | "rolling" | "same" | "unknown";

let deploymentWaits: Promise<Deployment> | undefined;

export function readDeployment(): Promise<Deployment> {
  if (deploymentWaits !== undefined) return deploymentWaits;
  const start = waitForStart(backgroundRead());
  if (start === undefined) return askDeployment();
  deploymentWaits = start
    .finally(() => {
      deploymentWaits = undefined;
    })
    .then(askDeployment);
  return deploymentWaits;
}

async function askDeployment(): Promise<Deployment> {
  const running = runningEntry();
  const read = beginRead(DASHBOARD_BUILDS_PATH);
  let body = "";
  try {
    const response = await fetch(DASHBOARD_BUILDS_PATH, {
      cache: "no-store",
      headers: webRequestHeaders("background"),
      signal: AbortSignal.timeout(REQUEST_DEADLINE_MS),
    });
    if (response.status === 410) {
      body = await response.text();
      const { code } = JSON.parse(body) as { code?: unknown };
      if (code === "BUILD_RETIRED") requireBuildReload();
      return "unknown";
    }
    if (response.status !== 200) {
      return "unknown";
    }
    body = await response.text();
  } finally {
    endRead(read, utf8Bytes(body));
  }
  const { items, total } = JSON.parse(body) as Partial<PageOfDashboardBuildV2>;
  if (typeof total === "number" && total > 1) {
    return "rolling";
  }
  const newest = total === 1 ? items?.[0]?.entry : undefined;
  if (typeof newest !== "string") {
    return "unknown";
  }
  return running !== "" && newest !== running ? "changed" : "same";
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
  if (leavingPage) {
    chunkReloadAskedAt = undefined;
    chunkReloadTaken = false;
  }
  leavingPage = false;
  lastDownloadUrl = undefined;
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

let chunkReloadOwed = false;

let chunkReloadTaken = false;

function spendAskedChunkReload(): void {
  const askedAt = chunkReloadAskedAt;
  if (askedAt === undefined || !chunkReloadTaken) {
    return;
  }
  chunkReloadAskedAt = undefined;
  chunkReloadTaken = false;
  spendChunkReload(askedAt);
}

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
    if (leavingPage) {
      chunkReloadAskedAt = undefined;
      chunkReloadOwed = true;
      return false;
    }
    chunkReloadAskedAt ??= now;
    chunkReloadTaken = true;
    return true;
  });
}

declare global {
  interface Window {
    __dispatchChunkFailed?: () => void;
  }
}

export function installChunkFailureRecovery(): () => void {
  const { navigation }: Window & { readonly navigation?: Navigation } = window;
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

export function DeploymentResilience(): ReactNode {
  const [updateAvailable, setUpdateAvailable] = useState(false);
  const reload = usePersonReload();
  const dismissed = useRef(false);
  const noticed = useRef(false);
  const lastVersionCheckAt = useRef(0);
  const bannerRef = useRef<HTMLElement>(null);
  useFootInset(bannerRef, updateAvailable, "banner");

  useEffect(() => {
    if (updateAvailable) noticed.current = true;
  }, [updateAvailable]);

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
    let row: { checksLeft: number } | undefined;
    let nextCheck: ReturnType<typeof setTimeout> | undefined;
    const untilNextCheck = () => {
      const sinceLast = Date.now() - lastVersionCheckAt.current;
      return sinceLast < 0 ? 0 : VERSION_CHECK_INTERVAL_MS - sinceLast;
    };
    const checkForUpdate = () => {
      if (untilNextCheck() > 0) {
        return;
      }
      clearTimeout(nextCheck);
      lastVersionCheckAt.current = Date.now();
      const checkedFor = row;
      void readDeployment()
        .catch(() => "unknown" as const)
        .then((deployment) => {
          if (deployment === "changed" && !dismissed.current) {
            setUpdateAvailable(true);
          }
          if (checkedFor === undefined || checkedFor !== row) return;
          const told = deployment === "changed" || deployment === "same";
          if (told || checkedFor.checksLeft === 0) {
            row = undefined;
            return;
          }
          checkedFor.checksLeft -= 1;
          checkInTurn();
        });
    };
    const checkInTurn = () => {
      clearTimeout(nextCheck);
      if (noticed.current) return;
      const wait = untilNextCheck();
      if (wait > 0) nextCheck = setTimeout(checkInTurn, wait);
      else checkForUpdate();
    };
    const unsubscribe = subscribeEndedRoute(() => {
      if (row !== undefined) return;
      row = { checksLeft: CHECKS_WHILE_ROLLING };
      checkInTurn();
    });

    window.addEventListener("focus", checkForUpdate);
    return () => {
      window.removeEventListener("focus", checkForUpdate);
      unsubscribe();
      clearTimeout(nextCheck);
      row = undefined;
    };
  }, []);

  return (
    <div aria-live="off" className="contents">
      {updateAvailable ? (
        <section
          aria-label="A new version is available"
          className={`fixed right-4 bottom-[calc(var(--foot-layer-inset,0px)_+_1rem)] left-4 ${NOTICE_LAYER} mx-auto flex max-w-md items-center justify-between gap-3 rounded-lg border p-3 shadow-lg ${surfaceBg} ${borderStrong}`}
          ref={bannerRef}
          role="status"
        >
          <p className={`text-sm ${textSecondaryOnSurface}`}>
            {reload.held
              ? UNSAVED_HOLD_WORDS
              : "A new version is available - Reload to receive all updates"}
          </p>
          <div className="flex shrink-0 items-center gap-2">
            <Button onClick={reload.press} type="button" variant="primary">
              Reload
            </Button>
            <Button
              aria-label="Dismiss update notice"
              onClick={() => {
                const modal = innermostModal();
                const focusHere =
                  focusOnDocument() || bannerRef.current?.contains(document.activeElement);
                if (modal !== null && focusHere) focusOwnStop(modal);
                dismissed.current = true;
                setUpdateAvailable(false);
              }}
              type="button"
              variant="ghost"
            >
              Dismiss
            </Button>
          </div>
        </section>
      ) : null}
    </div>
  );
}
