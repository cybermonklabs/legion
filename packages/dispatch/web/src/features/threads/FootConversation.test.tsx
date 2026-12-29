import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { whoAmIQuery } from "../../api/queries";
import type { Ask, AskRead, Comment } from "../../api/types";
import { HeldFootSlot } from "../ask-body/held-foot";
import { AskThread, type AskThreadQuery } from "../inbox/AskThread";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FootConversation } from "./FootConversation";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The heights the decision reads, as a laid-out pane would give them. */
const sizes = { foot: 80, item: 300, pane: 800, width: 900 };

class FakeResizeObserver {
  static readonly watching = new Set<FakeResizeObserver>();
  readonly targets = new Set<Element>();
  constructor(private readonly callback: ResizeObserverCallback) {
    FakeResizeObserver.watching.add(this);
  }
  observe(target: Element): void {
    this.targets.add(target);
  }
  unobserve(target: Element): void {
    this.targets.delete(target);
  }
  disconnect(): void {
    FakeResizeObserver.watching.delete(this);
  }
  fire(): void {
    this.callback([], this as unknown as ResizeObserver);
  }
}

function resized(target: Element | null): void {
  if (target === null) throw new Error("nothing to resize");
  act(() => {
    for (const watcher of [...FakeResizeObserver.watching]) {
      if (watcher.targets.has(target)) watcher.fire();
    }
  });
}

const laidOut = ["clientHeight", "clientWidth", "offsetHeight"] as const;
let real: (PropertyDescriptor | undefined)[] = [];
let realObserver: typeof ResizeObserver;

beforeEach(() => {
  Object.assign(sizes, { foot: 80, item: 300, pane: 800, width: 900 });
  real = laidOut.map((name) => Object.getOwnPropertyDescriptor(HTMLElement.prototype, name));
  const measure = (name: (typeof laidOut)[number]) =>
    function (this: HTMLElement): number {
      if (this.matches("[data-test-column]")) {
        return name === "clientWidth" ? sizes.width : sizes.pane;
      }
      if (name !== "offsetHeight") return 0;
      if (this.matches("[data-test-item]")) return sizes.item;
      if (this.matches("[data-held-foot]")) return sizes.foot;
      return 0;
    };
  for (const name of laidOut) {
    Object.defineProperty(HTMLElement.prototype, name, { configurable: true, get: measure(name) });
  }
  realObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
});

afterEach(() => {
  laidOut.forEach((name, at) => {
    const descriptor = real[at];
    if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
    else Object.defineProperty(HTMLElement.prototype, name, descriptor);
  });
  globalThis.ResizeObserver = realObserver;
  FakeResizeObserver.watching.clear();
});

function client(): QueryClient {
  const queries = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queries.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return queries;
}

/** A pane's column: the scroller holding the item, and the foot under it with its box. */
function Pane({ busy = false, children }: { busy?: boolean; children: ReactNode }): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client()}>
        <div data-test-column="">
          <section data-inbox-pane-scroller="">
            <div data-test-item="">{busy ? <div aria-busy="true" /> : null}</div>
          </section>
          <div data-held-foot-slot="">
            <div data-held-foot="">
              {children}
              <textarea aria-label="Box" />
            </div>
          </div>
        </div>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const NEWEST = {
  author: { id: "planner", kind: "session" as const },
  body: "The mirror holds the lease for one hour.",
  created_at: "2026-09-09T02:00:00Z",
  id: "reply-14",
};

