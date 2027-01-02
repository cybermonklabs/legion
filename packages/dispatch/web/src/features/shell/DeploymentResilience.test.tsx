import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { type MutationKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the window focus events below have no user-event form - the deployment check runs on the tab regaining focus, not on any element.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { frameAndTasks } from "../../__tests__/frames";
import { heldSession } from "../../__tests__/held-session";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { signedInClient } from "../../__tests__/reloaded-write";
import { runningPage } from "../../__tests__/running-page";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import { requireBuildReload, requireEventReload } from "../../api/event-compatibility";
import {
  assertDeleteWire,
  confirmDelete,
  deleteMode,
  deletePath,
  deleteTextPath,
  earlierDeleteUncertain,
  observeDeleteFetch,
} from "../../app-sign-out-fixture";
import { KeptPanel } from "../../components/KeptPanel";
import { KeymapProvider } from "../../components/KeymapProvider";
import { liveViewsOf, liveViewsSignedIn } from "../agent-view/live-views";
import { composerNameOf } from "../conversation/composer-names";
import { MentionComposer } from "../conversation/MentionComposer";
import { draftStoresSignedIn, unsentDraftsOf } from "../conversation/unsent-drafts";
import { UnsavedInput } from "../doc/UnsavedInput";
import { setAnswerDraft } from "../inbox/answer-drafts";
import { InboxDrawer } from "../inbox/InboxDrawer";
import { issueAsk, mockAskReads } from "../inbox/inbox-fixture";
import { mockIssueReads } from "../inbox/inbox-page-fixture";
import { setReplyDraft } from "../inbox/reply-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { STORE_NAMES, type StoreName } from "../writes/draft-store";
import { entryNames } from "../writes/tab-storage";
import { writesOf } from "../writes/useWrites";
import { type KeptState, type KeptWrite, writeStorage } from "../writes/write-storage";
import { AppDialog } from "./AppDialog";
import {
  DeploymentResilience,
  importWhenOnline,
  installChunkFailureRecovery,
  spendChunkReload,
} from "./DeploymentResilience";
import { ShortcutHelp } from "./ShortcutHelp";
import { DOCUMENT_PLACE, holdKeysOfALostText } from "./typing-hold";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function withOnLine<T>(onLine: boolean, run: () => Promise<T>): Promise<T> {
  const descriptor = Object.getOwnPropertyDescriptor(Navigator.prototype, "onLine");
  Object.defineProperty(navigator, "onLine", { configurable: true, value: onLine });
  return run().finally(() => {
    Reflect.deleteProperty(navigator, "onLine");
    if (descriptor !== undefined) {
      Object.defineProperty(Navigator.prototype, "onLine", descriptor);
    }
  });
}

function navigateEvent(
  sameDocument: boolean,
  downloadRequest: string | null = null,
  url = "http://localhost/elsewhere"
): Event {
  return Object.assign(new Event("navigate"), {
    destination: { sameDocument, url },
    downloadRequest,
  });
}

function backgroundReadOf(build?: string): unknown {
  return {
    "Dispatch-Web-Browser": expect.any(String),
    ...(build === undefined ? {} : { "Dispatch-Web-Build": build }),
    "Dispatch-Web-Read": "background",
    "Dispatch-Web-Tab": expect.any(String),
  };
}

const recoveryUninstalls = new Set<() => void>();

function installChunkFailureRecoveryForTest(): void {
  recoveryUninstalls.add(installChunkFailureRecovery());
}

afterEach(() => {
  for (const uninstall of recoveryUninstalls) uninstall();
  recoveryUninstalls.clear();
});

function storedChunkReloads(): unknown {
  const value = window.sessionStorage.getItem("dispatch.chunk-reloads");
  return value === null ? null : JSON.parse(value);
}

const minute = 60_000;

test("Vite preload errors reload the page three times in five minutes, then not, and always reach their importer", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const start = 1_800_000_000_000;
  let now = start;
  const dateNow = spyOn(Date, "now").mockImplementation(() => now);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const failAt = (time: number) => {
    now = time;
    const failure = new Event("vite:preloadError", { cancelable: true });
    window.dispatchEvent(failure);
    window.dispatchEvent(new Event("pagehide"));
    return failure.defaultPrevented;
  };

  try {
    const prevented = [
      failAt(start),
      failAt(start + minute),
      failAt(start + 2 * minute),
      failAt(start + 4 * minute),
    ];

    expect(prevented).toEqual([false, false, false, false]);
    expect(reload).toHaveBeenCalledTimes(3);
    expect(storedChunkReloads()).toEqual([start, start + minute, start + 2 * minute]);
  } finally {
    reload.mockRestore();
    dateNow.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a failure after the oldest recovery reload has left the five minutes reloads again", () => {
  window.sessionStorage.clear();
  const start = 1_800_000_000_000;

  try {
    expect([
      spendChunkReload(start),
      spendChunkReload(start + minute),
      spendChunkReload(start + 2 * minute),
      spendChunkReload(start + 5 * minute - 1),
    ]).toEqual([true, true, true, false]);
    expect(storedChunkReloads()).toEqual([start, start + minute, start + 2 * minute]);

    expect(spendChunkReload(start + 5 * minute)).toBe(true);
    expect(storedChunkReloads()).toEqual([start + minute, start + 2 * minute, start + 5 * minute]);
    expect(spendChunkReload(start + 5 * minute + 1)).toBe(false);
  } finally {
    window.sessionStorage.clear();
  }
});

test("a stored value that does not parse as a list of times reads as no reloads and is overwritten", () => {
  const now = 1_800_000_000_000;
  const stored = ["true", "not json", "{}", '"3"', `[null, "x", ${now}]`].map((value) => {
    window.sessionStorage.clear();
    window.sessionStorage.setItem("dispatch.chunk-reloads", value);
    return { reloads: spendChunkReload(now), value, after: storedChunkReloads() };
  });
  window.sessionStorage.clear();

  expect(stored).toEqual([
    { reloads: true, value: "true", after: [now] },
    { reloads: true, value: "not json", after: [now] },
    { reloads: true, value: "{}", after: [now] },
    { reloads: true, value: '"3"', after: [now] },
    { reloads: true, value: `[null, "x", ${now}]`, after: [now, now] },
  ]);
});

test("a chunk failure's reload keeps the hold of a person who had the cursor in a document", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const stop = holdKeysOfALostText();
  const place = document.createElement("section");
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  const text = document.createElement("div");
  text.className = "ProseMirror";
  text.contentEditable = "true";
  text.tabIndex = 0;
  place.append(text);
  document.body.append(place);
  try {
    text.focus();
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);
    window.dispatchEvent(new Event("pagehide"));
    place.remove();
    stop();
    const stopAfterTheLoad = holdKeysOfALostText();
    const key = new KeyboardEvent("keydown", { cancelable: true, key: "a" });
    window.dispatchEvent(key);
    stopAfterTheLoad();
    expect(key.defaultPrevented).toBe(true);
  } finally {
    stop();
    place.remove();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a chunk that fails while the page is being left does not reload over the navigation", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const whileLeaving = new Event("vite:preloadError", { cancelable: true });
  const afterReturning = new Event("vite:preloadError", { cancelable: true });

  try {
    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(whileLeaving);

    expect(whileLeaving.defaultPrevented).toBe(false);
    expect(reload).not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();

    window.dispatchEvent(new Event("pageshow"));
    window.dispatchEvent(afterReturning);

    expect(afterReturning.defaultPrevented).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toHaveLength(1);
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a reload the reader cancels at the leave prompt spends nothing of the tab's budget", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);

  try {
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(storedChunkReloads()).toBeNull();
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);

    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toBeNull();

    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(2);
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toHaveLength(1);
  } finally {
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a navigation to another document marks the page as left where the browser has the Navigation API", () => {
  window.sessionStorage.clear();
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const navigate = (sameDocument: boolean) => navigation.dispatchEvent(navigateEvent(sameDocument));
  const failChunk = () =>
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));

  try {
    installChunkFailureRecoveryForTest();
    navigate(false);
    failChunk();
    expect(reload).not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();

    window.dispatchEvent(new Event("pageshow"));
    navigate(true);
    failChunk();
    expect(reload).toHaveBeenCalledTimes(1);
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    Reflect.deleteProperty(window, "navigation");
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a link answered with a download does not mark the page as left", () => {
  window.sessionStorage.clear();
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);

  try {
    installChunkFailureRecoveryForTest();
    navigation.dispatchEvent(navigateEvent(false, ""));
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toHaveLength(1);
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    Reflect.deleteProperty(window, "navigation");
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a page shown after a download marks a later navigation to that URL as leaving", () => {
  window.sessionStorage.clear();
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const url = "http://localhost/api/v2/artifacts/spec/versions/1";

  try {
    installChunkFailureRecoveryForTest();
    navigation.dispatchEvent(navigateEvent(false, "", url));
    window.dispatchEvent(new Event("pageshow"));
    navigation.dispatchEvent(navigateEvent(false, null, url));
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));

    expect(reload).not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    Reflect.deleteProperty(window, "navigation");
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("the second navigate Firefox fires for one Download click does not mark the page as left", () => {
  window.sessionStorage.clear();
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const file = "http://localhost/api/v2/artifacts/spec/versions/1";
  const navigate = (downloadRequest: string | null, url: string) =>
    navigation.dispatchEvent(navigateEvent(false, downloadRequest, url));
  const reloadsAfter = (...steps: (() => void)[]) => {
    window.dispatchEvent(new Event("pageshow"));
    window.sessionStorage.clear();
    reload.mockClear();
    for (const step of steps) step();
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    return reload.mock.calls.length;
  };

  try {
    installChunkFailureRecoveryForTest();
    expect({
      repeated: reloadsAfter(
        () => navigate("", file),
        () => navigate(null, file)
      ),
      thenAgain: reloadsAfter(() => navigate(null, file)),
      elsewhere: reloadsAfter(
        () => navigate("", file),
        () => navigate(null, "http://localhost/elsewhere")
      ),
    }).toEqual({ repeated: 1, thenAgain: 0, elsewhere: 0 });
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    Reflect.deleteProperty(window, "navigation");
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a page still in use after a navigation began reloads for its next chunk failure", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const failChunk = () =>
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
  const press = (type: string) => () =>
    document.body.dispatchEvent(new Event(type, { bubbles: true }));
  const stillInUse = [
    ["a pointer press", press("pointerdown")],
    ["a key press", press("keydown")],
    ["the tab shown again", () => document.dispatchEvent(new Event("visibilitychange"))],
  ] as const;

  try {
    window.dispatchEvent(new Event("beforeunload"));
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    try {
      document.dispatchEvent(new Event("visibilitychange"));
    } finally {
      Reflect.deleteProperty(document, "visibilityState");
    }
    failChunk();
    expect(reload).not.toHaveBeenCalled();

    for (const [signal, use] of stillInUse) {
      window.sessionStorage.clear();
      reload.mockClear();
      window.dispatchEvent(new Event("beforeunload"));
      failChunk();
      const whileLeaving = reload.mock.calls.length;
      use();
      failChunk();
      expect({ signal, whileLeaving, afterUse: reload.mock.calls.length }).toEqual({
        signal,
        whileLeaving: 0,
        afterUse: 1,
      });
    }
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a chunk that fails while the browser is offline is not a stale deployment: no reload, the importer sees the error", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const onLine = Object.getOwnPropertyDescriptor(Navigator.prototype, "onLine");
  Object.defineProperty(navigator, "onLine", { configurable: true, value: false });
  const failure = new Event("vite:preloadError", { cancelable: true });

  try {
    window.dispatchEvent(failure);

    expect(failure.defaultPrevented).toBe(false);
    expect(reload).not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();
  } finally {
    reload.mockRestore();
    Reflect.deleteProperty(navigator, "onLine");
    if (onLine !== undefined) {
      Object.defineProperty(Navigator.prototype, "onLine", onLine);
    }
    window.sessionStorage.clear();
  }
});

test("a chunk that fails offline loads once the browser is back online", async () => {
  let attempts = 0;
  const load = () => {
    attempts += 1;
    return attempts === 1
      ? Promise.reject(new TypeError("Failed to fetch"))
      : Promise.resolve("ok");
  };

  await withOnLine(false, async () => {
    const loading = importWhenOnline(load);
    await Promise.resolve();
    expect(attempts).toBe(1);
    window.dispatchEvent(new Event("online"));
    expect(await loading).toBe("ok");
    expect(attempts).toBe(2);
  });
});

test("a chunk that fails while online is a real failure, not a network blip", async () => {
  await withOnLine(true, async () => {
    await expect(
      importWhenOnline(() => Promise.reject(new TypeError("Failed to fetch")))
    ).rejects.toThrow("Failed to fetch");
  });
});

function buildsServed(serving: string, ...others: string[]): PageOfDashboardBuildV2 {
  const items = [serving, ...others].sort().map((entry) => ({ entry, serving: entry === serving }));
  return { items, limit: 50, offset: 0, total: items.length };
}

function serverAnswering(
  builds: { status: number; body: unknown } | "network failure",
  pageEntry = "/assets/index-new.js"
) {
  function respond(input: RequestInfo | URL): Promise<Response> {
    if (input === "/api/v2/dashboard-builds") {
      if (builds === "network failure") {
        return Promise.reject(new TypeError("Failed to fetch"));
      }
      return Promise.resolve(Response.json(builds.body, { status: builds.status }));
    }
    if (input === "/healthz") {
      return Promise.resolve(new Response("{}", { status: 200 }));
    }
    return Promise.resolve(
      new Response(`<script type="module" src="${pageEntry}"></script>`, { status: 200 })
    );
  }
  respond.preconnect = () => {};
  return respond;
}

async function settleCheck(): Promise<void> {
  await tick(50, 10);
}

test("shows a reloadable update notice when one build other than the tab's is live", async () => {
  const user = userEvent.setup();
  const currentScript = runningPage("/assets/index-current.js");
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: buildsServed("/assets/index-new.js"),
    })
  );
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);

    const notice = await screen.findByRole("status", { name: "A new version is available" });
    expect(notice).toHaveTextContent("A new version is available - Reload");
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(fetch).toHaveBeenCalledWith("/api/v2/dashboard-builds", {
      cache: "no-store",
      headers: backgroundReadOf("/assets/index-current.js"),
      signal: expect.any(AbortSignal),
    });

    await user.click(screen.getByRole("button", { name: "Reload" }));
    expect(reload).toHaveBeenCalledTimes(1);
  } finally {
    reload.mockRestore();
    fetch.mockRestore();
    currentScript.remove();
    view.unmount();
  }
});

