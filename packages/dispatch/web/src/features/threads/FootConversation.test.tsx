import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Ask, AskRead, Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { ApiError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { removeReaderReads } from "../../api/query-client";
import { HeldFoot, HeldFootSlot, useReplySent } from "../ask-body/held-foot";
import { AskThread, type AskThreadQuery, replySubject } from "../inbox/AskThread";
import { clarificationSubject } from "../inbox/clarification-write";
import { INBOX_THREAD_SEND } from "../inbox/inbox-row";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind, plainWrite } from "../writes/write-kind";
import { FootConversation, type FootReply, LONGEST_DRAWING_MS } from "./FootConversation";
import { CONVERSATION_WORD } from "./foot-conversation";
import type { ThreadOrder } from "./thread-order";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

function Pane({
  busy = false,
  children,
  queries,
}: {
  busy?: boolean;
  children: ReactNode;
  queries?: QueryClient;
}): ReactNode {
  const [own] = useState(client);
  return (
    <MemoryRouter>
      <QueryClientProvider client={queries ?? own}>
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
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId="thread-1"
        unread={unread}
      >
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

test("a foot with no pane around it shows its line at once, folded", () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client()}>
        <div data-held-foot="">
          <FootConversation
            count={14}
            newest={NEWEST}
            order="oldest"
            threadId="thread-1"
            unread={false}
          >
            <p>The newest replies</p>
          </FootConversation>
        </div>
      </QueryClientProvider>
    </MemoryRouter>
  );
  expect(form(view)).toBe("line");
  expect(screen.getByRole("button", { expanded: false })).toBeDefined();
  view.unmount();
});

test("while its item still draws, the foot keeps the line's room with no line in it, and decides once the item has come in", async () => {
  const view = render(conversation(false, true));
  expect(form(view)).toBe("waiting");
  expect(view.container.querySelector("[data-foot-line]"), "no line yet").toBeNull();
  expect(view.container.querySelector("[data-foot-line-room]"), "the line's room").not.toBeNull();
  sizes.pane = 900;
  sizes.width = 1000;
  resized(column(view));
  expect(form(view), "a pane change waits for the item too").toBe("waiting");
  view.rerender(conversation(false, false));
  await act(async () => {
    await Promise.resolve();
  });
  expect(form(view)).toBe("open");
  view.unmount();
});

test("once it has decided, the conversation keeps its form while the item and the rest of the foot grow, shrink or draw again", async () => {
  const view = render(conversation());
  expect(form(view)).toBe("open");
  sizes.item = 600;
  resized(item(view));
  sizes.foot = 260;
  resized(view.container.querySelector("[data-held-foot]"));
  view.rerender(conversation(false, true));
  view.rerender(conversation(false, false));
  await act(async () => {
    await Promise.resolve();
  });
  expect(form(view), "the item and the foot grew").toBe("open");
  view.unmount();

  const tight = render(conversation());
  expect(form(tight)).toBe("line");
  sizes.item = 100;
  sizes.foot = 80;
  resized(item(tight));
  resized(tight.container.querySelector("[data-held-foot]"));
  expect(form(tight), "the item and the foot shrank").toBe("line");
  tight.unmount();
});