function conversation(unread = false, busy = false) {
  return (
    <Pane busy={busy}>
      <FootConversation count={14} newest={NEWEST} unread={unread}>
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
}

function form(view: { container: HTMLElement }): string | null | undefined {
  return view.container
    .querySelector("[data-foot-conversation]")
    ?.getAttribute("data-foot-conversation");
}

function item(view: { container: HTMLElement }): Element | null {
  return view.container.querySelector("[data-test-item]");
}

function column(view: { container: HTMLElement }): Element | null {
  return view.container.querySelector("[data-test-column]");
}

test("the conversation opens with its item when the item and the foot leave 35 % of the pane, and stays one line when they leave less", () => {
  const roomy = render(conversation());
  expect(form(roomy)).toBe("open");
  expect(screen.getByText("The newest replies")).toBeDefined();
  roomy.unmount();

  sizes.item = 441;
  const tight = render(conversation());
  expect(form(tight)).toBe("line");
  expect(screen.queryByText("The newest replies")).toBeNull();
  tight.unmount();
});

test("while its item still loads the conversation is one line, and it decides once the item has come in", async () => {
  const view = render(conversation(false, true));
  expect(form(view)).toBe("line");
  sizes.pane = 900;
  sizes.width = 1000;
  resized(column(view));
  expect(form(view), "a pane change waits for the item too").toBe("line");
  view.rerender(conversation(false, false));
  await act(async () => {
    await Promise.resolve();
  });
  expect(form(view)).toBe("open");
  view.unmount();
});

test("while its item draws, the item decides again, until the reader presses the line", async () => {
  const view = render(conversation());
  expect(form(view)).toBe("open");
  sizes.item = 600;
  resized(item(view));
  expect(form(view)).toBe("line");

  await userEvent.setup().click(screen.getByRole("button", { expanded: false }));
  expect(form(view)).toBe("open");
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  sizes.item = 700;
  resized(item(view));
  expect(form(view), "the reader's choice stands against the item's drawing").toBe("open");
  view.unmount();
});

test("once the item has drawn, its size decides nothing", () => {
  const now = spyOn(performance, "now");
  now.mockReturnValue(1_000);
  const view = render(conversation());
  expect(form(view)).toBe("open");
  now.mockReturnValue(1_000 + 2_600);
  sizes.item = 700;
  resized(item(view));
  expect(form(view)).toBe("open");
  now.mockRestore();
  view.unmount();
});

test("a pane that changes size decides again, but not while the reader types in the foot", async () => {
  const view = render(conversation());
  expect(form(view)).toBe("open");
  const user = userEvent.setup();
  await user.click(screen.getByRole("textbox", { name: "Box" }));
  await user.keyboard("Hold the mirror");
  sizes.pane = 500;
  sizes.width = 1400;
  resized(column(view));
  expect(form(view), "typing decides nothing").toBe("open");

  act(() => (document.activeElement as HTMLElement | null)?.blur());
  sizes.width = 900;
  resized(column(view));
  expect(form(view), "the list's toggle or the window decide").toBe("line");
  view.unmount();
});

test("closed, the line reads the newest reply's author, age and start, the unread mark and the count; open, the count; it and Escape close it", async () => {
  sizes.item = 2000;
  const view = render(conversation(true));
  const line = screen.getByRole("button", { expanded: false });
  expect(line).toHaveTextContent("planner");
  expect(line).toHaveTextContent("The mirror holds the lease for one hour.");
  expect(line).toHaveTextContent("14");
  expect(within(line).getByRole("img", { name: "Unread" })).toBeDefined();

  const user = userEvent.setup();
  await user.click(line);
  const open = screen.getByRole("button", { expanded: true });
  expect(open).toHaveTextContent("14 replies");
  expect(within(open).queryByRole("img", { name: "Unread" })).toBeNull();
  expect(screen.getByText("The newest replies")).toBeDefined();

  await user.keyboard("{Escape}");
  expect(form(view)).toBe("line");
  await user.click(screen.getByRole("button", { expanded: false }));
  await user.click(screen.getByRole("button", { expanded: true }));
  expect(form(view)).toBe("line");
  view.unmount();
});

const ASK: Ask = {
  anchor: null,
  answer: { at: "2026-09-09T01:00:00Z", selected: [], text: "Done.", user: "alice" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "answered",
  urgency: "med",
};

function reply(place: number): Comment {
  return {
    anchor: null,
    ask_id: ASK.id,
    author: place % 2 === 0 ? { id: "session-1", kind: "session" } : { id: "bob", kind: "user" },
    body: `Reply number ${place}.`,
    created_at: `2026-09-09T0${place}:00:00Z`,
    edited_at: null,
    id: `comment-${place}`,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
}

function SlotPane({ children }: { children: (slot: HTMLElement) => ReactNode }): ReactNode {
  const slot = document.createElement("div");
  slot.setAttribute("data-held-foot-slot", "");
  return children(slot);
}

test("in the pane's foot an ask's replies are newest last under the app's fold, whatever the reader's order", async () => {
  sizes.item = 0;
  const host = document.createElement("div");
  host.setAttribute("data-test-column", "");
  const scroller = document.createElement("section");
  scroller.setAttribute("data-inbox-pane-scroller", "");
  scroller.append(document.createElement("div"));
  host.append(scroller);
  document.body.append(host);
  const replies = [1, 2, 3, 4, 5, 6].map(reply);
  const read = { ask: ASK, replies } as unknown as AskRead;
  const thread = { data: read } as unknown as AskThreadQuery;
  const view = render(
    <SlotPane>
      {(slot) => {
        host.append(slot);
        return (
          <MemoryRouter>
            <QueryClientProvider client={client()}>
              <HeldFootSlot value={slot}>
                <AskThread ask={ASK} framed order="newest" showComposer={false} thread={thread} />
              </HeldFootSlot>
            </QueryClientProvider>
          </MemoryRouter>
        );
      }}
    </SlotPane>
  );
  try {
    const foot = host.querySelector<HTMLElement>("[data-held-foot]");
    if (foot === null) throw new Error("the ask drew no foot");
    expect(within(foot).queryByRole("button", { name: /^Thread order/ })).toBeNull();
    const user = userEvent.setup();
    const line = within(foot).getByRole("button", { expanded: true, name: /6 replies/ });
    expect(line.closest("[data-foot-conversation]")).toHaveAttribute(
      "data-foot-conversation",
      "open"
    );
    const fold = within(foot).getByRole("button", { name: "Show 4 earlier replies" });
    const shown = () =>
      [...foot.querySelectorAll("[data-reply]")].map(
        (row) => row.textContent?.match(/Reply number \d/)?.[0]
      );
    expect(shown()).toEqual(["Reply number 5", "Reply number 6"]);
    await user.click(fold);
    expect(shown()).toEqual([1, 2, 3, 4, 5, 6].map((place) => `Reply number ${place}`));
    expect(within(foot).getByRole("button", { name: "Show fewer replies" })).toBeDefined();
  } finally {
    view.unmount();
    host.remove();
  }
});