test("an unknown event offers Reload without a build check or automatic reload", async () => {
  const user = userEvent.setup();
  const fetch = spyOn(globalThis, "fetch");
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(<DeploymentResilience />);
  try {
    act(() => requireEventReload());
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
    expect(fetch).not.toHaveBeenCalled();
    expect(reload).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Dismiss update notice" }));
    act(() => {
      requireEventReload();
      requireEventReload();
    });
    expect(screen.queryByRole("button", { name: "Reload" })).not.toBeInTheDocument();
    expect(reload).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    reload.mockRestore();
    fetch.mockRestore();
  }
});

test("a chunk failure's reload waits for the open document's save", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-reload");
  try {
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));

    expect(save.asked(), "the failure asked the document's save").toBe(1);
    expect(reload).not.toHaveBeenCalled();
    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a key press while a chunk failure's reload waits for the save spends the reload all the same", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-keypress");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked(), "the failure asked the document's save").toBe(1);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    expect(reload, "a key press stops no reload").not.toHaveBeenCalled();

    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    window.dispatchEvent(new Event("pagehide"));

    expect(storedChunkReloads()).toHaveLength(1);
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a second chunk failure while the reload waits for the save asks for no second reload", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-second-failure");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    window.__dispatchChunkFailed?.();
    expect(save.asked(), "the later failures asked no second save").toBe(1);

    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    window.dispatchEvent(new Event("pagehide"));

    expect(reload, "the page reloaded once").toHaveBeenCalledTimes(1);
    expect(storedChunkReloads(), "one reload of the tab's three is spent").toHaveLength(1);
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a link followed while the reload waits for the save is not replaced by the reload", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-navigating");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    window.dispatchEvent(new Event("beforeunload"));

    save.answer({ unsaved: [] });
    await frameAndTasks();
    expect(reload, "the reader's navigation stands").not.toHaveBeenCalled();
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads(), "no reload was taken, so none is spent").toBeNull();
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a page left before the reload's wait for the save settles spends none of the tab's budget", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-left-waiting");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads(), "no reload was taken, so none is spent").toBeNull();

    save.answer({ unsaved: [] });
    await frameAndTasks();
    expect(reload, "the reader's navigation stands").not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("the notice's Reload reloads only once the open document's save has settled", async () => {
  const user = userEvent.setup();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-notice-reload");
  const view = render(<DeploymentResilience />);
  try {
    act(() => requireEventReload());
    await user.click(screen.getByRole("button", { name: "Reload" }));

    expect(save.asked(), "the press asked the document's save").toBe(1);
    expect(reload).not.toHaveBeenCalled();
    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    save.close();
    reload.mockRestore();
  }
});

