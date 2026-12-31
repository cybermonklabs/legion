import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  type Queries,
  type RenderResult,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, Suspense, useLayoutEffect, useRef, useState } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { whoAmIQuery } from "../../api/queries";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { ChoiceSwapRange } from "./ChoiceSwapRange";
import { useIssuePageChoice } from "./choice";
import { useRowOnScreen } from "./NodeRow";
import { framesByHand } from "./outline-fixtures";
import { FollowingReaderActsProvider, useFollowingReaderActs } from "./reader-acts";
import { ViewStage } from "./slots/stage";
import type { IssuePageChoice } from "./stored-choice";

const KEY = userPreferenceStorageKey("alice", "issue.page");
const SCREEN = 844;

function swappedPage({
  address = "/issues/CORE-1?tab=spec",
  from = "outline",
  mountLater = false,
  shorter = 600,
  suspended = false,
  viewStage = false,
}: {
  address?: string;
  from?: IssuePageChoice;
  mountLater?: boolean;
  shorter?: number;
  suspended?: boolean;
  viewStage?: boolean;
} = {}) {
  const frames = framesByHand();
  const sizes = installResizeObserver();
  const root = document.documentElement;
  const properties = ["clientHeight", "scrollHeight", "scrollTop"];
  const before = properties.map((name) => Object.getOwnPropertyDescriptor(root, name));
  const savedChoice = window.localStorage.getItem(KEY);
  window.localStorage.setItem(KEY, from);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const host = document.createElement("div");
  document.body.append(host);
  const to: IssuePageChoice = from === "outline" ? "tabs" : "outline";
  const heights = { outline: shorter, tabs: shorter };
  heights[from] = 4000;
  let failed = false;
  let y = 0;
  let navigate: NavigateFunction | undefined;
  let followingWatch: AbortController | undefined;
  let pending = suspended;
  const loading = Promise.withResolvers<void>();
  const layouts: { choice: IssuePageChoice; floor: string; y: number }[] = [];
  const main = () => {
    const box = host.querySelector<HTMLElement>("main");
    if (box === null) throw new Error("the shell drew no main");
    return box;
  };
  const top = () => (main().dataset.frame === "true" ? 0 : 64);
  const contentHeight = () => {
    const content = main().querySelector<HTMLElement>("[data-drawn-height]");
    return Number(content?.dataset.drawnHeight ?? 0);
  };
  const height = () =>
    Math.max(
      SCREEN,
      top() + Math.max(contentHeight() + 40, Number.parseFloat(main().style.minHeight) || 0)
    );
  const layout = () => {
    y = Math.min(y, Math.max(0, height() - SCREEN));
    return y;
  };
  Object.defineProperties(root, {
    clientHeight: { configurable: true, get: () => SCREEN },
    scrollHeight: { configurable: true, get: height },
    scrollTop: {
      configurable: true,
      get: layout,
      set: (next: number) => {
        y = Math.max(0, Math.min(next, height() - SCREEN));
      },
    },
  });
  const reveals = viewStage
    ? spyOn(window, "scrollBy").mockImplementation(
        (x?: number | ScrollToOptions, offset?: number) => {
          root.scrollTop += typeof x === "number" ? (offset ?? 0) : (x?.top ?? 0);
          window.dispatchEvent(new Event("scroll"));
        }
      )
    : undefined;

  function OpeningRow(): ReactNode {
    const row = useRef<HTMLDivElement | null>(null);
    const [focused, setFocused] = useState(false);
    useRowOnScreen(row, focused);
    return (
      <div
        onFocus={() => setFocused(true)}
        ref={(element) => {
          row.current = element;
          if (element !== null) {
            element.getBoundingClientRect = () => new DOMRect(0, top() + 120 - layout(), 390, 44);
          }
        }}
        role="treeitem"
        tabIndex={0}
      >
        Destination row
      </div>
    );
  }

  function OpeningStage(): ReactNode {
    const acts = useFollowingReaderActs();
    if (pending) throw loading.promise;
    return (
      <ViewStage acts={acts}>
        <div aria-label="Destination" role="tree">
          <OpeningRow />
        </div>
      </ViewStage>
    );
  }

  function FollowingWatch(): null {
    const acts = useFollowingReaderActs();
    useLayoutEffect(() => {
      followingWatch = acts.current;
    });
    return null;
  }

  function Destination({ choice }: { choice: IssuePageChoice }): ReactNode {
    const { pathname } = useLocation();
    useLayoutEffect(() => {
      layouts.push({ choice, floor: main().style.minHeight, y: layout() });
    });
    return (
      <section
        data-drawn-height={heights[choice]}
        key={failed ? "failure" : "content"}
        ref={(element) => {
          if (element !== null) {
            element.getBoundingClientRect = () =>
              new DOMRect(0, top() - layout(), 390, Number(element.dataset.drawnHeight));
          }
        }}
        {...(choice === "outline" ? { [DOCUMENT_SCROLL_ATTRIBUTE]: "" } : {})}
      >
        {viewStage ? (
          <FollowingReaderActsProvider>
            <FollowingWatch />
            {}
            {choice === "outline" ? (
              <OpeningStage key={pathname} />
            ) : (
              <button type="button">Old control</button>
            )}
          </FollowingReaderActsProvider>
        ) : failed ? (
          <p role="alert">The document could not be opened.</p>
        ) : (
          <button type="button">{choice === from ? "Old control" : "Destination control"}</button>
        )}
      </section>
    );
  }

  function Shell(): ReactNode {
    const [choice, choose] = useIssuePageChoice();
    const location = useLocation();
    navigate = useNavigate();
    const mainRef = useRef<HTMLElement | null>(null);
    const frame = choice === "outline";
    return (
      <>
        <button onClick={() => choose(to)} type="button">
          Change this tab's choice
        </button>
        {frame ? null : <header>The other shell's header</header>}
        <main
          data-frame={frame}
          ref={(element) => {
            mainRef.current = element;
            if (element !== null) {
              element.getBoundingClientRect = () =>
                new DOMRect(0, top() - layout(), 390, height() - top());
            }
          }}
          style={{ paddingBottom: 40 }}
          {...(!frame ? { [DOCUMENT_SCROLL_ATTRIBUTE]: "" } : {})}
        >
          <ChoiceSwapRange entry={location.key} frame={frame} main={mainRef} />
          <Suspense
            fallback={
              <p aria-label="Loading destination" role="status">
                Loading destination
              </p>
            }
          >
            {viewStage ? (
              <FollowingReaderActsProvider choice={choice}>
                <Destination choice={choice} key={choice} />
              </FollowingReaderActsProvider>
            ) : (
              <Destination choice={choice} key={choice} />
            )}
          </Suspense>
        </main>
      </>
    );
  }

  const draw = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[address]}>
        <Shell />
      </MemoryRouter>
    </QueryClientProvider>
  );
  let view: RenderResult<Queries, HTMLDivElement, HTMLElement> | undefined;
  const drawn = () => {
    if (view === undefined) throw new Error("setup: the page was never drawn");
    return view;
  };
  const mount = () => {
    view = render(draw(), { container: host });
  };
  if (!mountLater) mount();
  const storeInAnotherTab = (choice: IssuePageChoice) => {
    const previous = window.localStorage.getItem(KEY);
    window.localStorage.setItem(KEY, choice);
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: KEY,
        newValue: choice,
        oldValue: previous,
        storageArea: window.localStorage,
      })
    );
  };
  return {
    frames,
    layouts,
    get main() {
      return main();
    },
    mount: () =>
      act(async () => {
        mount();
      }),
    following: () => followingWatch?.signal,
    revealDestination: () =>
      act(async () => {
        pending = false;
        loading.resolve();
        await loading.promise;
      }),
    reveals: () => reveals?.mock.calls ?? [],
    sizes,
    drawDestination: (height: number, failure = false) => {
      heights[to] = height;
      failed = failure;
      drawn().rerender(draw());
      sizes.resize();
    },
    move: (next: number) => {
      act(() => {
        root.scrollTop = next;
        window.dispatchEvent(new Event("scroll"));
      });
    },
    navigate: (address: string) =>
      act(() => {
        if (navigate === undefined) throw new Error("the shell drew no router");
        navigate(address);
      }),
    offset: () => root.scrollTop,
    storedChoice: (choice = to) => {
      act(() => storeInAnotherTab(choice));
    },
    storedChoiceSuspending: (choice = to) =>
      act(async () => {
        storeInAnotherTab(choice);
      }),
    close: () => {
      view?.unmount();
      client.clear();
      host.remove();
      frames.restore();
      sizes.restore();
      reveals?.mockRestore();
      properties.forEach((name, index) => {
        const property = before[index];
        if (property === undefined) Reflect.deleteProperty(root, name);
        else Object.defineProperty(root, name, property);
      });
      if (savedChoice === null) window.localStorage.removeItem(KEY);
      else window.localStorage.setItem(KEY, savedChoice);
    },
  };
}

