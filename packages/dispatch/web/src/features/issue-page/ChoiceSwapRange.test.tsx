import { expect, test } from "bun:test";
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
import { type ReactNode, useLayoutEffect, useRef } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { framesByHand } from "../../__tests__/held-frames";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { whoAmIQuery } from "../../api/queries";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { ChoiceSwapRange } from "./ChoiceSwapRange";
import { useIssuePageChoice } from "./choice";
import type { IssuePageChoice } from "./stored-choice";

const KEY = userPreferenceStorageKey("alice", "issue.page");
const SCREEN = 844;

function swappedPage({
  address = "/issues/CORE-1?tab=spec",
  from = "outline",
  shorter = 600,
}: {
  address?: string;
  from?: IssuePageChoice;
  shorter?: number;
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
  function Destination({ choice }: { choice: IssuePageChoice }): ReactNode {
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
        {failed ? (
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
          <Destination choice={choice} key={choice} />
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
  view = render(draw(), { container: host });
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
    close: () => {
      view?.unmount();
      client.clear();
      host.remove();
      frames.restore();
      sizes.restore();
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