test("a notice that comes while a dialog of the design package is open is not hidden with the page", () => {
  const view = render(
    <>
      <DeploymentResilience />
      <main>The page</main>
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    </>
  );
  try {
    expect(screen.getByText("The page").closest('[aria-hidden="true"]')).not.toBeNull();
    act(() => requireEventReload());
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

interface DialogUnderNotice {
  readonly name: string;
  readonly dialog: ReactNode;
  readonly reads?: () => readonly { mockRestore(): void }[];
  readonly open?: (user: UserEvent) => Promise<void>;
}

const DECLINABLE = [issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] })];

const DIALOGS: readonly DialogUnderNotice[] = [
  {
    dialog: (
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    ),
    name: "Rename",
  },
  {
    dialog: (
      <MemoryRouter>
        <ShortcutHelp onClose={() => undefined} snapshot={[]} />
      </MemoryRouter>
    ),
    name: "Keyboard shortcuts",
  },
  {
    dialog: (
      <MemoryRouter>
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <KeymapProvider>
            <InboxDrawer onClose={() => undefined} open />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
    name: "Decline to answer",
    open: async (user) => {
      const card = await screen.findByTestId("ask-ask-a");
      act(() => within(card).getByRole("radio", { name: "Ship" }).focus());
      await user.keyboard("n");
      await screen.findByRole("dialog", { name: "Decline to answer" });
    },
    reads: () => [
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
      spyOn(api, "getInbox").mockResolvedValue(DECLINABLE),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
      mockAskReads(DECLINABLE),
      mockIssueReads(),
    ],
  },
];

for (const { dialog, name, open, reads } of DIALOGS) {
  test(`Dismiss pressed in the notice over the dialog ${name} gives the focus to that dialog`, async () => {
    const user = userEvent.setup();
    const spies = reads?.() ?? [];
    const view = render(
      <>
        <DeploymentResilience />
        {dialog}
      </>
    );
    try {
      await open?.(user);
      const opened = screen.getByRole("dialog", { name });
      await waitFor(() => expect(opened.contains(document.activeElement)).toBe(true));
      act(() => requireEventReload());
      const dismiss = screen.getByRole("button", { name: "Dismiss update notice" });
      act(() => dismiss.focus());
      expect(document.activeElement, "the setup did not reach Dismiss").toBe(dismiss);
      await user.keyboard("{Enter}");
      expect(screen.queryByRole("status", { name: "A new version is available" })).toBeNull();
      expect(document.activeElement).toBe(opened);
    } finally {
      view.unmount();
      for (const spy of spies) spy.mockRestore();
    }
  });
}

test("Dismiss pressed as Safari presses it, which leaves the focus on the page, gives the focus to the open dialog", async () => {
  const user = userEvent.setup();
  const view = render(
    <>
      <DeploymentResilience />
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    </>
  );
  try {
    const save = screen.getByRole("button", { name: "Save" });
    await waitFor(() => expect(save).toHaveFocus());
    act(() => requireEventReload());
    const dismiss = screen.getByRole("button", { name: "Dismiss update notice" });
    dismiss.addEventListener("mousedown", (event) => {
      event.preventDefault();
      save.blur();
    });
    await user.click(dismiss);
    expect(screen.queryByRole("status", { name: "A new version is available" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Rename" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the notice's Reload keeps a page whose save reports input not saved, and a second press reloads", async () => {
  const user = userEvent.setup();
  const artifactId = "artifact-notice-refused";
  const save = heldSession(artifactId);
  const view = render(
    <>
      <DeploymentResilience />
      <UnsavedInput artifactId={artifactId} />
    </>
  );
  let ended = false;
  const reload = spyOn(window.location, "reload").mockImplementation(() => {
    if (ended) return;
    ended = true;
    view.unmount();
    window.dispatchEvent(new Event("pagehide"));
  });
  try {
    act(() => requireEventReload());
    await user.click(screen.getByRole("button", { name: "Reload" }));
    await act(async () =>
      save.answer({ unsaved: [{ from: 1, text: "refused by the store", to: 1 }] })
    );

    const unsaved = await screen.findByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("refused by the store")).not.toBeNull();
    expect(within(unsaved).getByRole("button", { name: "Copy text" })).not.toBeNull();
    await waitFor(() =>
      expect(screen.getByRole("status", { name: "A new version is available" })).toHaveTextContent(
        "not saved"
      )
    );
    expect(reload).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "Reload" }));
    await act(async () =>
      save.answer({ unsaved: [{ from: 1, text: "refused by the store", to: 1 }] })
    );
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    if (!ended) view.unmount();
    window.dispatchEvent(new Event("pageshow"));
    save.close();
    reload.mockRestore();
  }
});

test("the notice's Reload holds while a closed connection's input shows as not saved", async () => {
  const user = userEvent.setup();
  const artifactId = "artifact-closed-refused";
  const save = heldSession(artifactId);
  save.close();
  await act(async () =>
    save.answer({ unsaved: [{ from: 1, text: "refused before the close", to: 1 }] })
  );
  const view = render(
    <>
      <DeploymentResilience />
      <UnsavedInput artifactId={artifactId} />
    </>
  );
  let ended = false;
  const reload = spyOn(window.location, "reload").mockImplementation(() => {
    if (ended) return;
    ended = true;
    view.unmount();
    window.dispatchEvent(new Event("pagehide"));
  });
  try {
    act(() => requireEventReload());
    await user.click(screen.getByRole("button", { name: "Reload" }));

    await waitFor(() =>
      expect(screen.getByRole("status", { name: "A new version is available" })).toHaveTextContent(
        "not saved"
      )
    );
    expect(reload.mock.calls.length, "the first press reloads nothing").toBe(0);
    const unsaved = screen.getByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("refused before the close")).not.toBeNull();

    await user.click(screen.getByRole("button", { name: "Reload" }));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    if (!ended) view.unmount();
    window.dispatchEvent(new Event("pageshow"));
    reload.mockRestore();
  }
});

test("a retired build's reload of a hidden page waits for the open document's save", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-retired-reload");
  window.sessionStorage.clear();
  const view = render(<DeploymentResilience />);
  try {
    setPageHidden(true);
    act(() => requireBuildReload());

    expect(save.asked()).toBe(1);
    expect(reload).not.toHaveBeenCalled();
    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    restorePageVisibility();
    view.unmount();
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

function onThePage(element: HTMLElement): () => void {
  document.body.append(element);
  return () => element.remove();
}

function typedField(tag: "input" | "textarea", value: string): HTMLElement {
  const field = document.createElement(tag);
  field.value = value;
  return field;
}

test("a retired build reloads a hidden page that holds nothing the reader would lose", async () => {
  const pages: [string, () => () => void][] = [
    ["a page with no field", () => () => undefined],
    ["a page whose only field is empty", () => onThePage(typedField("input", ""))],
  ];
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    const seen: { name: string; reloads: number; spent: number }[] = [];
    for (const [name, arrange] of pages) {
      window.sessionStorage.clear();
      reload.mockClear();
      const undo = arrange();
      const view = render(<DeploymentResilience />);
      try {
        setPageHidden(true);
        await act(async () => requireBuildReload());
        const spent = storedChunkReloads();
        seen.push({
          name,
          reloads: reload.mock.calls.length,
          spent: Array.isArray(spent) ? spent.length : 0,
        });
      } finally {
        restorePageVisibility();
        view.unmount();
        undo();
      }
    }
    expect(seen).toEqual(pages.map(([name]) => ({ name, reloads: 1, spent: 1 })));
  } finally {
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a retired build offers Reload on a visible page, or on a hidden one holding a write, a typed field, an open dialog, or no reload left", () => {
  const start = 1_800_000_000_000;
  const pages: [string, "visible" | "hidden", () => () => void][] = [
    ["a visible page", "visible", () => () => undefined],
    [
      "a hidden page holding an unconfirmed write",
      "hidden",
      () => {
        writeStorage().keepNothing({
          key: "write-out",
          presentation: "indicator",
          state: { status: "sending" },
        });
        return () => writeStorage().forget("write-out");
      },
    ],
    [
      "a hidden page whose field holds typed text",
      "hidden",
      () => onThePage(typedField("textarea", "A draft")),
    ],
    [
      "a hidden page with a dialog open",
      "hidden",
      () => {
        const dialog = document.createElement("div");
        dialog.setAttribute("role", "dialog");
        return onThePage(dialog);
      },
    ],
    [
      "a hidden page with its recovery reloads spent",
      "hidden",
      () => {
        window.sessionStorage.setItem(
          "dispatch.chunk-reloads",
          JSON.stringify([start, start, start])
        );
        return () => undefined;
      },
    ],
  ];
  const dateNow = spyOn(Date, "now").mockReturnValue(start + minute);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    const seen = pages.map(([name, visibility, arrange]) => {
      window.sessionStorage.clear();
      const undo = arrange();
      const view = render(<DeploymentResilience />);
      try {
        if (visibility === "hidden") setPageHidden(true);
        act(() => requireBuildReload());
        return {
          name,
          offered: screen.queryByRole("button", { name: "Reload" }) !== null,
          reloads: reload.mock.calls.length,
        };
      } finally {
        restorePageVisibility();
        view.unmount();
        undo();
      }
    });
    expect(seen).toEqual(pages.map(([name]) => ({ name, offered: true, reloads: 0 })));
  } finally {
    reload.mockRestore();
    dateNow.mockRestore();
    window.sessionStorage.clear();
  }
});

test.each(["N", "P", "S", "R"] as const)(
  "the hidden retired tab reloads only after a managed Delete is no longer active (%s)",
  async (phase) => {
    const id = "retired-tab-notes";
    const target = deletePath(id);
    const text = deleteTextPath(id);
    const comparison = Promise.withResolvers<Response>();
    const answer = Promise.withResolvers<Response>();
    let earlier = phase === "P";
    const http = observeDeleteFetch(({ method, path }) => {
      if (method === "GET" && path === text) {
        if (phase === "R") return Response.json({ document_delete: true, delete_count: 8 });
        return earlier || phase === "S" ? deleteMode() : comparison.promise;
      }
      if (method === "DELETE") return earlier ? earlierDeleteUncertain() : answer.promise;
    });
    const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
    window.sessionStorage.clear();
    const client = signedInClient();
    const writes = writesOf(client);
    writes.signedIn("alice");
    const view = render(<DeploymentResilience />);
    try {
      const press = confirmDelete(client, id, "Delete notes from the retired tab");
      if (phase === "P") {
        await act(async () => {
          await press.settled.catch(() => {});
        });
        expect(JSON.parse(press.raw() ?? "null")).toMatchObject({
          phase: "U",
          priorPossible: true,
          outcome: { kind: "unknown" },
        });
        earlier = false;
        act(() => {
          writes.retry(press.id);
        });
      }
      if (phase === "R") {
        await act(async () => {
          await press.settled.catch(() => {});
        });
      }
      const expected = [`GET ${text}`];
      if (phase === "P" || phase === "S") expected.push(`DELETE ${target}`);
      if (phase === "P") expected.push(`GET ${text}`);
      await waitFor(() =>
        expect(http.documentTraffic().map(({ method, path }) => `${method} ${path}`)).toEqual(
          expected
        )
      );
      const raw = press.raw();
      expect(JSON.parse(raw ?? "null")).toMatchObject({
        phase,
        turn: phase === "P" ? 2 : 1,
        attempts: phase === "S" ? 1 : 0,
        priorPossible: phase === "P",
      });
      if (phase === "R") {
        expect(JSON.parse(raw ?? "null")).toMatchObject({
          outcome: { kind: "changed", observed: { recoverable: true, deleteCount: 8 } },
        });
      }
      for (const attempt of http.deletes()) assertDeleteWire(attempt, press.key, id, 1);
      const traffic = http.documentTraffic();

      setPageHidden(true);
      expect(document.visibilityState).toBe("hidden");
      await act(async () => requireBuildReload());
      if (phase === "R") {
        await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
        expect(screen.queryByRole("button", { name: "Reload" })).not.toBeInTheDocument();
        expect(storedChunkReloads()).toHaveLength(1);
      } else {
        expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
        expect(reload).not.toHaveBeenCalled();
        expect(storedChunkReloads()).toBeNull();
      }
      expect(press.raw()).toBe(raw);
      expect(http.documentTraffic()).toEqual(traffic);
    } finally {
      restorePageVisibility();
      view.unmount();
      await act(async () => {
        writes.clear();
        comparison.resolve(deleteMode());
        answer.resolve(new Response(null, { status: 204 }));
      });
      http.restore();
      reload.mockRestore();
      window.sessionStorage.clear();
    }
  }
);

test("a retired build offers Reload on a hidden page with a dialog open in one of its hidden tabs", async () => {
  const page = (shown: boolean) => (
    <KeymapProvider>
      <DeploymentResilience />
      <KeptPanel shown={shown}>
        <AppDialog label="Name this version" onClose={() => undefined}>
          <input aria-label="What changed?" />
        </AppDialog>
      </KeptPanel>
    </KeymapProvider>
  );
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(page(true));
  try {
    view.rerender(page(false));
    await act(frameAndTasks);
    expect(screen.queryByRole("dialog")).toBeNull();
    setPageHidden(true);
    act(() => requireBuildReload());
    expect(reload).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
  } finally {
    restorePageVisibility();
    view.unmount();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a retired build offers Reload on a page whose reader dismissed the notice", async () => {
  const user = userEvent.setup();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(<DeploymentResilience />);
  try {
    act(() => requireEventReload());
    await user.click(screen.getByRole("button", { name: "Dismiss update notice" }));
    expect(screen.queryByRole("button", { name: "Reload" })).not.toBeInTheDocument();
    act(() => requireBuildReload());
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
    expect(reload).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    reload.mockRestore();
  }
});

test("a hidden retired page whose storage refuses the write offers Reload and reloads nothing", () => {
  const real = window.sessionStorage;
  real.clear();
  const refusing: Storage = {
    clear: () => real.clear(),
    getItem: (name) => real.getItem(name),
    key: (index) => real.key(index),
    get length() {
      return real.length;
    },
    removeItem: (name) => real.removeItem(name),
    setItem: () => {
      throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
    },
  };
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: refusing });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(<DeploymentResilience />);
  try {
    expect(spendChunkReload(Date.now())).toBe(false);
    setPageHidden(true);
    act(() => requireBuildReload());
    expect(reload).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
  } finally {
    restorePageVisibility();
    view.unmount();
    reload.mockRestore();
    if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", own);
    real.clear();
  }
});

test("a chunk failure in a tab whose storage refuses the write reloads nothing, however often it fails", () => {
  const real = window.sessionStorage;
  real.clear();
  const refusing: Storage = {
    clear: () => real.clear(),
    getItem: (name) => real.getItem(name),
    key: (index) => real.key(index),
    get length() {
      return real.length;
    },
    removeItem: (name) => real.removeItem(name),
    setItem: () => {
      throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
    },
  };
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: refusing });
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    for (let failure = 0; failure < 5; failure += 1) {
      window.__dispatchChunkFailed?.();
      window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
      window.dispatchEvent(new Event("pagehide"));
      window.dispatchEvent(new Event("pageshow"));
    }
    expect(reload).not.toHaveBeenCalled();
  } finally {
    reload.mockRestore();
    if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", own);
    real.clear();
  }
});

