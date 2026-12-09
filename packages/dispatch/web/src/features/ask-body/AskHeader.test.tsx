import { afterAll, afterEach, expect, spyOn, test } from "bun:test";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import { AskBlockCard } from "../doc/AskBlockCard";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { AskCard } from "../inbox/AskCard";
import { thread as askThread } from "../inbox/ask-card-fixture";
import { relativeTimeLabel } from "../refs/relative-time";
import { AskCompletionCard } from "./AskCompletionCard";
import { askStateLabel } from "./AskHeader";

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

test("a record says when it was asked in its long form alone", () => {
  const at = new Date(ask.created_at);
  const now = at.getTime() + 23 * 60 * 60_000;
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const record = renderCard(
    <AskCompletionCard artifactSlug={undefined} ask={answeredAsk} edits={[]} />
  );
  try {
    // A record's own line says the long form alone: the card's head and byline say the rest
    // (`inbox/AskFrameHead.tsx`, `ask-body/AskBody.tsx`'s byline).
    const recordTime = record.container.querySelector("[data-ask-body] time");
    expect(recordTime?.textContent).toBe(relativeTimeLabel(at, now, "long"));
    expect(recordTime?.querySelector("[data-time-form]")).toBeNull();
  } finally {
    record.unmount();
    nowSpy.mockRestore();
  }
});

// The fields a record drew in its own header stand in the card this part frames around it: the
// state in the card's head, once, where the urgency word stands while the ask is open
// (`inbox/AskFrameHead.tsx`; CR-1 and CR-3), who asked and when in the body's byline over the
// record (the design's Part 2, 9.2 row 4), and the ask's reference in the head's "⋯" menu,
// where the card's copy handles stand.
function cardOf(ask: Ask) {
  return renderCard(
    <AskCard
      ask={ask}
      getAskThread={async () => askThread(ask)}
      head={{ issueLine: false }}
      initialThread={askThread(ask)}
    />
  );
}

/** The card's head, which the record stands under. */
function headOf(container: HTMLElement): HTMLElement {
  const head = container.querySelector<HTMLElement>("[data-ask-card-head]");
  if (head === null) throw new Error("the card drew no head");
  return head;
}

test("the answered record keeps the card's state once, who asked and the copy control", async () => {
  const user = userEvent.setup();
  const view = cardOf(answeredAsk);
  try {
    const head = headOf(view.container);
    // The state stands where the urgency word stands while the ask is open, and once (CR-1,
    // CR-3): the record under the head draws no badge of its own.
    expect(head.querySelector("[data-ask-state]")?.textContent).toBe("Answered");
    expect(head.querySelector("[data-ask-urgency]")).toBeNull();
    expect(view.container.querySelectorAll("[data-ask-state]")).toHaveLength(1);
    const byline = view.container.querySelector<HTMLElement>("[data-ask-byline]");
    if (byline === null) throw new Error("the card drew no byline");
    // The asker's name is the byline's agent name. `SessionName`'s `WordRuns` draws each word as
    // a box of its own and clips each word past the run's edge to nothing, so the cut ends after
    // a whole word: the name is that element's whole text, not one text node's.
    await waitFor(() =>
      expect(byline.querySelector("[data-agent-name]")?.textContent).toContain(
        "Architect for CORE-1"
      )
    );
    expect(byline.querySelector("time")?.dateTime).toBe("2026-09-10T09:00:00Z");
    await user.click(within(head).getByRole("button", { name: /^More for / }));
    expect(
      within(head).getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("the resolved record keeps how it closed once in the card's head, and the copy control", async () => {
  const user = userEvent.setup();
  const view = cardOf(resolvedAsk);
  try {
    const head = headOf(view.container);
    expect(head.querySelector("[data-ask-state]")?.textContent).toBe("Resolved");
    expect(head.querySelector("[data-ask-urgency]")).toBeNull();
    // No badge under the head: how it closed is the head's word and the record's sentence (CR-3).
    expect(view.container.querySelectorAll('[data-testid="ask-resolution-badge"]')).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-ask-state]")).toHaveLength(1);
    await user.click(within(head).getByRole("button", { name: /^More for / }));
    expect(
      within(head).getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toBeDefined();
  } finally {
    view.unmount();
  }
});

test.each([
  ["answered", answeredAsk, "Answered by alice"],
  ["resolved", resolvedAsk, "Resolved by alice"],
] as const)(
  "a %s record keeps one creation fact and its separate action fact, with or without a card",
  async (_state, settled, action) => {
    for (const at of [ask.created_at, "2026-09-10T11:00:00Z"]) {
      const dated: Ask = {
        ...settled,
        answer: settled.answer === null ? null : { ...settled.answer, at },
        ...(settled.resolution === undefined ? {} : { resolution: { ...settled.resolution, at } }),
      };
      for (const framed of [false, true]) {
        const view = framed
          ? cardOf(dated)
          : renderCard(<AskCompletionCard artifactSlug={undefined} ask={dated} edits={[]} />);
        try {
          const meta = view.container.querySelector<HTMLElement>("[data-ask-record-meta]");
          if (meta === null) throw new Error("the settled record drew no metadata");
          await waitFor(() => expect(meta.textContent).toContain(action));
          expect([...meta.querySelectorAll("time")].map((time) => time.dateTime)).toEqual(
            framed ? [at] : [ask.created_at, at]
          );
          expect(meta.textContent?.startsWith("Asked ")).toBe(!framed);
          expect(meta.textContent).not.toMatch(/^\s*·|·\s*$/);
          const byline = view.container.querySelector("[data-ask-byline]");
          if (framed) {
            expect(byline?.querySelector("time")?.dateTime).toBe(ask.created_at);
          } else {
            expect(byline).toBeNull();
          }
          expect(
            view.container.querySelectorAll(`time[datetime="${ask.created_at}"]`)
          ).toHaveLength(at === ask.created_at ? 2 : 1);
        } finally {
          view.unmount();
        }
      }
    }
  }
);

test("an approval head uses the request's persisted answer and reviewed version", () => {
  const answer = answeredAsk.answer;
  if (answer === null) throw new Error("The answered fixture has no answer");
  for (const [choice, word] of [
    ["Approve", "Approved v7"],
    ["Request changes", "Changes requested"],
    ["A future option", "Answered"],
  ] as const) {
    const input: Ask = {
      ...answeredAsk,
      kind: "approval",
      options: [{ label: choice }],
      approval: {
        artifact_id: "artifact-1",
        name: "spec.md",
        version: 7,
        requested_version: 3,
        documents: [
          {
            artifact_id: "artifact-1",
            name: "spec.md",
            version: 7,
            requested_version: 3,
          },
        ],
      },
      answer: { ...answer, selected: [choice] },
    };
    const view = cardOf(input);
    try {
      expect(headOf(view.container).querySelector("[data-ask-state]")?.textContent).toBe(word);
      expect(view.getByRole("img", { name: "Selected" })).toBeTruthy();
      expect(view.queryByText("Other", { exact: true })).toBeNull();
    } finally {
      view.unmount();
    }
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
