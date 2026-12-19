import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { type MutationKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the window focus events below have no user-event form - the deployment check runs on the tab regaining focus, not on any element.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { heldSession } from "../../__tests__/held-session";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { runningPage } from "../../__tests__/running-page";
import { api, REQUEST_DEADLINE_MS } from "../../api/client";
import { requireBuildReload, requireEventReload } from "../../api/event-compatibility";
import { liveViewsOf, liveViewsSignedIn } from "../agent-view/live-views";
import { composerNameOf } from "../conversation/composer-names";
import { MentionComposer } from "../conversation/MentionComposer";
import { draftStoresSignedIn, unsentDraftsOf } from "../conversation/unsent-drafts";
import { UnsavedInput } from "../doc/UnsavedInput";
import { setAnswerDraft } from "../inbox/answer-drafts";
import { STORE_NAMES, type StoreName } from "../inbox/draft-store";
import { setReplyDraft } from "../inbox/reply-drafts";
import { CreateIssueDialog } from "../issue/CreateIssueDialog";
import * as markdownEngine from "../refs/markdown-engine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { entryNames } from "../writes/tab-storage";
import { type KeptState, type KeptWrite, writeStorage } from "../writes/write-storage";
import {
  DeploymentResilience,
  importWhenOnline,
  installChunkFailureRecovery,
  spendChunkReload,
} from "./DeploymentResilience";
import { KeymapProvider } from "./KeymapProvider";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

/** A stand-in for the Navigation API's `navigate` event: whether it stays in this document, the
 *  file name a link with `download` asks for, empty when the attribute names none (null for every
 *  other navigation), and where it goes. */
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

const recoveryUninstalls = new Set<() => void>();

function installChunkFailureRecoveryForTest(): void {
  recoveryUninstalls.add(installChunkFailureRecovery());
}

afterEach(() => {
  for (const uninstall of recoveryUninstalls) uninstall();
  recoveryUninstalls.clear();
});

/** The tab's recorded recovery reloads, under the key `web/index.html`'s inline script shares. */
function storedChunkReloads(): unknown {
  const value = window.sessionStorage.getItem("dispatch.chunk-reloads");
  return value === null ? null : JSON.parse(value);
}

const minute = 60_000;

test("warms the headless Markdown renderer once after the first paint", async () => {
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined);
  const view = render(<DeploymentResilience />);

  try {
    await waitFor(() => expect(warm).toHaveBeenCalledTimes(1));
  } finally {
    warm.mockRestore();
    view.unmount();
  }
});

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
    // The page goes (`pagehide`), which spends the reload the failure asked for.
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

    // Five minutes after the first reload it has left the window, and only the other two count.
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
    // The one time the list holds counts; the entries that are not times are dropped.
    { reloads: true, value: `[null, "x", ${now}]`, after: [now, now] },
  ]);
});