test("an unknown event on a hidden page offers Reload and reloads nothing", () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(<DeploymentResilience />);
  try {
    setPageHidden(true);
    act(() => requireEventReload());
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
    expect(reload).not.toHaveBeenCalled();
  } finally {
    restorePageVisibility();
    view.unmount();
    reload.mockRestore();
  }
});

const KEPT_LOGIN = "alice";

const KEPT_AT = 1_800_000_000_000;

const KEPT_WRITE_KEY = "kept-write-1";

function keptWrite(state: KeptState): KeptWrite {
  return {
    carried: "PATCH",
    detail: null,
    issue: "CORE-1",
    key: KEPT_WRITE_KEY,
    keyed: true,
    kind: "write",
    label: "CORE-1 set to done",
    login: KEPT_LOGIN,
    made: "made",
    presentation: "indicator",
    pressedAt: KEPT_AT,
    request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" },
    sent: true,
    state,
    target: null,
  };
}

const REFUSED: KeptState = {
  refusal: {
    code: "INPUT_REFUSED",
    kind: "api",
    message: "Dispatch refused the change",
    status: 400,
  },
  status: "refused",
};
const SENDING: KeptState = { status: "sending" };

const KEPT_OWNER = { issueKey: "CORE-1", kind: "issue" } as const;

