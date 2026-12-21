import { afterAll, afterEach, expect, spyOn, test } from "bun:test";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { expectCutByline } from "../../__tests__/cut-byline";
import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { AskBlockCard } from "../doc/AskBlockCard";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { CUT_LINE_INK_MUTED_STRONG } from "../refs/byline-classes";
import { relativeTimeLabel } from "../refs/relative-time";
import { AskCompletionCard } from "./AskCompletionCard";
import { AskHeader, askStateLabel } from "./AskHeader";
import { Body } from "./ask-body-fixture";
import { ASK_LINE_WORDS } from "./ask-body-words";

/** Every header here names a session, which reads the registry; no test turns on a live one. */
const listAgents = spyOn(api, "listAgents");
const getAsk = spyOn(api, "getAsk");

afterEach(() => {
  listAgents.mockReset();
  getAsk.mockReset();
});

afterAll(() => {
  listAgents.mockRestore();
  getAsk.mockRestore();
});

const asker = {
  id: "01a086ad",
  kind: "session",
  origin: { session_title: "Architect for CORE-1" },
  owner: "sjawhar",
} as const;

const ask: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_id: null,
  author: asker,
  created_at: "2026-09-10T09:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "blocking",
};

const answeredAsk: Ask = {
  ...ask,
  answer: {
    at: "2026-09-10T11:00:00Z",
    selected: ["Ship"],
    text: "Ship it after the fix lands.",
    user: "alice",
  },
  state: "answered",
};

const resolvedAsk: Ask = {
  ...ask,
  resolution: {
    actor: { id: "alice", kind: "user" },
    at: "2026-09-10T11:00:00Z",
    kind: "resolved",
    reason: "No longer needed.",
  },
  state: "resolved",
};

function renderCard(node: ReactNode) {
  listAgents.mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
  return view;
}

/** The one header a surface draws, which every assertion here reads by its own attributes and
 *  by the text it draws. */
function header(container: HTMLElement): HTMLElement {
  const found = container.querySelectorAll<HTMLElement>("[data-ask-header]");
  expect(found).toHaveLength(1);
  const one = found[0];
  if (one === undefined) throw new Error("no ask header");
  return one;
}

/** The state labels a header draws, as their text. */
function labels(head: HTMLElement): string[] {
  return [...head.querySelectorAll("[data-ask-state-label]")].map((label) => label.textContent);
}

test("the state label's words are one function of the state, and of a resolved ask's resolution", () => {
  expect(askStateLabel("open", undefined)).toBe("Open");
  expect(askStateLabel("answered", undefined)).toBe("Answered");
  expect(askStateLabel("resolved", undefined)).toBe("Resolved");
  const closing = { actor: asker, at: "2026-09-10T11:00:00Z", reason: "" };
  expect(askStateLabel("resolved", { ...closing, kind: "withdrawn" })).toBe("Withdrawn");
  expect(askStateLabel("resolved", { ...closing, kind: "declined" })).toBe("Declined");
  expect(askStateLabel("closed", undefined)).toBe("Closed");
});

test("the Inbox card draws an open ask's state label as text", () => {
  const view = renderCard(<AskHeader ask={ask} place="card" />);
  try {
    const head = header(view.container);
    expect(head.dataset.askState).toBe("open");
    expect(labels(head)).toEqual(["Open"]);
  } finally {
    view.unmount();
  }
});

test("the card says when it was asked in one time, short under 32rem of body and long wider, and a record says it long", () => {
  const at = new Date(ask.created_at);
  const now = at.getTime() + 23 * 60 * 60_000;
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const card = renderCard(<AskHeader ask={ask} place="card" />);
  const record = renderCard(
    <AskCompletionCard artifactSlug={undefined} ask={answeredAsk} edits={[]} />
  );
  try {
    const times = header(card.container).querySelectorAll("time");
    expect(times).toHaveLength(1);
    const time = times[0];
    // The instant is the ask's in either form, and its tooltip says it whole.
    expect(time?.dateTime).toBe(ask.created_at);
    expect(time?.title).toBe(at.toLocaleString());
    const long = time?.querySelector('[data-time-form="long"]');
    const short = time?.querySelector('[data-time-form="short"]');
    expect(long?.textContent).toBe(relativeTimeLabel(at, now, "long"));
    expect(short?.textContent).toBe(relativeTimeLabel(at, now, "short"));
    // The container query of the ask body's own width shows one and takes the other out.
    expect(long?.className).toBe("@max-[32rem]/ask-body:hidden");
    expect(short?.className).toBe("hidden @max-[32rem]/ask-body:inline");
    // A record's line wraps as text does and says the long form alone.
    const recordTime = header(record.container).querySelector("time");
    expect(recordTime?.textContent).toBe(relativeTimeLabel(at, now, "long"));
    expect(recordTime?.querySelector("[data-time-form]")).toBeNull();
  } finally {
    card.unmount();
    record.unmount();
    nowSpy.mockRestore();
  }
});