test("the once-only key of earlier builds is neither read nor written", () => {
  window.sessionStorage.clear();
  // A page of an earlier build in this tab already spent its one reload.
  window.sessionStorage.setItem("dispatch.reloaded-for-chunk", "true");
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);

  try {
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    window.dispatchEvent(new Event("pagehide"));

    expect(reload).toHaveBeenCalledTimes(1);
    expect(window.sessionStorage.getItem("dispatch.reloaded-for-chunk")).toBe("true");
    // Nor written: a reload with the old key absent leaves it absent.
    window.sessionStorage.removeItem("dispatch.reloaded-for-chunk");
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    window.dispatchEvent(new Event("pagehide"));
    expect(reload).toHaveBeenCalledTimes(2);
    expect(window.sessionStorage.getItem("dispatch.reloaded-for-chunk")).toBeNull();
  } finally {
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

    // A page the back/forward cache restores is shown again, and its own failures reload it.
    window.dispatchEvent(new Event("pageshow"));
    window.dispatchEvent(afterReturning);

    expect(afterReturning.defaultPrevented).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
    // The page goes, and spends the reload the failure asked for.
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toHaveLength(1);
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

// W20. A reload asked for is not a reload taken: an unconfirmed keyed send raises a leave prompt,
// and a reader who answers "stay" keeps the page they are on. A recovery reload is spent from the
// tab's budget as the page actually goes (`pagehide`), so the budget is as it was and the next
// failed chunk can still reload; the reader's press says the page is plainly still theirs.
test("a reload the reader cancels at the leave prompt spends nothing of the tab's budget", () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);

  try {
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(storedChunkReloads()).toBeNull();
    // A second failure before the page goes asks for no second reload.
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);

    // The reload raises the prompt (`beforeunload`), and it is answered "stay": no `pagehide`,
    // and the reader goes on using the page.
    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads()).toBeNull();

    // So the next failure still has the whole budget to spend, and spends one reload when the
    // page does go.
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
  // iOS Safari fires no `beforeunload`; the Navigation API's `navigate` event is all it says.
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

    // A route change inside the app stays in this document, so the page's failures reload it.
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
  // A link with `download` fires `navigate` to another document and the page stays where it is.
  // Dispatch's Download version links carry an empty `download`, which Chromium reports as an
  // empty `downloadRequest`: a download all the same.
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);

  try {
    installChunkFailureRecoveryForTest();
    navigation.dispatchEvent(navigateEvent(false, ""));
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(1);
    // The page goes, and spends the reload the failure asked for.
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
  const url = "http://localhost/api/v1/artifacts/spec/versions/1";

  try {
    installChunkFailureRecoveryForTest();
    navigation.dispatchEvent(navigateEvent(false, "", url));
    // This is no longer Firefox's second event from the download click: the page stayed in use.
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
  // Firefox follows the download's `navigate` with another for the same click: to the same URL,
  // with no `downloadRequest`.
  const navigation = new EventTarget();
  Object.defineProperty(window, "navigation", { configurable: true, value: navigation });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const file = "http://localhost/api/v1/artifacts/spec/versions/1";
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
      // Only the one navigation after the download is skipped: the next to that URL leaves.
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
  // The navigation never happens - cancelled at a leave prompt, stopped, or answered with a
  // download - so no pageshow and no unload follow it, and the reader goes on using the page.
  const press = (type: string) => () =>
    document.body.dispatchEvent(new Event(type, { bubbles: true }));
  const stillInUse = [
    ["a pointer press", press("pointerdown")],
    ["a key press", press("keydown")],
    ["the tab shown again", () => document.dispatchEvent(new Event("visibilitychange"))],
  ] as const;

  try {
    // A tab hidden while its navigation is under way is still being left.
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

/** Answers GET /api/v1/dashboard/builds with `builds` (a status and a body, or a network failure),
 *  `/healthz` with 200, and `/` with a page naming `pageEntry`, so a check that still read `/`
 *  would see another build there. */
function serverAnswering(
  builds: { status: number; body: unknown } | "network failure",
  pageEntry = "/assets/index-new.js"
) {
  function respond(input: RequestInfo | URL): Promise<Response> {
    if (input === "/api/v1/dashboard/builds") {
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

/** Lets the check a focus started run to its end: its request, its body and its state update.
 *  Each round is a task of the fake clock the test installed. */
async function settleCheck(): Promise<void> {
  await tick(50, 10);
}

test("shows a reloadable update notice when one build other than the tab's is live", async () => {
  const user = userEvent.setup();
  const currentScript = runningPage("/assets/index-current.js");
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: { serving: "/assets/index-new.js", live: ["/assets/index-new.js"] },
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
    expect(fetch).toHaveBeenCalledWith("/api/v1/dashboard/builds", {
      cache: "no-store",
      headers: { "Dispatch-Web-Build": "/assets/index-current.js" },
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

// A chunk that failed to download reloads the page from the tab's budget, and that reload waits
// for the open document's save too.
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

// A reload the recovery takes counts against the tab's budget, whatever the reader does while it
// waits for the save. A key press during that wait says the page is still theirs, and it stops no
// reload: the page's assets failed, so it reloads once the save is done. Only a reload the reader
// turned down at a leave prompt - after `beforeunload`, which is what raises the prompt - leaves
// the budget as it was.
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

// One wait, one reload: a second chunk failure while the first reload waits for the save asks for
// no second reload, so the page reloads once and spends one of the tab's three.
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

/** Every promise step a reload behind an answered save takes, so a page that would reload has. */
async function settleTurns(): Promise<void> {
  for (let turn = 0; turn < 30; turn += 1) await Promise.resolve();
}

// A reader who follows a link while the reload waits for the save is leaving the page, and the
// reload must not replace their navigation: nothing reloads, and the tab's budget is as it was, so
// the page they come back to can still recover from the same failure.
test("a link followed while the reload waits for the save is not replaced by the reload", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-navigating");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    // The reader follows a link: the browser asks the page to go.
    window.dispatchEvent(new Event("beforeunload"));

    save.answer({ unsaved: [] });
    await settleTurns();
    expect(reload, "the reader's navigation stands").not.toHaveBeenCalled();
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads(), "no reload was taken, so none is spent").toBeNull();
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

// The same reader's page can go before the save settles: a navigation that commits faster than a
// slow store answers. Its `pagehide` is the reader's navigation, not the reload, which was never
// taken, so the tab's budget is as it was then too, and the save settling after it reloads nothing.
test("a page left before the reload's wait for the save settles spends none of the tab's budget", async () => {
  window.sessionStorage.clear();
  installChunkFailureRecoveryForTest();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-chunk-left-waiting");
  try {
    window.__dispatchChunkFailed?.();
    expect(save.asked()).toBe(1);
    // The reader follows a link, and the page goes while the store has not answered yet.
    window.dispatchEvent(new Event("beforeunload"));
    window.dispatchEvent(new Event("pagehide"));
    expect(storedChunkReloads(), "no reload was taken, so none is spent").toBeNull();

    save.answer({ unsaved: [] });
    await settleTurns();
    expect(reload, "the reader's navigation stands").not.toHaveBeenCalled();
    expect(storedChunkReloads()).toBeNull();
  } finally {
    save.close();
    reload.mockRestore();
    window.sessionStorage.clear();
  }
});

// The notice's Reload waits until the open document's input is a saved row, or the store refused
// it, and reloads only then: a reload taken at once would drop a keystroke the editor had not read
// and a write IndexedDB had not committed.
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

// A press whose save reports input the store refused does not reload: a reload ends the page, and
// with it the only place that input shows. The input stays shown with Copy text, the notice says it
// is not saved, and a second press reloads. The reload here ends the page as a browser's does: what
// the page drew goes, and its `pagehide` runs.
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
    expect(screen.getByRole("status", { name: "A new version is available" })).toHaveTextContent(
      "not saved"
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

// Input a closed connection left - a 4409 or 4410 close, or the switch to the deleted page, while
// the store refused its write - shows as not saved, and no open session holds it. The notice's
// Reload holds for it as for an open one's: the first press reloads nothing, and a second reloads.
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

// A retired build's own reload of a hidden page waits for the same save.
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

/** Appends `element` to the page as the reader left it, and returns what takes it away again. */
function onThePage(element: HTMLElement): () => void {
  document.body.append(element);
  return () => element.remove();
}

/** A field of `tag` holding `value`, as a reader typed it. */
function typedField(tag: "input" | "textarea", value: string): HTMLElement {
  const field = document.createElement(tag);
  field.value = value;
  return field;
}

// Dispatch closes the live socket of a retired build (`LIVE_SOCKET_BUILD_RETIRED_CLOSE`). A tab in
// the background that holds nothing the reader would lose loads the current build at once, so it
// stops its old reads with no one to disturb, and spends one of the tab's recovery reloads, so a
// page that comes back retired cannot reload for ever. A field that holds nothing is nothing to
// lose.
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

// Any other page offers Reload and reloads nothing: one the reader is looking at, and one in the
// background that holds what a reload would throw away - a write still out (the reload would ask
// to confirm leaving), a field with text in it that no store keeps, or an open dialog - or whose
// recovery reloads are spent.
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

// The create-issue dialog keeps its title and spec in its own fields, which no draft store keeps,
// so a reader who typed one and switched tabs finds it there when they come back: the retired
// build offers Reload instead of reloading the hidden page under them.
test("a retired build leaves a hidden page whose create dialog holds a typed title, and offers Reload", async () => {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const relatedItems = spyOn(api, "relatedItems").mockResolvedValue({
    outcome: "none",
    related: [],
    search: "keywords_only",
  });
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  window.sessionStorage.clear();
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CreateIssueDialog
            createIssue={() => new Promise(() => undefined)}
            onClose={() => undefined}
          />
          <DeploymentResilience />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Ship the widgets");
    setPageHidden(true);
    act(() => requireBuildReload());
    expect(reload).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Ship the widgets");
  } finally {
    restorePageVisibility();
    view.unmount();
    queryClient.clear();
    reload.mockRestore();
    relatedItems.mockRestore();
    listProjects.mockRestore();
    window.sessionStorage.clear();
  }
});

// A reader who dismissed the notice - which the build check raises up to an hour before Dispatch
// retires the build - would otherwise be left on a page whose live updates have stopped with no
// sign of it: the retired build offers Reload again, whatever was dismissed before.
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

// A browser can refuse the page its storage (a full quota, a storage it denies the origin). The
// tab's recovery reload is then neither recorded nor taken, so a page that comes back retired
// cannot reload for ever, and the retired build offers Reload instead of leaving the page silent.
test("a hidden retired page whose storage refuses the write offers Reload and reloads nothing", () => {
  const real = window.sessionStorage;
  real.clear();
  // The tab's storage as a browser that refuses the page its writes answers: every read as before,
  // every write refused.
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

// The chunk recovery keeps the same rule as `web/index.html`'s inline script: a reload it could
// not record is one nothing bounds, so where the storage refuses the record, a chunk that fails -
// one the inline script hands over (`__dispatchChunkFailed`), or Vite's own - reloads nothing,
// however often it fails.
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

// An unknown event never reloads by itself, hidden or not: its page may hold reads a reload of the
// same build would only repeat, and the notice offers Reload for it instead.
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

// What the tab keeps for a reload outlives a retired build's page, whichever way the
// page goes - it reloads by itself (the rule above), or offers Reload for the reader to
// press. Every write the tab keeps (`dispatch.write:`) and every draft (`dispatch.draft:`) stays in
// it byte for byte, for the build the next load serves to take up. Each row keeps its entries as
// the app does: a write through the page's write storage, in the format the write store keeps it
// in (`KeptWrite`), and drafts through the draft stores' own APIs, for the reader signed in. A
// refused write is settled (`WriteStorage`), so it holds no hidden page back; one still sending
// does, as does a box with typed text in it. The last row keeps one draft in each store the app
// has (`STORE_NAMES`), so a store added later is in it.

/** The reader every kept entry is kept for. */
const KEPT_LOGIN = "alice";

/** When the kept write was pressed, and the start of the recovery reloads a spent tab recorded:
 *  each row reads the clock a minute later, inside the budget's window. */
const KEPT_AT = 1_800_000_000_000;

/** The key the kept write goes under, which names its entry (`dispatch.write:<key>`). */
const KEPT_WRITE_KEY = "kept-write-1";

/** A status change of CORE-1 the reader pressed, kept in `state` as the write store keeps it. */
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

/** A write Dispatch refused with a 4xx, and one still out. */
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

/** The issue the composers write on. */
const KEPT_OWNER = { issueKey: "CORE-1", kind: "issue" } as const;

/** The Inbox column's standing box on a thread, which keeps what the reader types there under
 *  its send name (`unsent`), and the Conversation's docked composer, which keeps a draft by the
 *  address it was written at (`away`). */
const STANDING_KEY: MutationKey = ["inbox-thread", "thread-1"];
const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];

/** The session whose live view keeps a draft (`live`), which names its entry. */
const KEPT_SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

/** One draft for each of the app's draft stores, kept through that store's own API, and the key
 *  its entry is named by (`dispatch.draft:<store>:<key>`). */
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
  // The live views are signed in apart from `draftStoresSignedIn`, as the shell signs them in
  // (`AuthGate`), and keep a draft only for an open view (`LiveViews.setDraft`).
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

/** One row of the table: the page as the retired build finds it, and what the build does. */
interface KeptRow {
  /** The page, in the row's title. */
  readonly page: string;
  readonly hidden: boolean;
  /** The write the tab keeps, in the state it is kept in, or none. */
  readonly write: KeptState | undefined;
  /** Whether the Inbox column's box on the page holds text the reader typed. */
  readonly typed: boolean;
  /** Whether the tab keeps a draft in each of the app's draft stores (`KEPT_DRAFTS`). */
  readonly drafts: boolean;
  /** Whether the tab's recovery reloads are spent. */
  readonly spent: boolean;
  /** Whether the build reloads the page by itself, once, rather than offering Reload. */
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

/** Every entry the tab keeps for a reload - each kept write and each draft - by its name, as the
 *  text the tab holds. */
function keptEntries(): Record<string, string> {
  const storage = window.sessionStorage;
  return Object.fromEntries(
    [...entryNames(storage, "dispatch.write:"), ...entryNames(storage, "dispatch.draft:")].map(
      (name) => [name, storage.getItem(name) ?? ""]
    )
  );
}

/** The names of the entries `row` keeps in the tab, sorted. */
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
      // A page that reloads goes, and what the tab holds as it goes is all the next load finds.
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
      body: {
        serving: "/assets/index-new.js",
        live: ["/assets/index-current.js", "/assets/index-new.js"],
      },
    },
  ],
  [
    "the one live build is the tab's own",
    {
      status: 200,
      body: { serving: "/assets/index-current.js", live: ["/assets/index-current.js"] },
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
      expect(fetch).toHaveBeenCalledWith("/api/v1/dashboard/builds", {
        cache: "no-store",
        headers: { "Dispatch-Web-Build": "/assets/index-current.js" },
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
  // Vite defines the build ID in its dev server as in a build; bun's test runner defines nothing.
  const globals = globalThis as { __DISPATCH_BUILD__?: string };
  globals.__DISPATCH_BUILD__ = "dev-build";
  const devScript = runningPage("/src/main.tsx");
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: { serving: "/assets/index-new.js", live: ["/assets/index-new.js"] },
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
    expect(fetch).toHaveBeenCalledWith("/api/v1/dashboard/builds", {
      cache: "no-store",
      headers: { "Dispatch-Web-Build": "dev-build" },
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

// The check names the page's build and nothing else: no answer of the builds route depends on what
// the page's code can do. So a page with neither an entry chunk nor a build id - bun's test runner
// defines none - sends its check with no header at all.
test("the check of a page with no build names no build and no capability", async () => {
  jest.useFakeTimers();
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    serverAnswering({
      status: 200,
      body: { serving: "/assets/index-new.js", live: ["/assets/index-new.js"] },
    })
  );
  const view = render(<DeploymentResilience />);

  try {
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    await settleCheck();

    expect(fetch).toHaveBeenCalledWith("/api/v1/dashboard/builds", {
      cache: "no-store",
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
        body: { serving: "/assets/index-current.js", live: ["/assets/index-current.js"] },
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

// A check Dispatch never answers would hold one of the browser's few connections to it for good,
// as an unbounded read did (INFRA-258): its request is given up at the read deadline, its body
// included, and the check then reports nothing.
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
  // The second check's body, for the test to finish once the check has been given up: a check
  // still waiting on it would then read another live build and show the notice (below).
  let buildsBody: ReadableStreamDefaultController<Uint8Array> | undefined;
  function stalled(_input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    signals.push(init?.signal);
    const signal = init?.signal;
    // The second check's answer has its headers at once, with a body that never ends.
    if (signals.length > 1) {
      return Promise.resolve(
        new Response(
          new ReadableStream<Uint8Array>({
            start(body) {
              buildsBody = body;
              body.enqueue(
                new TextEncoder().encode('{"serving":"/assets/index-new.js","live":["/')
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
    // The first check gets no answer: given up at the deadline, it ends there.
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    expect(deadlines.map(({ ms }) => ms)).toEqual([REQUEST_DEADLINE_MS]);
    expect(signals[0]).toBe(deadlines[0]?.controller.signal);
    deadlines[0]?.controller.abort(new DOMException("timed out", "TimeoutError"));
    await settleCheck();
    expect(fetch).toHaveBeenCalledTimes(1);

    // The next check's answer has its headers and stalls in its body: given up at its deadline.
    now += 60_000;
    // The tab regaining focus is a window event: user-event has no form for it.
    fireEvent.focus(window);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    expect(deadlines.map(({ ms }) => ms)).toEqual([REQUEST_DEADLINE_MS, REQUEST_DEADLINE_MS]);
    expect(signals[1]).toBe(deadlines[1]?.controller.signal);
    deadlines[1]?.controller.abort(new DOMException("timed out", "TimeoutError"));
    await settleCheck();
    // The body finishes, naming another live build, after the check was given up: a check still
    // waiting on it would read it and show the notice, so this assertion fails if the deadline
    // did not cut the read.
    try {
      buildsBody?.enqueue(new TextEncoder().encode('assets/index-new.js"]}'));
      buildsBody?.close();
    } catch {
      // The abort errored the stream, which is the behaviour under test.
    }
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

// A reader who begins a navigation while the reload waits for the save, and then presses a key
// before the save settles, is a reader whose navigation stopped or is still loading: the page is
// still theirs. The recovery reloads it, and that reload is spent, as every reload it takes is.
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

// A navigation that does not happen after all - a link the server answers with a download, a
// navigation the reader stopped - leaves the page with its failed asset and no reload: the
// recovery gave that reload up for the navigation. Once the page is plainly still the reader's,
// the reload is owed, so it is asked again, taken once, and spent.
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
    await settleTurns();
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