const STANDING_KEY: MutationKey = ["inbox-thread", "thread-1"];
const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];

const KEPT_SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

const KEPT_DRAFTS: Readonly<
  Record<StoreName, { readonly key: string; readonly keep: (client: QueryClient) => void }>
> = {
  answer: { key: "ask-1", keep: () => setAnswerDraft("ask-1", "An answer the reader typed") },
  away: {
    key: composerNameOf(DOCKED_KEY),
    keep: (client) =>
      unsentDraftsOf(client).keepAway(composerNameOf(DOCKED_KEY), {
        draft: { body: "A comment the reader typed", replacement: "" },
        owner: KEPT_OWNER,
        replyTo: null,
      }),
  },
  live: {
    key: KEPT_SESSION,
    keep: (client) => {
      liveViewsSignedIn(client, KEPT_LOGIN);
      const views = liveViewsOf(client);
      views.keepOpen(KEPT_SESSION);
      views.setDraft(KEPT_SESSION, "A message to a session the reader typed");
    },
  },
  reply: {
    key: "ask-1",
    keep: () => setReplyDraft("ask-1", { text: "A reply the reader typed", writtenSettled: true }),
  },
  unsent: {
    key: composerNameOf(STANDING_KEY),
    keep: (client) =>
      unsentDraftsOf(client).write(composerNameOf(STANDING_KEY), {
        body: "A thread reply the reader typed",
        replacement: "",
      }),
  },
};