test("the answered record draws the urgency mark, the asker's name and the copy control", () => {
  const view = renderCard(
    <AskCompletionCard artifactSlug={undefined} ask={answeredAsk} edits={[]} />
  );
  try {
    const head = header(view.container);
    expect(head.dataset.askUrgency).toBe("blocking");
    expect(head.dataset.askState).toBe("answered");
    expect(head.dataset.askAsker).toBe("Architect for CORE-1 (for sjawhar)");
    expect(head.dataset.askAt).toBe("2026-09-10T09:00:00Z");
    expect(head.dataset.askCopy).toBe("dispatch://CORE-1/ask/ask-1");
    expect(within(head).getByText("BLOCKING")).toBeDefined();
    expect(labels(head)).toEqual(["Answered"]);
    expect(within(head).getByRole("link", { name: "Architect for CORE-1" })).toBeDefined();
    expect(
      within(head).getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("the resolved record draws the urgency mark and the copy control beside its state", () => {
  const view = renderCard(
    <AskCompletionCard artifactSlug={undefined} ask={resolvedAsk} edits={[]} />
  );
  try {
    const head = header(view.container);
    expect(head.dataset.askUrgency).toBe("blocking");
    expect(head.dataset.askState).toBe("resolved");
    expect(head.dataset.askAsker).toBe("Architect for CORE-1 (for sjawhar)");
    expect(head.dataset.askAt).toBe("2026-09-10T09:00:00Z");
    expect(head.dataset.askCopy).toBe("dispatch://CORE-1/ask/ask-1");
    expect(within(head).getByText("BLOCKING")).toBeDefined();
    expect(within(head).getByTestId("ask-resolution-badge").textContent).toBe("Resolved");
    expect(labels(head)).toEqual(["Resolved"]);
    expect(
      within(head).getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toBeDefined();
  } finally {
    view.unmount();
  }
});

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    bullet_list: { content: "list_item+", group: "block" },
    list_item: { content: "paragraph+" },
    ask: {
      attrs: {
        answer: { default: undefined },
        answered_at: { default: undefined },
        answered_by: { default: undefined },
        blockId: { default: null },
        copied_from: { default: undefined },
        copied_from_document: { default: undefined },
        invalid: { default: undefined },
        multiple: { default: false },
        selected: { default: undefined },
        state: { default: "open" },
        urgency: { default: "med" },
      },
      content: "paragraph+ bullet_list?",
      group: "block",
    },
  },
});

function askNode(attrs: Record<string, unknown>): ProseMirrorNode {
  return schema.node("ask", { blockId: "b-1", ...attrs }, [
    schema.node("paragraph", undefined, [schema.text("Should we ship?")]),
    schema.node("bullet_list", undefined, [
      schema.node("list_item", undefined, [
        schema.node("paragraph", undefined, [schema.text("Ship")]),
      ]),
    ]),
  ]);
}

test("a decision block with no ask row shows one header with the fields its attributes hold", () => {
  const section = document.createElement("section");
  const head = document.createElement("div");
  const foot = document.createElement("div");
  section.append(head, foot);
  document.body.append(section);
  const host: AskBlockHost = {
    footer: foot,
    header: head,
    key: 1,
    node: askNode({
      answer: "Ship it after the fix lands.",
      answered_at: "2026-09-10T11:00:00Z",
      answered_by: "bob",
      selected: ["Ship"],
      state: "answered",
      urgency: "high",
    }),
  };
  const view = renderCard(
    <AskBlockCard
      ask={undefined}
      detached
      host={host}
      inBody={false}
      owner={undefined}
      readOnly
      rowResolution={false}
    />
  );
  try {
    const drawn = header(section);
    // The block's own attributes hold its urgency, its state and who answered it there - and no
    // asker, no time it was asked and no reference, so the header claims none of them.
    expect(drawn.dataset.askUrgency).toBe("high");
    expect(drawn.dataset.askState).toBe("answered");
    expect(drawn.dataset.askAsker).toBeUndefined();
    expect(drawn.dataset.askAt).toBeUndefined();
    expect(drawn.dataset.askCopy).toBeUndefined();
    expect(drawn.querySelector('[aria-label^="Copy reference"]')).toBeNull();
    expect(drawn.querySelector("[data-dispatch-ask-asked]")).toBeNull();
    expect(within(drawn).getByText("High")).toBeDefined();
    expect(labels(drawn)).toEqual(["Answered"]);
    expect(drawn.textContent).toContain("Answered by bob");
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    section.remove();
  }
});

/** A session whose write's title runs past any line a block's header gives it. */
const longAsker = {
  ...asker,
  origin: { session_title: "Architect for CORE-1 reviewing every decision block of the rollout" },
} as const;

/** `node` as an Inbox result draws it, under `generation`, or as any other surface does where
 *  `generation` is undefined. */
function inResult(
  node: ReactNode,
  queryClient: QueryClient,
  generation: string | undefined
): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {generation === undefined ? (
          node
        ) : (
          <InboxOpenGenerationContext value={generation}>
            <InboxOpenPaintScope threadId="ask-1">{node}</InboxOpenPaintScope>
          </InboxOpenGenerationContext>
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** A block's header as an Inbox result draws it, under `generation`, or as any other surface
 *  does where `generation` is undefined. */
function blockHeader(queryClient: QueryClient, generation: string | undefined): ReactNode {
  return inResult(
    <AskHeader ask={{ ...ask, author: longAsker }} place="block" />,
    queryClient,
    generation
  );
}

// "Asked by" cuts its one line. Inside an Inbox result the name is a box of its own, which the
// line's ellipsis would hide whole, so the line is a row that draws as `main` draws the line
// (`expectCutByline`).
test("inside an Inbox result a block's long \"Asked by\" name is cut in a box of its own, in the header's ink, its words in the link's colour and underline, from the same first letters, and the link keeps its element and focus through a reselection", () => {
  listAgents.mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const base = render(blockHeader(queryClient, undefined));
  const view = render(blockHeader(queryClient, "1"));
  try {
    const named = (root: HTMLElement) =>
      within(header(root)).getByRole("link", { name: longAsker.origin.session_title });
    const link = named(view.container);
    const box = expectCutByline({
      baseLink: named(base.container),
      ink: CUT_LINE_INK_MUTED_STRONG,
      link,
      words: `${ASK_LINE_WORDS.asked_by} `,
    });
    // The header's words are drawn in the ink the row hands the box's ellipsis.
    expect(header(view.container).className).toContain("text-ink-muted-strong");

    act(() => link.focus());
    view.rerender(blockHeader(queryClient, "2"));
    // A new generation builds the box again, tagged for it, inside the link the reader holds.
    expect(named(view.container) === link).toBe(true);
    expect(document.activeElement === link).toBe(true);
    const rebuilt = link.querySelector<HTMLElement>(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`);
    expect(rebuilt === box).toBe(false);
    expect(rebuilt?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("2", "ask-1"));
  } finally {
    base.unmount();
    view.unmount();
    queryClient.clear();
  }
});

/** The ask body's card asked by `longAsker`, drawn outside any Inbox result (`base`) and inside
 *  one under generation "1" (`view`), with each one's one asker clamp (`clampOf`). */
function drawnCards() {
  listAgents.mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const card = (generation: string | undefined) =>
    inResult(<Body ask={{ ...ask, author: longAsker }} />, queryClient, generation);
  const base = render(card(undefined));
  const view = render(card("1"));
  const clampOf = (root: HTMLElement) => {
    const found = header(root).querySelectorAll<HTMLElement>("[data-ask-asker-name]");
    expect(found).toHaveLength(1);
    return found[0] as HTMLElement;
  };
  const unmount = () => {
    base.unmount();
    view.unmount();
    queryClient.clear();
  };
  return { base, card, clampOf, unmount, view };
}

// The card's asker is one line its clamp cuts, with the whole name as the clamp's title. Inside an
// Inbox result the clamp is the name's text box itself, so the box Chromium times keeps the
// clamp, the title and the words drawn outside.
test("inside an Inbox result a card's asker clamp keeps the classes it has outside, and holds the session's name as words, as outside", () => {
  const { base, clampOf, unmount, view } = drawnCards();
  try {
    const outside = clampOf(base.container);
    const clamp = clampOf(view.container);
    expect(clamp.className).toBe(outside.className);
    expect(clamp.querySelector("*")).toBeNull();
    expect(clamp.textContent).toBe(longAsker.origin.session_title);
  } finally {
    unmount();
  }
});

test("inside an Inbox result the session name's text box is the card's asker clamp, titled with the whole name, and it is built again inside the control the reader holds for a new generation", () => {
  const { base, card, clampOf, unmount, view } = drawnCards();
  try {
    const outside = clampOf(base.container);
    expect(outside.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)).toBe(false);
    expect(outside.title).toBe(
      `${longAsker.origin.session_title} (for ${longAsker.owner}) · ${longAsker.id}`
    );
    const words = within(header(view.container)).getByText(longAsker.origin.session_title, {
      exact: true,
    });
    expect(words.title).toBe(outside.title);
    const clamp = clampOf(view.container);
    expect(words === clamp).toBe(true);
    expect(clamp.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)).toBe(true);
    expect(clamp.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("1", "ask-1"));
    const untagged = clamp.cloneNode(true) as HTMLElement;
    untagged.removeAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE);
    untagged.removeAttribute("elementtiming");
    expect(untagged.outerHTML).toBe(outside.outerHTML);

    const control = clamp.closest("button");
    if (control === null) throw new Error("the asker's name is in no control");
    act(() => control.focus());
    view.rerender(card("2"));
    const rebuilt = clampOf(view.container);
    expect(rebuilt === clamp).toBe(false);
    expect(rebuilt.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("2", "ask-1"));
    expect(rebuilt.closest("button") === control).toBe(true);
    expect(document.activeElement === control).toBe(true);
  } finally {
    unmount();
  }
});