for (const from of ["outline", "tabs"] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a stored choice from ${from} carries the old range into the destination's first layout`, async () => {
    const page = swappedPage({ from });
    try {
      const main = page.main;
      screen.getByRole("button", { name: "Old control" }).focus();
      page.move(400);
      page.storedChoice();
      expect(screen.getByRole("main")).toBe(main);
      expect(
        page.layouts.at(-1)?.floor,
        "the destination first laid out without the old range"
      ).toBe(from === "outline" ? "4040px" : "4104px");
      expect(page.layouts.at(-1)?.y, "the first destination layout clamped the window").toBe(400);
      expect(screen.queryByRole("button", { name: "Old control" })).toBeNull();
      expect(document.activeElement).toBe(document.body);
      const drawn = screen.getByRole("button", { name: "Destination control" }).parentElement;
      expect(drawn?.hasAttribute(DOCUMENT_SCROLL_ATTRIBUTE)).toBe(from === "tabs");
      expect(main.hasAttribute(DOCUMENT_SCROLL_ATTRIBUTE)).toBe(from === "outline");
      await page.frames.run();
      expect(page.offset(), "a later layout lost the protected offset").toBe(400);
    } finally {
      page.close();
    }
  });
}

for (const from of ["outline", "tabs"] as const) {
  test(`a scrolled swap from ${from} suspends native anchoring until the reader acts`, async () => {
    const root = document.documentElement;
    const prior = root.style.getPropertyValue("overflow-anchor");
    const priority = root.style.getPropertyPriority("overflow-anchor");
    root.style.setProperty("overflow-anchor", "auto", "important");
    const page = swappedPage({ from });
    try {
      page.move(400);
      page.storedChoice();
      expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
      await page.frames.run();
      expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
      await page.frames.run();
      expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
      window.dispatchEvent(new Event("wheel"));
      expect(root.style.getPropertyValue("overflow-anchor")).toBe("auto");
      expect(root.style.getPropertyPriority("overflow-anchor")).toBe("important");
      expect(page.offset()).toBe(400);
    } finally {
      page.close();
      if (prior === "") root.style.removeProperty("overflow-anchor");
      else root.style.setProperty("overflow-anchor", prior, priority);
    }
  });
}