test("an item that never stops drawing has its conversation decided on what is there after the longest wait", async () => {
  await onFakeClock(async () => {
    const view = render(conversation(false, true));
    expect(form(view)).toBe("waiting");
    await jump(LONGEST_DRAWING_MS - 100);
    expect(form(view), "the foot still waits for its item").toBe("waiting");
    await jump(100);
    expect(form(view), "the foot decides on what is there").toBe("open");
    sizes.item = 600;
    view.rerender(conversation(false, false));
    await settle();
    expect(form(view), "the item's last parts decide nothing").toBe("open");
    view.unmount();
  });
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

test("the reader's own fold or unfold stands against the item and the pane's size while the item stays open, and another item follows the rule", async () => {
  const user = userEvent.setup();
  const pane = (threadId: string) => (
    <Pane>
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId={threadId}
        unread={false}
      >
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
  const view = render(pane("thread-1"));
  expect(form(view)).toBe("open");
  await user.click(screen.getByRole("button", { expanded: true }));
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  expect(form(view)).toBe("line");
  sizes.width = 1400;
  sizes.pane = 1000;
  resized(column(view));
  resized(item(view));
  expect(form(view), "a wider pane keeps the reader's fold").toBe("line");

  await user.click(screen.getByRole("button", { expanded: false }));
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  sizes.item = 4000;
  sizes.width = 900;
  resized(column(view));
  expect(form(view), "a pane with less room keeps the reader's unfold").toBe("open");

  sizes.item = 300;
  sizes.pane = 800;
  await user.click(screen.getByRole("button", { expanded: true }));
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  expect(form(view)).toBe("line");
  view.rerender(pane("thread-2"));
  expect(form(view), "another item follows the rule").toBe("open");
  view.unmount();
});

test("the reader's own fold or unfold holds for that item when the reader comes back to it, until the page loads again", async () => {
  const user = userEvent.setup();
  const page = client();
  const pane = (threadId: string, queries: QueryClient = page) => (
    <Pane queries={queries}>
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId={threadId}
        unread={false}
      >
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
  const folded = render(pane("thread-1"));
  expect(form(folded)).toBe("open");
  await user.click(screen.getByRole("button", { expanded: true }));
  expect(form(folded)).toBe("line");
  folded.unmount();

  const other = render(pane("thread-2"));
  expect(form(other), "another item follows the rule").toBe("open");
  await user.click(screen.getByRole("button", { expanded: true }));
  other.unmount();

  sizes.item = 441;
  const opened = render(pane("thread-3"));
  expect(form(opened)).toBe("line");
  await user.click(screen.getByRole("button", { expanded: false }));
  expect(form(opened)).toBe("open");
  opened.unmount();

  sizes.item = 300;
  const backFolded = render(pane("thread-1"));
  expect(form(backFolded), "the item the reader folded comes back folded").toBe("line");
  backFolded.unmount();
  sizes.item = 441;
  const backOpened = render(pane("thread-3"));
  expect(form(backOpened), "the item the reader opened comes back open").toBe("open");
  backOpened.unmount();

  sizes.item = 300;
  const reloaded = render(pane("thread-1", client()));
  expect(form(reloaded), "a new load of the page follows the rule").toBe("open");
  reloaded.unmount();
});

test("the reader's own fold or unfold ends when the reader signs out", async () => {
  const user = userEvent.setup();
  const page = client();
  const pane = (
    <Pane queries={page}>
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId="thread-1"
        unread={false}
      >
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
  const folded = render(pane);
  await user.click(screen.getByRole("button", { expanded: true }));
  expect(form(folded)).toBe("line");
  folded.unmount();
  removeReaderReads(page);
  page.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "bob" });
  const next = render(pane);
  expect(form(next), "the next reader's item follows the rule").toBe("open");
  next.unmount();
});

interface ThreadReply {
  readonly mutationKey: readonly unknown[];
  readonly request: object;
}

const threadReplyWrite = defineWriteKind<ThreadReply>({
  kept: (value): value is ThreadReply =>
    typeof value === "object" && value !== null && "mutationKey" in value,
  name: "foot-test-thread-reply",
});

type Landing = { readonly subject: string } | { readonly thread: string };

async function replyLands(
  queries: QueryClient,
  landing: Landing,
  answer: () => Promise<unknown> = () => Promise.resolve({})
): Promise<void> {
  const writes = writesOf(queries);
  const shown = {
    label: "Reply",
    made: "sent",
    method: "POST",
    presentation: "indicator",
  } as const;
  await act(async () => {
    await ("subject" in landing
      ? writes.run({
          ...shown,
          detail: null,
          kind: plainWrite,
          subject: landing.subject,
          write: answer,
        })
      : writes.run({
          ...shown,
          detail: { mutationKey: [INBOX_THREAD_SEND, landing.thread], request: {} },
          kind: threadReplyWrite,
          write: answer,
        })
    ).catch(() => undefined);
  });
}

function folding(queries: QueryClient): ReactNode {
  return (
    <Pane queries={queries}>
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId="thread-1"
        unread={false}
      >
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
}

for (const [what, landing] of [
  ["a reply to a question", { subject: replySubject("thread-1") }],
  ["a question back", { subject: clarificationSubject("thread-1") }],
  ["a reply in a comment thread", { thread: "thread-1" }],
] as const) {
  test(`${what} that the reader sent and that lands while no part of its item is drawn opens the item's folded replies when the reader comes back`, async () => {
    const page = client();
    const folded = render(folding(page));
    await userEvent.setup().click(screen.getByRole("button", { expanded: true }));
    expect(form(folded)).toBe("line");
    folded.unmount();
    await replyLands(page, landing);
    const back = render(folding(page));
    try {
      expect(form(back), "the item comes back open at the reply").toBe("open");
    } finally {
      back.unmount();
      writesOf(page).clear();
    }
  });
}

test("a reply that Dispatch refuses leaves the reader's fold of its item as it was", async () => {
  const page = client();
  const folded = render(folding(page));
  await userEvent.setup().click(screen.getByRole("button", { expanded: true }));
  folded.unmount();
  await replyLands(page, { subject: replySubject("thread-1") }, () =>
    Promise.reject(new ApiError(422, { code: "COMMENT_INVALID", error: "no" }))
  );
  const back = render(folding(page));
  try {
    expect(
      writesOf(page)
        .rows()
        .map((write) => write.status),
      "the store holds the refused reply"
    ).toEqual(["refused"]);
    expect(form(back), "the item comes back folded").toBe("line");
  } finally {
    back.unmount();
    writesOf(page).clear();
  }
});

const REPLY_HEIGHT = 100;
const AREA_HEIGHT = 250;
const grown = new Map<number, number>();

function replyHeight(reply: Element): number {
  return grown.get(Number(reply.getAttribute("data-inbox-thread-turn"))) ?? REPLY_HEIGHT;
}

function drawnTurns(area: Element): Element[] {
  return [...area.querySelectorAll("[data-inbox-thread-turn]")];
}

function drawnReplies(
  ids: readonly number[],
  unread: readonly number[],
  author: FootReply["author"] = NEWEST.author,
  order: ThreadOrder = "oldest"
) {
  const newest = ids.at(-1) ?? 0;
  return (
    <FootConversation
      count={ids.length}
      newest={{ ...NEWEST, author, id: `reply-${newest}` }}
      order={order}
      threadId="thread-1"
      unread={unread.includes(newest)}
    >
      {(order === "newest" ? [...ids].reverse() : ids).map((id) => (
        <div
          data-inbox-thread-turn={id}
          data-inbox-thread-unread={unread.includes(id) ? "" : undefined}
          key={id}
        />
      ))}
    </FootConversation>
  );
}

function layReplies(): () => void {
  grown.clear();
  const rect = spyOn(HTMLElement.prototype, "getBoundingClientRect");
  const length = Object.getOwnPropertyDescriptor(Element.prototype, "scrollHeight");
  Object.defineProperty(Element.prototype, "scrollHeight", {
    configurable: true,
    get(this: Element) {
      return 20 + drawnTurns(this).reduce((sum, reply) => sum + replyHeight(reply), 0);
    },
  });
  rect.mockImplementation(function (this: HTMLElement) {
    const box = (top: number, height: number) => new DOMRect(0, top, 300, height);
    const area = this.closest<HTMLElement>("[data-foot-replies]");
    if (area === null) return box(0, 0);
    if (this === area) return box(0, AREA_HEIGHT);
    const turns = drawnTurns(area);
    const above = turns
      .slice(0, turns.indexOf(this))
      .reduce((sum, one) => sum + replyHeight(one), 0);
    return box(12 + above - area.scrollTop, replyHeight(this));
  });
  return () => {
    rect.mockRestore();
    if (length === undefined) Reflect.deleteProperty(Element.prototype, "scrollHeight");
    else Object.defineProperty(Element.prototype, "scrollHeight", length);
  };
}

function repliesArea(view: { container: HTMLElement }): HTMLElement {
  const area = view.container.querySelector<HTMLElement>("[data-foot-replies]");
  if (area === null) throw new Error("the conversation is not open");
  return area;
}

function hears(area: HTMLElement, event: Event): void {
  act(() => {
    area.dispatchEvent(event);
  });
}

function turnWheel(area: HTMLElement): void {
  hears(area, new WheelEvent("wheel", { bubbles: true, cancelable: true }));
}

function scrolled(area: HTMLElement): void {
  hears(area, new Event("scroll"));
}

test("the open conversation starts at the first unread reply", () => {
  const restore = layReplies();
  const view = render(<Pane>{drawnReplies([1, 2, 3, 4, 5, 6], [3, 4, 5, 6])}</Pane>);
  try {
    expect(repliesArea(view).scrollTop).toBe(2 * REPLY_HEIGHT);
  } finally {
    view.unmount();
    restore();
  }
});

for (const [who, scrolls] of [
  ["goes to the first of them while the reader has not moved", false],
  ["stays where the reader scrolled", true],
] as const) {
  test(`when the replies turn out to be unread after it opened, the conversation ${who}`, () => {
    const restore = layReplies();
    const queries = client();
    const pane = (unread: readonly number[]) => (
      <Pane queries={queries}>{drawnReplies([1, 2, 3, 4, 5, 6], unread)}</Pane>
    );
    const view = render(pane([]));
    try {
      const area = repliesArea(view);
      if (scrolls) {
        turnWheel(area);
        area.scrollTop = 40;
        scrolled(area);
      }
      view.rerender(pane([3, 4, 5, 6]));
      expect(area.scrollTop).toBe(scrolls ? 40 : 2 * REPLY_HEIGHT);
    } finally {
      view.unmount();
      restore();
    }
  });
}

for (const [who, author, at, moves] of [
  ["another person's reply leaves a reader who scrolled up in place", NEWEST.author, 100, false],
  ["another person's reply comes into view for a reader at the end", NEWEST.author, 362, true],
  ["the reader's own reply comes into view", { id: "alice", kind: "user" }, 100, true],
] as const) {
  test(`when a reply lands in the open conversation, ${who}`, () => {
    const restore = layReplies();
    const queries = client();
    const pane = (ids: readonly number[], by: typeof NEWEST.author | typeof author) => (
      <Pane queries={queries}>{drawnReplies(ids, [], by as typeof NEWEST.author)}</Pane>
    );
    const view = render(pane([1, 2, 3, 4, 5, 6], NEWEST.author));
    try {
      const area = repliesArea(view);
      area.scrollTop = at;
      scrolled(area);
      view.rerender(pane([1, 2, 3, 4, 5, 6, 7], author));
      expect(area.scrollTop).toBe(moves ? 6 * REPLY_HEIGHT : at);
    } finally {
      view.unmount();
      restore();
    }
  });
}

for (const [where, at, author] of [
  ["where the replies opened, at their end", undefined, NEWEST.author],
  ["who scrolled to the end", 362, NEWEST.author],
  ["who scrolled up", 100, NEWEST.author],
  [
    "who scrolled to the end, also when the replies come from the reader's own login,",
    362,
    { id: "alice", kind: "user" },
  ],
] as const) {
  test(`under Oldest first, replies that land while the reader types in the box leave a reader ${where} where they stand`, async () => {
    const restore = layReplies();
    const queries = client();
    const pane = (ids: readonly number[]) => (
      <Pane queries={queries}>{drawnReplies(ids, [], author as FootReply["author"])}</Pane>
    );
    const view = render(pane([1, 2, 3, 4, 5, 6]));
    try {
      const area = repliesArea(view);
      if (at !== undefined) {
        area.scrollTop = at;
        scrolled(area);
      }
      const stood = area.scrollTop;
      const user = userEvent.setup();
      await user.click(screen.getByRole("textbox", { name: "Box" }));
      await user.keyboard("Noted");
      view.rerender(pane([1, 2, 3, 4, 5, 6, 7]));
      view.rerender(pane([1, 2, 3, 4, 5, 6, 7, 8]));
      expect(area.scrollTop).toBe(stood);
      expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Box" }));
    } finally {
      view.unmount();
      restore();
    }
  });
}

for (const until of ["the box lets go of the focus", "the reader's reply is sent"] as const) {
  test(`under Oldest first, the replies keep their height while replies land as the reader types, until ${until}`, async () => {
    const restore = layReplies();
    const laid = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.matches("[data-foot-replies]") ? 176 : (laid?.get?.call(this) ?? 0);
      },
    });
    const queries = client();
    const pane = (landedAt: number, ids: readonly number[]) => (
      <SendingPane landedAt={landedAt} queries={queries}>
        {drawnReplies(ids, [])}
      </SendingPane>
    );
    const view = render(pane(0, [1, 2]));
    try {
      const area = repliesArea({ container: document.body });
      const user = userEvent.setup();
      await user.click(screen.getByRole("textbox", { name: "Box" }));
      await user.keyboard("Noted");
      view.rerender(pane(0, [1, 2, 3]));
      view.rerender(pane(0, [1, 2, 3, 4]));
      expect(area.style.height, "the height before the replies landed").toBe("176px");
      if (until === "the reader's reply is sent") view.rerender(pane(10, [1, 2, 3, 4]));
      else act(() => screen.getByRole("textbox", { name: "Box" }).blur());
      expect(area.style.height, "the replies take their own height").toBe("");
    } finally {
      view.unmount();
      restore();
    }
  });
}

test("under Newest first the open conversation starts at its newest reply, also when that and earlier replies turn out to be unread", () => {
  const restore = layReplies();
  const queries = client();
  const pane = (unread: readonly number[]) => (
    <Pane queries={queries}>
      {drawnReplies([1, 2, 3, 4, 5, 6], unread, NEWEST.author, "newest")}
    </Pane>
  );
  const view = render(pane([]));
  try {
    const area = repliesArea(view);
    expect(area.scrollTop).toBe(0);
    view.rerender(pane([3, 4, 5, 6]));
    expect(area.scrollTop).toBe(0);
    grown.set(6, 400);
    resized(area.firstElementChild);
    expect(area.scrollTop).toBe(0);
  } finally {
    view.unmount();
    restore();
  }
});

for (const [who, author, at, ends] of [
  [
    "another person's reply leaves the words of a reader who scrolled down in place",
    NEWEST.author,
    2 * REPLY_HEIGHT,
    3 * REPLY_HEIGHT,
  ],
  ["another person's reply comes into view for a reader at the newest", NEWEST.author, 0, 0],
  ["the reader's own reply comes into view", { id: "alice", kind: "user" }, 2 * REPLY_HEIGHT, 0],
] as const) {
  test(`when a reply lands in the conversation under Newest first, ${who}`, () => {
    const restore = layReplies();
    const queries = client();
    const pane = (ids: readonly number[], by: FootReply["author"]) => (
      <Pane queries={queries}>{drawnReplies(ids, [], by, "newest")}</Pane>
    );
    const view = render(pane([1, 2, 3, 4, 5, 6], NEWEST.author));
    try {
      const area = repliesArea(view);
      if (at > 0) turnWheel(area);
      area.scrollTop = at;
      scrolled(area);
      view.rerender(pane([1, 2, 3, 4, 5, 6, 7], author));
      expect(area.scrollTop).toBe(ends);
    } finally {
      view.unmount();
      restore();
    }
  });
}

test("a change of the thread order turns the open conversation around and shows its newest reply, wherever the reader was", () => {
  const restore = layReplies();
  const queries = client();
  const pane = (order: ThreadOrder) => (
    <Pane queries={queries}>{drawnReplies([1, 2, 3, 4, 5, 6], [5, 6], NEWEST.author, order)}</Pane>
  );
  const view = render(pane("oldest"));
  try {
    const area = repliesArea(view);
    turnWheel(area);
    area.scrollTop = 140;
    scrolled(area);
    view.rerender(pane("newest"));
    expect(area.scrollTop).toBe(0);
    turnWheel(area);
    area.scrollTop = 140;
    scrolled(area);
    view.rerender(pane("oldest"));
    expect(area.scrollTop).toBe(area.scrollHeight);
  } finally {
    view.unmount();
    restore();
  }
});

function grow(view: { container: HTMLElement }, reply: number, height: number): void {
  grown.set(reply, height);
  resized(repliesArea(view).firstElementChild);
}

test("a newest reply that grows once the conversation is open keeps its end in view, also while the reader types in the box", async () => {
  const restore = layReplies();
  const view = render(<Pane>{drawnReplies([1, 2, 3, 4, 5, 6], [])}</Pane>);
  try {
    const area = repliesArea(view);
    expect(area.scrollTop).toBe(area.scrollHeight);
    grow(view, 6, 400);
    expect(area.scrollTop).toBe(20 + 5 * REPLY_HEIGHT + 400);

    const user = userEvent.setup();
    await user.click(screen.getByRole("textbox", { name: "Box" }));
    await user.keyboard("Noted, {ArrowLeft}thanks");
    grow(view, 6, 600);
    expect(area.scrollTop).toBe(20 + 5 * REPLY_HEIGHT + 600);
  } finally {
    view.unmount();
    restore();
  }
});

test("the first unread reply stays at the top while a reply above it and the newest reply grow", () => {
  const restore = layReplies();
  const view = render(<Pane>{drawnReplies([1, 2, 3, 4, 5, 6], [3, 4, 5, 6])}</Pane>);
  try {
    grow(view, 1, 300);
    expect(repliesArea(view).scrollTop).toBe(300 + REPLY_HEIGHT);
    grow(view, 6, 500);
    expect(repliesArea(view).scrollTop).toBe(300 + REPLY_HEIGHT);
  } finally {
    view.unmount();
    restore();
  }
});

for (const [what, readerActs] of [
  ["turns the wheel", turnWheel],
  [
    "drags a finger",
    (area: HTMLElement) => hears(area, new TouchEvent("touchmove", { bubbles: true })),
  ],
  [
    "presses the scroll bar",
    (area: HTMLElement) => hears(area, new PointerEvent("pointerdown", { bubbles: true })),
  ],
  [
    "presses Page Up",
    (area: HTMLElement) =>
      hears(area, new KeyboardEvent("keydown", { bubbles: true, key: "PageUp" })),
  ],
  [
    "scrolls it any other way",
    (area: HTMLElement) => {
      area.scrollTop = 140;
      scrolled(area);
    },
  ],
] as const) {
  test(`once the reader ${what}, a reply that grows moves nothing`, () => {
    const restore = layReplies();
    const view = render(<Pane>{drawnReplies([1, 2, 3, 4, 5, 6], [])}</Pane>);
    try {
      const area = repliesArea(view);
      readerActs(area);
      const place = area.scrollTop;
      grow(view, 6, 400);
      expect(area.scrollTop).toBe(place);
    } finally {
      view.unmount();
      restore();
    }
  });
}

test("the reader's own reply stays in place while a reply above it grows", () => {
  const restore = layReplies();
  const queries = client();
  const pane = (ids: readonly number[], author?: FootReply["author"]) => (
    <Pane queries={queries}>{drawnReplies(ids, [], author)}</Pane>
  );
  const view = render(pane([1, 2, 3, 4, 5, 6]));
  try {
    const area = repliesArea(view);
    turnWheel(area);
    area.scrollTop = 100;
    scrolled(area);
    view.rerender(pane([1, 2, 3, 4, 5, 6, 7], { id: "alice", kind: "user" }));
    expect(area.scrollTop).toBe(6 * REPLY_HEIGHT);
    grow(view, 6, 350);
    expect(area.scrollTop).toBe(5 * REPLY_HEIGHT + 350);
  } finally {
    view.unmount();
    restore();
  }
});

function SendingBox({ landedAt }: { landedAt: number }): ReactNode {
  useReplySent("", landedAt, true);
  return <textarea aria-label="Box" />;
}

function SendingPane({
  children,
  landedAt,
  queries,
}: {
  children: ReactNode;
  landedAt: number;
  queries: QueryClient;
}): ReactNode {
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  return (
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <div data-test-column="">
          <section data-inbox-pane-scroller="">
            <div data-test-item="" />
          </section>
          <div data-held-foot-slot="" ref={setSlot} />
        </div>
        <HeldFootSlot value={slot}>
          <HeldFoot held>
            {children}
            <SendingBox landedAt={landedAt} />
          </HeldFoot>
        </HeldFootSlot>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function shownForm(): string | null | undefined {
  return document.querySelector("[data-foot-conversation]")?.getAttribute("data-foot-conversation");
}

for (const replies of ["a conversation the reader folded", "no reply yet"] as const) {
  test(`with ${replies}, a reply the reader sends opens the conversation at that reply, and the reader's next fold holds`, async () => {
    const restore = layReplies();
    sizes.item = 2000;
    const queries = client();
    const mine: FootReply["author"] = { id: "alice", kind: "user" };
    const pane = (
      landedAt: number,
      ids: readonly number[],
      author: FootReply["author"] = NEWEST.author
    ) => (
      <SendingPane landedAt={landedAt} queries={queries}>
        {ids.length === 0 ? null : drawnReplies(ids, [1, 2].slice(0, ids.length - 1), author)}
      </SendingPane>
    );
    const before = replies === "no reply yet" ? [] : [1, 2, 3, 4, 5];
    const view = render(pane(0, before));
    try {
      if (before.length > 0) expect(shownForm()).toBe("line");
      await replyLands(queries, { subject: replySubject("thread-1") });
      view.rerender(pane(10, before));
      view.rerender(pane(10, [...before, 6], mine));
      expect(shownForm()).toBe("open");
      if (before.length > 0)
        expect(repliesArea({ container: document.body }).scrollTop).toBe(5 * REPLY_HEIGHT);
      await userEvent.setup().click(screen.getByRole("button", { expanded: true }));
      expect(shownForm()).toBe("line");
      view.rerender(pane(10, [...before, 6, 7]));
      expect(shownForm()).toBe("line");
    } finally {
      view.unmount();
      writesOf(queries).clear();
      restore();
    }
  });
}

test("the conversation a reply the reader sends opens comes back open until the page loads again", async () => {
  const restore = layReplies();
  sizes.item = 2000;
  const page = client();
  const mine: FootReply["author"] = { id: "alice", kind: "user" };
  const pane = (
    landedAt: number,
    ids: readonly number[],
    queries: QueryClient = page,
    author: FootReply["author"] = NEWEST.author
  ) => (
    <SendingPane landedAt={landedAt} queries={queries}>
      {drawnReplies(ids, [], author)}
    </SendingPane>
  );
  const sent = render(pane(0, [1, 2, 3, 4, 5]));
  try {
    expect(shownForm(), "the rule folds the conversation").toBe("line");
    await replyLands(page, { subject: replySubject("thread-1") });
    sent.rerender(pane(10, [1, 2, 3, 4, 5]));
    sent.rerender(pane(10, [1, 2, 3, 4, 5, 6], page, mine));
    expect(shownForm()).toBe("open");
  } finally {
    sent.unmount();
  }
  const back = render(pane(10, [1, 2, 3, 4, 5, 6], page, mine));
  const reloaded = () => render(pane(10, [1, 2, 3, 4, 5, 6], client(), mine));
  try {
    expect(shownForm(), "the item comes back open").toBe("open");
    back.unmount();
    const fresh = reloaded();
    expect(shownForm(), "a new load of the page follows the rule").toBe("line");
    fresh.unmount();
  } finally {
    writesOf(page).clear();
    restore();
  }
});

test("closed, the line reads the newest reply's author, age and start, the unread mark and the count; open, the count; it and Escape close it", async () => {
  sizes.item = 2000;
  const view = render(conversation(true));
  const line = screen.getByRole("button", { expanded: false });
  expect(line).toHaveTextContent("planner");
  expect(line).toHaveTextContent("The mirror holds the lease for one hour.");
  expect(line.querySelector("[data-foot-line-count] [aria-hidden]")).toHaveTextContent(/^14$/);
  expect(within(line).getByRole("img", { name: "Unread" })).toBeDefined();
  expect(line.querySelector("[data-icon]")).toHaveAttribute("data-icon", "chevron-up");

  const user = userEvent.setup();
  await user.click(line);
  const open = screen.getByRole("button", { expanded: true });
  expect(open.querySelector("[data-icon]")).toHaveAttribute("data-icon", "chevron-down");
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

test("closed, the line of a deleted newest reply reads the words its turn draws, who deleted it and when, and counts it", () => {
  sizes.item = 2000;
  const view = render(
    <Pane>
      <FootConversation
        count={14}
        newest={{
          ...NEWEST,
          body: "",
          deleted: { at: "2026-09-09T02:05:00Z", by: { id: "bob", kind: "user" } },
        }}
        order="oldest"
        threadId="thread-1"
        unread={false}
      >
        <p>The newest replies</p>
      </FootConversation>
    </Pane>
  );
  const line = screen.getByRole("button", { expanded: false });
  expect(line).toHaveTextContent("planner");
  expect(line.querySelector("[data-post-deleted]")).toHaveTextContent(/^Deleted by bob · /);
  expect(line.querySelector("[data-foot-line-count] [aria-hidden]")).toHaveTextContent(/^14$/);
  view.unmount();
});

function withReplyControls(): ReactNode {
  return (
    <Pane>
      <FootConversation
        count={14}
        newest={NEWEST}
        order="oldest"
        threadId="thread-1"
        unread={false}
      >
        <button type="button">Copy reference</button>
        <a href="#lease">The lease window</a>
      </FootConversation>
    </Pane>
  );
}

for (const [role, name] of [
  ["button", "Copy reference"],
  ["link", "The lease window"],
] as const) {
  test(`Escape on a reply's ${role} folds the conversation and puts the focus on its line, with no scroll`, async () => {
    const view = render(withReplyControls());
    const focused = spyOn(HTMLElement.prototype, "focus");
    try {
      act(() => screen.getByRole(role, { name }).focus());
      focused.mockClear();
      await userEvent.setup().keyboard("{Escape}");
      expect(form(view)).toBe("line");
      expect(document.activeElement).toBe(screen.getByRole("button", { expanded: false }));
      expect(focused.mock.calls).toEqual([[{ preventScroll: true }]]);
    } finally {
      focused.mockRestore();
      view.unmount();
    }
  });
}

test("Escape on a reply's link folds the conversation, and a listener on the document, as a document's side panel has, hears nothing of it", async () => {
  const heard: string[] = [];
  const hear = (event: Event) => {
    if (event instanceof KeyboardEvent) heard.push(event.key);
  };
  document.addEventListener("keydown", hear);
  const view = render(withReplyControls());
  try {
    act(() => screen.getByRole("link", { name: "The lease window" }).focus());
    await userEvent.setup().keyboard("{Escape}");
    expect(form(view)).toBe("line");
    expect(heard).toEqual([]);
  } finally {
    document.removeEventListener("keydown", hear);
    view.unmount();
  }
});

test("a pane that gets too short for the conversation puts the focus of a reply's control on the line", () => {
  const view = render(withReplyControls());
  try {
    act(() => screen.getByRole("link", { name: "The lease window" }).focus());
    sizes.pane = 500;
    resized(column(view));
    expect(form(view)).toBe("line");
    expect(document.activeElement).toBe(screen.getByRole("button", { expanded: false }));
  } finally {
    view.unmount();
  }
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

for (const order of ["oldest", "newest"] as const) {
  test(`in the pane's foot an ask's replies and the app's fold follow the reader's order, ${order} first`, async () => {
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
                  <AskThread ask={ASK} framed order={order} showComposer={false} thread={thread} />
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
      const inOrder = (places: readonly number[]) =>
        (order === "newest" ? [...places].reverse() : places).map(
          (place) => `Reply number ${place}`
        );
      expect(shown()).toEqual(inOrder([5, 6]));
      const foldComesLast =
        (foot.querySelector("[data-reply]")?.compareDocumentPosition(fold) ?? 0) &
        Node.DOCUMENT_POSITION_FOLLOWING;
      expect(foldComesLast !== 0, "the fold stands at the end of the earlier replies").toBe(
        order === "newest"
      );
      await user.click(fold);
      expect(shown()).toEqual(inOrder([1, 2, 3, 4, 5, 6]));
      expect(within(foot).getByRole("button", { name: "Show fewer replies" })).toBeDefined();
    } finally {
      view.unmount();
      host.remove();
    }
  });
}

test("a closed conversation whose newest reply stands whole above it names itself and its count, not that reply, and keeps its unread dot", () => {
  const drawn = (newestAbove: boolean) =>
    render(
      <MemoryRouter>
        <QueryClientProvider client={client()}>
          <div data-held-foot="">
            <FootConversation
              count={14}
              newest={NEWEST}
              newestAbove={newestAbove}
              order="oldest"
              threadId="thread-1"
              unread
            >
              <p>The newest replies</p>
            </FootConversation>
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
  const above = drawn(true);
  const line = above.container.querySelector<HTMLElement>("[data-foot-line]");
  expect(line?.querySelector("[data-foot-line-text]")?.textContent).toBe(CONVERSATION_WORD);
  expect(line?.querySelector("[data-foot-line-count]")?.textContent).toContain("14");
  expect(line?.hasAttribute("data-foot-line-unread")).toBe(true);
  above.unmount();

  const below = drawn(false);
  expect(
    below.container.querySelector("[data-foot-line-text]")?.textContent,
    "without a report above, the line names the newest reply"
  ).not.toBe(CONVERSATION_WORD);
  below.unmount();
});