interface KeptRow {
  readonly page: string;
  readonly hidden: boolean;
  readonly write: KeptState | undefined;
  readonly typed: boolean;
  readonly drafts: boolean;
  readonly spent: boolean;
  readonly reloads: boolean;
}

const KEPT_ROWS: readonly KeptRow[] = [
  {
    drafts: false,
    hidden: false,
    page: "a visible page holding a refused kept write",
    reloads: false,
    spent: false,
    typed: false,
    write: REFUSED,
  },
  {
    drafts: false,
    hidden: false,
    page: "a visible page holding a kept write still sending",
    reloads: false,
    spent: false,
    typed: false,
    write: SENDING,
  },
  {
    drafts: false,
    hidden: true,
    page: "a hidden page holding a refused kept write",
    reloads: true,
    spent: false,
    typed: false,
    write: REFUSED,
  },
  {
    drafts: false,
    hidden: true,
    page: "a hidden page holding a kept write still sending",
    reloads: false,
    spent: false,
    typed: false,
    write: SENDING,
  },
  {
    drafts: false,
    hidden: true,
    page: "a hidden page holding a refused kept write and text typed in a composer",
    reloads: false,
    spent: false,
    typed: true,
    write: REFUSED,
  },
  {
    drafts: false,
    hidden: true,
    page: "a hidden page holding a refused kept write, its recovery reloads spent",
    reloads: false,
    spent: true,
    typed: false,
    write: REFUSED,
  },
  {
    drafts: true,
    hidden: true,
    page: "a hidden page holding no write and one kept draft in each draft store",
    reloads: true,
    spent: false,
    typed: false,
    write: undefined,
  },
];

function keptEntries(): Record<string, string> {
  const storage = window.sessionStorage;
  return Object.fromEntries(
    [...entryNames(storage, "dispatch.write:"), ...entryNames(storage, "dispatch.draft:")].map(
      (name) => [name, storage.getItem(name) ?? ""]
    )
  );
}

function keptEntryNames(row: KeptRow): string[] {
  return [
    ...(row.write === undefined ? [] : [`dispatch.write:${KEPT_WRITE_KEY}`]),
    ...(row.typed ? [`dispatch.draft:unsent:${KEPT_DRAFTS.unsent.key}`] : []),
    ...(row.drafts
      ? STORE_NAMES.map((name) => `dispatch.draft:${name}:${KEPT_DRAFTS[name].key}`)
      : []),
  ].sort();
}

for (const row of KEPT_ROWS) {
  test(`${row.page}: a retired build ${row.reloads ? "reloads it once" : "offers Reload"}, and every kept entry stays as it was`, async () => {
    window.sessionStorage.clear();
    const dateNow = spyOn(Date, "now").mockReturnValue(KEPT_AT + minute);
    const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    draftStoresSignedIn(queryClient, KEPT_LOGIN);
    if (row.write !== undefined) writeStorage().keep(keptWrite(row.write));
    if (row.drafts) {
      for (const name of STORE_NAMES) KEPT_DRAFTS[name].keep(queryClient);
    }
    if (row.spent) {
      window.sessionStorage.setItem(
        "dispatch.chunk-reloads",
        JSON.stringify([KEPT_AT, KEPT_AT, KEPT_AT])
      );
    }
    const view = render(
      <MemoryRouter initialEntries={["/"]}>
        <QueryClientProvider client={queryClient}>
          {row.typed ? (
            <MentionComposer
              box="inbox-thread-reply"
              inline
              kind="comment"
              mutationKey={STANDING_KEY}
              onClose={() => undefined}
              onSent={() => undefined}
              owner={KEPT_OWNER}
              replyTo={{
                actor: { id: "bob", kind: "user" },
                excerpt: "",
                id: "comment-1",
                parentKind: "comment",
              }}
              standing
            />
          ) : null}
          <DeploymentResilience />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      if (row.typed) {
        const user = userEvent.setup();
        await user.click(screen.getByLabelText("Reply"));
        await user.paste("A thread reply the reader typed");
      }
      const before = keptEntries();
      if (row.hidden) setPageHidden(true);
      await act(async () => requireBuildReload());
      const reloads = reload.mock.calls.length;
      if (reloads > 0) {
        act(() => {
          window.dispatchEvent(new Event("pagehide"));
        });
      }
      const spent = storedChunkReloads();
      expect({
        entries: keptEntries(),
        kept: Object.keys(before).sort(),
        offered: screen.queryByRole("button", { name: "Reload" }) !== null,
        reloads,
        spent: Array.isArray(spent) ? spent.length : 0,
      }).toEqual({
        entries: before,
        kept: keptEntryNames(row),
        offered: !row.reloads,
        reloads: row.reloads ? 1 : 0,
        spent: row.spent ? 3 : row.reloads ? 1 : 0,
      });
    } finally {
      restorePageVisibility();
      view.unmount();
      queryClient.clear();
      reload.mockRestore();
      dateNow.mockRestore();
      window.sessionStorage.clear();
    }
  });
}