test("a second swap and navigation restore the root's native anchoring", async () => {
  const root = document.documentElement;
  const prior = root.style.getPropertyValue("overflow-anchor");
  const priority = root.style.getPropertyPriority("overflow-anchor");
  root.style.setProperty("overflow-anchor", "auto", "important");
  const page = swappedPage();
  try {
    page.move(400);
    page.storedChoice();
    await page.frames.run();
    page.storedChoice("outline");
    expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
    await page.frames.run();
    expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
    page.navigate("/issues/CORE-2?tab=spec");
    expect(root.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(root.style.getPropertyPriority("overflow-anchor")).toBe("important");
  } finally {
    page.close();
    if (prior === "") root.style.removeProperty("overflow-anchor");
    else root.style.setProperty("overflow-anchor", prior, priority);
  }
});

test("unmounting during a swap restores the root's native anchoring", () => {
  const root = document.documentElement;
  const prior = root.style.getPropertyValue("overflow-anchor");
  const priority = root.style.getPropertyPriority("overflow-anchor");
  root.style.setProperty("overflow-anchor", "auto", "important");
  const page = swappedPage();
  let closed = false;
  try {
    page.move(400);
    page.storedChoice();
    expect(root.style.getPropertyValue("overflow-anchor")).toBe("none");
    page.close();
    closed = true;
    expect(root.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(root.style.getPropertyPriority("overflow-anchor")).toBe("important");
    expect(page.frames.asked()).toEqual([]);
  } finally {
    if (!closed) page.close();
    if (prior === "") root.style.removeProperty("overflow-anchor");
    else root.style.setProperty("overflow-anchor", prior, priority);
  }
});

// If this test fails because it is brittle, delete it.
test("a shorter destination keeps its range until its own content covers the reader's place", async () => {
  const page = swappedPage();
  try {
    page.move(400);
    page.storedChoice();
    await page.frames.run();
    expect(page.main.style.minHeight).toBe("4040px");
    page.drawDestination(900);
    await page.frames.run();
    expect(page.main.style.minHeight, "short content took space the reader still stood in").toBe(
      "4040px"
    );
    page.drawDestination(1200);
    expect(page.main.style.minHeight, "the floor was lowered inside the resize notification").toBe(
      "4040px"
    );
    await page.frames.run();
    expect(page.main.style.minHeight, "content covering the reader kept unnecessary range").toBe(
      ""
    );
    expect(page.offset(), "releasing covered range clamped the reader").toBe(400);
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a failed destination shows its failure and keeps only the range the reader still needs", async () => {
  const page = swappedPage({ shorter: 900 });
  try {
    page.move(400);
    page.storedChoice();
    page.drawDestination(900, true);
    expect(screen.getByRole("alert").textContent).toBe("The document could not be opened.");
    await waitFor(() => {
      const failureBox = screen.getByRole("alert").parentElement;
      if (failureBox === null) throw new Error("setup: the failure alert has no box");
      expect(page.sizes.observed(), "the replacement failure box was not watched").toContain(
        failureBox
      );
    });
    await page.frames.run();
    expect(page.main.style.minHeight, "a failure discarded the range under the reader").toBe(
      "4040px"
    );
    expect(page.offset()).toBe(400);
    page.move(100);
    await page.frames.run();
    expect(page.main.style.minHeight, "a failure waited for an editor-success handle").toBe("");
    expect(screen.getByRole("alert")).toBeVisible();
    expect(page.offset()).toBe(100);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("scrolling up out of retained space releases it without reaching the document's start", async () => {
  const page = swappedPage({ shorter: 900 });
  try {
    page.move(400);
    page.storedChoice();
    await page.frames.run();
    page.move(200);
    await page.frames.run();
    expect(page.main.style.minHeight, "the reader was still standing in the retained space").toBe(
      "4040px"
    );
    page.move(100);
    await page.frames.run();
    expect(page.main.style.minHeight, "range below the reader was not released").toBe("");
    expect(page.offset()).toBe(100);
    expect(page.sizes.live()).toBe(0);
    expect(page.frames.asked()).toEqual([]);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a queued release checks the reader again before removing the range", async () => {
  const page = swappedPage({ shorter: 900 });
  try {
    page.move(400);
    page.storedChoice();
    await page.frames.run();
    page.move(100);
    page.move(400);
    await page.frames.run();
    expect(
      page.main.style.minHeight,
      "an earlier scroll released space the reader returned to"
    ).toBe("4040px");
    expect(page.offset()).toBe(400);
  } finally {
    page.close();
  }
});

for (const address of [
  "/issues/CORE-2?tab=spec",
  "/issues/CORE-1?tab=conversation",
  "/issues/CORE-1?tab=spec",
]) {
  // If this test fails because it is brittle, delete it.
  test(`another navigation to ${address} releases the old entry's range`, async () => {
    const page = swappedPage();
    try {
      page.main.style.setProperty("min-height", "50px", "important");
      page.move(400);
      page.storedChoice();
      await page.frames.run();
      expect(page.main.style.minHeight).toBe("4040px");
      page.navigate(address);
      expect(page.layouts.at(-1)?.floor, "the next entry first laid out with the old hold").toBe(
        "50px"
      );
      expect(page.main.style.getPropertyPriority("min-height")).toBe("important");
      expect(page.sizes.live()).toBe(0);
      expect(page.frames.asked()).toEqual([]);
    } finally {
      page.close();
    }
  });
}

// If this test fails because it is brittle, delete it.
test("a same-entry choice in this tab has the same protected first layout", async () => {
  const user = userEvent.setup();
  const page = swappedPage();
  try {
    page.move(400);
    await user.click(screen.getByRole("button", { name: "Change this tab's choice" }));
    expect(page.layouts.at(-1)?.floor).toBe("4040px");
    expect(page.layouts.at(-1)?.y).toBe(400);
    await page.frames.run();
    expect(page.offset()).toBe(400);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("an unchanged choice and a swap at the top keep no range", async () => {
  const page = swappedPage();
  try {
    page.storedChoice("outline");
    expect(page.main.style.minHeight).toBe("");
    page.storedChoice();
    expect(page.main.style.minHeight).toBe("");
    await page.frames.run();
    expect(page.offset()).toBe(0);
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("unmounting a held swap restores the local floor and cancels its watches", () => {
  const page = swappedPage();
  const main = page.main;
  try {
    page.move(400);
    page.storedChoice();
    expect(main.style.minHeight).toBe("4040px");
  } finally {
    page.close();
  }
  expect(main.style.minHeight).toBe("");
  expect(page.sizes.live()).toBe(0);
  expect(page.frames.asked()).toEqual([]);
});

for (const expired of [false, true]) {
  for (const suspended of [false, true]) {
    // If this test fails because it is brittle, delete it.
    test(`a ${expired ? "reader-expired" : "still-live"} following grants no new ViewStage landing after an implementation swap${suspended ? " and Suspense reveal" : ""}`, async () => {
      const user = userEvent.setup();
      const page = swappedPage({
        address: "/issues/CORE-1/spec",
        from: "tabs",
        shorter: 2000,
        suspended,
        viewStage: true,
      });
      try {
        const original = page.following();
        if (original === undefined) throw new Error("setup: the source has no following watch");
        expect(original.aborted, "setup: the source following was already expired").toBe(false);
        if (expired) await user.keyboard("x");
        expect(original.aborted, "setup: the reader key did not end its following").toBe(expired);
        page.move(3000);
        if (suspended) {
          await page.storedChoiceSuspending();
          await screen.findByRole("status", { name: "Loading destination" });
          await page.frames.run();
          expect(page.main.style.minHeight, "loading lost its held range").toBe("4104px");
          await page.revealDestination();
        } else {
          page.storedChoice();
        }
        await screen.findByRole("tree", { name: "Destination" });
        await page.frames.run();
        expect(
          document.activeElement,
          "an implementation swap renewed the destination stage's opening focus"
        ).toBe(document.body);
        expect(
          page.reveals(),
          "an implementation swap revealed the destination stage's first row"
        ).toEqual([]);
        expect(page.offset(), "a renewed opening moved the reader").toBe(3000);
        expect(page.main.style.minHeight, "a renewed opening released the range").toBe("4104px");
        expect(page.following(), "the implementation swap replaced the following's signal").toBe(
          original
        );
        expect(original.aborted, "the implementation swap kept its old opening permission").toBe(
          true
        );
      } finally {
        page.close();
      }
    });
  }
}

// If this test fails because it is brittle, delete it.
test("a fresh following still gives ViewStage its initial row after an implementation swap", async () => {
  const page = swappedPage({
    address: "/issues/CORE-1/spec",
    from: "tabs",
    shorter: 2000,
    viewStage: true,
  });
  try {
    const original = page.following();
    if (original === undefined) throw new Error("setup: the source has no following watch");
    page.move(3000);
    page.storedChoice();
    await screen.findByRole("tree", { name: "Destination" });
    await page.frames.run();
    expect(document.activeElement, "setup: the stored choice took opening focus").toBe(
      document.body
    );
    expect(page.reveals()).toEqual([]);
    page.navigate("/issues/CORE-2/spec");
    const row = await screen.findByRole("treeitem", { name: "Destination row" });
    await page.frames.run();
    const fresh = page.following();
    if (fresh === undefined) throw new Error("the new address has no following watch");
    expect(fresh, "reader navigation kept the previous following").not.toBe(original);
    expect(fresh.aborted, "reader navigation did not start a live following").toBe(false);
    expect(document.activeElement, "fresh navigation lost its ViewStage landing").toBe(row);
    expect(
      page.reveals().length,
      "a fresh following failed to reveal its off-screen row"
    ).toBeGreaterThan(0);
  } finally {
    page.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a lazy initial address still gives ViewStage its initial row", async () => {
  const page = swappedPage({
    address: "/issues/CORE-1/spec",
    mountLater: true,
    suspended: true,
    viewStage: true,
  });
  try {
    await page.mount();
    await screen.findByRole("status", { name: "Loading destination" });
    await page.revealDestination();
    const row = await screen.findByRole("treeitem", { name: "Destination row" });
    await page.frames.run();
    const following = page.following();
    if (following === undefined) throw new Error("the initial address has no following watch");
    expect(following.aborted, "the initial address did not start a live following").toBe(false);
    expect(document.activeElement, "the lazy initial address lost its ViewStage landing").toBe(row);
  } finally {
    page.close();
  }
});

for (const action of ["wait", "wheel", "navigate"] as const) {
  test(`the new margin gains its scroll range after the swap (${action})`, async () => {
    const page = swappedPage();
    const margin = document.createElement("aside");
    margin.id = "review-margin";
    page.main.after(margin);
    let y = 960;
    const available = () => page.main.dataset.frame === "true" || margin.childElementCount > 0;
    Object.defineProperty(margin, "scrollTop", {
      get: () => (available() ? y : 0),
      set: (value: number) => { y = available() ? value : 0; },
    });
    try {
      expect(margin.scrollTop).toBe(960);
      page.storedChoice();
      expect(margin.scrollTop).toBe(0);
      y = 0;
      if (action === "wheel") margin.dispatchEvent(new Event("wheel", { bubbles: true }));
      if (action === "navigate") page.navigate("/issues/CORE-2");
      margin.append(document.createElement("div"));
      await new Promise<void>((resolve) => queueMicrotask(resolve));
      await page.frames.run();
      expect(margin.scrollTop).toBe(action === "wait" ? 960 : 0);
    } finally {
      margin.remove();
      page.close();
    }
  });
}