const noNotice: [string, { status: number; body: unknown } | "network failure"][] = [
  [
    "two builds are live, one newer, while / names the newer one",
    {
      status: 200,
      body: buildsServed("/assets/index-new.js", "/assets/index-current.js"),
    },
  ],
  [
    "two builds are live, the other one first in the list",
    {
      status: 200,
      body: buildsServed("/assets/index-another.js", "/assets/index-current.js"),
    },
  ],
  [
    "the answer has the form of /api/v1",
    { status: 200, body: { live: ["/assets/index-new.js"], serving: "/assets/index-new.js" } },
  ],
  [
    "no build is live",
    {
      status: 200,
      body: { items: [], limit: 50, offset: 0, total: 0 } satisfies PageOfDashboardBuildV2,
    },
  ],
  [
    "the one live build has no name",
    { status: 200, body: { items: [{ entry: null }], limit: 50, offset: 0, total: 1 } },
  ],
  [
    "the one live build is the tab's own",
    {
      status: 200,
      body: buildsServed("/assets/index-current.js"),
    },
  ],
  [
    "a process older than the route answers 404",
    { status: 404, body: { code: "NOT_FOUND", error: "no route" } },
  ],
  ["the caller is signed out (401)", { status: 401, body: { error: "unauthorized" } }],
  ["the server fails (500)", { status: 500, body: { error: "internal" } }],
  ["the request fails on the network", "network failure"],
];

for (const [when, builds] of noNotice) {
  test(`shows no update notice when ${when}, from one request`, async () => {
    jest.useFakeTimers();
    const currentScript = runningPage("/assets/index-current.js");
    const fetch = spyOn(globalThis, "fetch").mockImplementation(serverAnswering(builds));
    const view = render(<DeploymentResilience />);

    try {
      // The tab regaining focus is a window event: user-event has no form for it.
      fireEvent.focus(window);
      await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
      await settleCheck();

      expect(
        screen.queryByRole("status", { name: "A new version is available" })
      ).not.toBeInTheDocument();
      expect(fetch).toHaveBeenCalledTimes(1);
      expect(fetch).toHaveBeenCalledWith("/api/v2/dashboard-builds", {
        cache: "no-store",
        headers: backgroundReadOf("/assets/index-current.js"),
        signal: expect.any(AbortSignal),
      });
    } finally {
      realClock();
      fetch.mockRestore();
      currentScript.remove();
      view.unmount();
    }
  });
}

test("shows no update notice on a page that names no entry chunk, as Vite's dev server's does", async () => {
  jest.useFakeTimers();
  const globals = globalThis as { __DISPATCH_BUILD__?: string };
  globals.__DISPATCH_BUILD__ = "dev-build";
  const devScript = runningPage("/src/main.tsx");
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: buildsServed("/assets/index-new.js"),
    })
  );
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    await settleCheck();

    expect(
      screen.queryByRole("status", { name: "A new version is available" })
    ).not.toBeInTheDocument();
    expect(fetch).toHaveBeenCalledWith("/api/v2/dashboard-builds", {
      cache: "no-store",
      headers: backgroundReadOf("dev-build"),
      signal: expect.any(AbortSignal),
    });
  } finally {
    realClock();
    fetch.mockRestore();
    devScript.remove();
    view.unmount();
    Reflect.deleteProperty(globals, "__DISPATCH_BUILD__");
  }
});

test("the check of a page with no build names its browser, its tab and its purpose, no build and no capability", async () => {
  jest.useFakeTimers();
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: buildsServed("/assets/index-new.js"),
    })
  );
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    await settleCheck();

    expect(fetch).toHaveBeenCalledWith("/api/v2/dashboard-builds", {
      cache: "no-store",
      headers: backgroundReadOf(),
      signal: expect.any(AbortSignal),
    });
  } finally {
    realClock();
    fetch.mockRestore();
    view.unmount();
  }
});

test("waits one minute before checking for another deployment on focus", async () => {
  const currentScript = runningPage("/assets/index-current.js");
  let now = 100_000;
  const dateNow = spyOn(Date, "now").mockImplementation(() => now);
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering(
      {
        status: 200,
        body: buildsServed("/assets/index-current.js"),
      },
      "/assets/index-current.js"
    )
  );
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));

    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    expect(fetch).toHaveBeenCalledTimes(1);

    now += 60_000;
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
  } finally {
    fetch.mockRestore();
    dateNow.mockRestore();
    currentScript.remove();
    view.unmount();
  }
});

const endedRoute = { code: "API_V1_ENDED", error: "Dispatch was updated." };

function pageRefusedWith(
  refusal: { status: number; body: unknown },
  live: readonly (readonly string[] | Promise<string[]> | "fails" | 503)[]
) {
  let checks = 0;
  const respond = (input: RequestInfo | URL): Promise<Response> => {
    if (input !== "/api/v2/dashboard-builds") {
      return Promise.resolve(Response.json(refusal.body, { status: refusal.status }));
    }
    const answered = live[Math.min(checks, live.length - 1)];
    checks += 1;
    if (answered === "fails") return Promise.reject(new TypeError("Failed to fetch"));
    if (answered === 503) return Promise.resolve(new Response(null, { status: 503 }));
    return Promise.resolve(answered).then(([serving, ...others]) =>
      Response.json(
        serving === undefined
          ? ({ items: [], limit: 50, offset: 0, total: 0 } satisfies PageOfDashboardBuildV2)
          : buildsServed(serving, ...others)
      )
    );
  };
  respond.preconnect = () => {};
  const page = runningPage("/assets/index-current.js");
  const fetch = spyOn(globalThis, "fetch").mockImplementation(respond);
  const view = render(<DeploymentResilience />);
  return {
    checks: () => checks,
    close: () => {
      view.unmount();
      fetch.mockRestore();
      page.remove();
    },
  };
}

async function refusedWrite(): Promise<void> {
  await act(async () => {
    await expect(api.handAskTo("ask-1", "bob", { key: "write-1" })).rejects.toBeInstanceOf(
      ApiError
    );
  });
}

test.each(["API_V1_ENDED", "API_ROUTE_ENDED"])(
  "a write refused %s brings the update notice with no focus of the tab",
  async (code) => {
    const page = pageRefusedWith({ status: 410, body: { ...endedRoute, code } }, [
      ["/assets/index-new.js"],
    ]);
    try {
      await refusedWrite();
      expect(
        await screen.findByRole("status", { name: "A new version is available" })
      ).toBeVisible();
    } finally {
      page.close();
    }
  }
);

test("ten refusals of ended routes in a row check for a new version once", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [["/assets/index-current.js"]]);
  try {
    for (let refused = 0; refused < 10; refused += 1) await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(1);
  } finally {
    realClock();
    page.close();
  }
});

test("a 410 of another code does not check for a new version", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: { code: "ARTIFACT_DELETED", error: "gone" } }, [
    ["/assets/index-new.js"],
  ]);
  try {
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(0);
  } finally {
    realClock();
    page.close();
  }
});

const rolling = ["/assets/index-current.js", "/assets/index-new.js"];

test("a page refused during an update checks again each minute, and the notice comes when one build is left", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [
    rolling,
    rolling,
    ["/assets/index-new.js"],
  ]);
  const notice = () => screen.queryByRole("status", { name: "A new version is available" });
  try {
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(1);
    await jump(minute);
    expect(page.checks()).toBe(2);
    expect(notice()).not.toBeInTheDocument();
    await jump(minute);
    expect(page.checks()).toBe(3);
    expect(notice()).toBeVisible();
    await jump(minute);
    expect(page.checks()).toBe(3);
  } finally {
    realClock();
    page.close();
  }
});

test("a check that tells nothing after a refusal is made again each minute, until one tells", async () => {
  jest.useFakeTimers();
  const answers = [rolling, 503, "fails", [], ["/assets/index-new.js"]] as const;
  const page = pageRefusedWith({ status: 410, body: endedRoute }, answers);
  const notice = () => screen.queryByRole("status", { name: "A new version is available" });
  try {
    await refusedWrite();
    await settleCheck();
    for (let made = 1; made < answers.length; made += 1) {
      expect(page.checks()).toBe(made);
      expect(notice()).not.toBeInTheDocument();
      await jump(minute);
    }
    expect(page.checks()).toBe(answers.length);
    expect(notice()).toBeVisible();
  } finally {
    realClock();
    page.close();
  }
});

test("once the notice came, a refusal starts no check, nor after Dismiss", async () => {
  jest.useFakeTimers();
  const user = userEvent.setup({ delay: null });
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [["/assets/index-new.js"]]);
  try {
    await refusedWrite();
    await settleCheck();
    const dismiss = screen.getByRole("button", { name: "Dismiss update notice" });
    await jump(minute);
    await refusedWrite();
    await jump(minute);
    expect(page.checks()).toBe(1);
    await user.click(dismiss);
    await refusedWrite();
    await jump(minute);
    expect(page.checks()).toBe(1);
  } finally {
    realClock();
    page.close();
  }
});

test("a computer's clock that is set back holds up no check, and starts no row of them", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [["/assets/index-current.js"]]);
  try {
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(1);
    jest.setSystemTime(Date.now() - 30 * 24 * 60 * minute);
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(2);
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(2);
  } finally {
    realClock();
    page.close();
  }
});

test("a page refused during an update that does not end stops checking", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [rolling]);
  try {
    await refusedWrite();
    for (let waited = 0; waited < 30; waited += 1) await jump(minute);
    expect(page.checks()).toBe(11);
  } finally {
    realClock();
    page.close();
  }
});

test("a refusal within a minute of a check waits for the minute", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [
    ["/assets/index-current.js"],
    ["/assets/index-new.js"],
  ]);
  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await settleCheck();
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(1);
    await jump(minute);
    expect(page.checks()).toBe(2);
    expect(screen.getByRole("status", { name: "A new version is available" })).toBeVisible();
  } finally {
    realClock();
    page.close();
  }
});

test("the late answer of a check made before the refusal does not end the checks that the refusal started", async () => {
  jest.useFakeTimers();
  const early = Promise.withResolvers<string[]>();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [
    early.promise,
    rolling,
    ["/assets/index-new.js"],
  ]);
  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await refusedWrite();
    early.resolve(["/assets/index-current.js"]);
    await settleCheck();
    expect(page.checks()).toBe(1);
    await jump(minute);
    expect(page.checks()).toBe(2);
    await jump(minute);
    expect(page.checks()).toBe(3);
    expect(screen.getByRole("status", { name: "A new version is available" })).toBeVisible();
  } finally {
    realClock();
    page.close();
  }
});

test("a check at a focus takes the place of the one that is due", async () => {
  jest.useFakeTimers();
  const page = pageRefusedWith({ status: 410, body: endedRoute }, [
    rolling,
    ["/assets/index-current.js"],
  ]);
  try {
    await refusedWrite();
    await settleCheck();
    expect(page.checks()).toBe(1);
    jest.setSystemTime(Date.now() + minute);
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await settleCheck();
    expect(page.checks()).toBe(2);
    for (let waited = 0; waited < 5; waited += 1) await jump(minute);
    expect(page.checks()).toBe(2);
  } finally {
    realClock();
    page.close();
  }
});

test("a deployment check Dispatch does not answer is given up at the read deadline", async () => {
  jest.useFakeTimers();
  const currentScript = runningPage("/assets/index-current.js");
  let now = 100_000;
  const dateNow = spyOn(Date, "now").mockImplementation(() => now);
  const deadlines: { controller: AbortController; ms: number }[] = [];
  const timeout = spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
    const controller = new AbortController();
    deadlines.push({ controller, ms });
    return controller.signal;
  });
  const signals: (AbortSignal | null | undefined)[] = [];
  let buildsBody: ReadableStreamDefaultController<Uint8Array> | undefined;
  function stalled(_input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    signals.push(init?.signal);
    const signal = init?.signal;
    if (signals.length > 1) {
      return Promise.resolve(
        new Response(
          new ReadableStream<Uint8Array>({
            start(body) {
              buildsBody = body;
              body.enqueue(
                new TextEncoder().encode('{"total":1,"items":[{"serving":true,"entry":"/')
              );
              signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
            },
          }),
          { status: 200 }
        )
      );
    }
    const { promise, reject } = Promise.withResolvers<Response>();
    signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
    return promise;
  }
  stalled.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(stalled);
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    expect(deadlines.map(({ ms }) => ms)).toEqual([REQUEST_DEADLINE_MS]);
    expect(signals[0]).toBe(deadlines[0]?.controller.signal);
    deadlines[0]?.controller.abort(new DOMException("timed out", "TimeoutError"));
    await settleCheck();
    expect(fetch).toHaveBeenCalledTimes(1);

    now += 60_000;
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    expect(deadlines.map(({ ms }) => ms)).toEqual([REQUEST_DEADLINE_MS, REQUEST_DEADLINE_MS]);
    expect(signals[1]).toBe(deadlines[1]?.controller.signal);
    deadlines[1]?.controller.abort(new DOMException("timed out", "TimeoutError"));
    await settleCheck();
    try {
      buildsBody?.enqueue(new TextEncoder().encode('assets/index-new.js"}]}'));
      buildsBody?.close();
    } catch {}
    await settleCheck();
    expect(
      screen.queryByRole("status", { name: "A new version is available" })
    ).not.toBeInTheDocument();
  } finally {
    realClock();
    fetch.mockRestore();
    timeout.mockRestore();
    dateNow.mockRestore();
    currentScript.remove();
    view.unmount();
  }
});

test("a reload taken after a navigation began and a key was pressed during the wait is spent", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-navigation-stopped");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));

    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    window.dispatchEvent(new Event("pagehide"));

    expect(storedChunkReloads(), "the reload taken is spent").toHaveLength(1);
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

test("a reload given up for a navigation that did not happen is asked again once the page is still the reader's", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-navigation-dropped");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    window.dispatchEvent(new Event("beforeunload"));
    save.answer({ unsaved: [] });
    await frameAndTasks();
    expect(reload, "the reader's navigation stands").not.toHaveBeenCalled();

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    window.dispatchEvent(new Event("pagehide"));

    expect(storedChunkReloads(), "the reload it took is spent").toHaveLength(1);
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});
