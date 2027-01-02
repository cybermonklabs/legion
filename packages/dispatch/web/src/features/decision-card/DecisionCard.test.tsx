import { expect, mock, test } from "bun:test";
import type { DecisionEntry } from "@legion/contracts";
import { act, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { precedes } from "../../__tests__/document-order";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { lateEndings } from "../../__tests__/late-endings";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { POST_MARK_WORDS } from "../refs/post-marks";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { DISCARD_LABEL } from "../writes/write-words";
import { fromEntry } from "./adapters";
import {
  type CardChangeAct,
  type CardDecision,
  type CardKeepAct,
  type CardPalette,
  type CardPaths,
  DecisionCard,
  type DecisionTextRenderer,
} from "./DecisionCard";
import {
  DECISION_ACT_WORDS,
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
  DECISION_LINK_WORDS,
  DECISION_STATE_WORDS,
} from "./decision-card-words";
import { decisionRef, KEY } from "./decision-fixture";

const PATHS: CardPaths = {
  ask: (id) => `/issues/CORE-1/asks/${id}`,
  statement: (link) => `/issues/CORE-1/spec#b-${link.block_id}`,
};

const renderText: DecisionTextRenderer = (text) => (
  <p data-testid="decision-words">{text.markdown}</p>
);

function drawCard(
  decision: CardDecision,
  {
    authorLine = false,
    change,
    keep,
    palette,
  }: {
    authorLine?: boolean;
    change?: CardChangeAct;
    keep?: CardKeepAct;
    palette?: CardPalette;
  } = {}
) {
  const view = render(
    <MemoryRouter>
      <DecisionCard
        authorLine={authorLine}
        change={change}
        decision={decision}
        heading={decision.heading}
        keep={keep}
        palette={palette}
        paths={PATHS}
        renderText={renderText}
      >
        {decision.heading}
      </DecisionCard>
    </MemoryRouter>
  );
  const card = view.container.querySelector<HTMLElement>("[data-decision-card]");
  if (card === null) throw new Error("the card drew no root marked data-decision-card");
  return { card, view };
}

const WHOLE: CardDecision = {
  asks: [],
  changed_at: "2026-11-01T00:00:00Z",
  heading: "Store notices in a table",
  kind: "agent",
  links: [
    {
      block_id: "p1",
      changed_since_tie: true,
      created_at: "2026-11-02T00:00:00Z",
      stale: true,
      text: "Notices are stored.\nEach in a row.",
    },
    {
      block_id: "p2",
      changed_since_tie: false,
      created_at: "2026-11-02T00:00:00Z",
      stale: false,
      text: "Old rows expire.",
    },
  ],
  replaced: false,
  text: "## Store notices in a table\n\nA table keeps them queryable.",
  uncertainty_reason: "The index may be slow.",
  unsure: true,
  waiting_review: true,
};

const KEEP: CardKeepAct = { error: null, keep: () => {}, pending: false };
const CHANGE: CardChangeAct = {
  change: () => {},
  error: null,
  pending: false,
  quote: "A table keeps them queryable.",
};

test("the first line is the bullet, the heading, and the kind and the time at its right end", () => {
  const { card, view } = drawCard(WHOLE);
  try {
    const bullet = card.querySelector("[data-decision-bullet]");
    const heading = within(card).getByRole("heading", { name: WHOLE.heading });
    const kind = within(card).getByText(DECISION_KIND_WORDS.agent);
    const time = card.querySelector("time");
    expect(bullet).not.toBeNull();
    expect(time?.getAttribute("datetime")).toBe("2026-11-01T00:00:00Z");
    for (const [first, second] of [
      [bullet, heading],
      [heading, kind],
      [kind, time],
    ] as const) {
      expect(first !== null && second !== null && precedes(first, second)).toBe(true);
    }
  } finally {
    view.unmount();
  }
});

test("the level of uncertainty and its reason stand under the text", () => {
  const { card, view } = drawCard(WHOLE);
  try {
    const level = within(card).getByText(DECISION_LINE_WORDS.unsure);
    const reason = within(card).getByText("The index may be slow.");
    expect(precedes(within(card).getByTestId("decision-words"), level)).toBe(true);
    expect(precedes(level, reason)).toBe(true);
  } finally {
    view.unmount();
  }
});

test("each statement is a link by its first line, with Changed since and out of date, and never by its block's id", () => {
  const { card, view } = drawCard(WHOLE);
  try {
    const links = within(card)
      .getAllByRole("link")
      .map((link) => [link.textContent, link.getAttribute("href")]);
    expect(links).toEqual([
      ["Notices are stored.", "/issues/CORE-1/spec#b-p1"],
      ["Old rows expire.", "/issues/CORE-1/spec#b-p2"],
    ]);
    expect(within(card).getAllByText(DECISION_LINK_WORDS.changed_since)).toHaveLength(1);
    expect(within(card).getAllByText(DECISION_LINK_WORDS.out_of_date)).toHaveLength(1);
    expect(card.textContent).not.toContain("Block");
    expect(card.textContent).not.toContain("Shaped in the spec:");
  } finally {
    view.unmount();
  }
});

test("a statement with no words is a link by the card's word for it, with Changed since and out of date", () => {
  const nameless: CardDecision = {
    ...WHOLE,
    links: [
      ...WHOLE.links,
      {
        block_id: "p3",
        changed_since_tie: true,
        created_at: "2026-11-02T00:00:00Z",
        stale: true,
        text: undefined,
      },
      {
        block_id: "p4",
        changed_since_tie: false,
        created_at: "2026-11-02T00:00:00Z",
        stale: false,
        text: "",
      },
    ],
  };
  const { card, view } = drawCard(nameless);
  try {
    const links = within(card).getAllByRole("link");
    expect(links.map((link) => [link.textContent, link.getAttribute("href")])).toEqual([
      ["Notices are stored.", "/issues/CORE-1/spec#b-p1"],
      ["Old rows expire.", "/issues/CORE-1/spec#b-p2"],
      [DECISION_LINK_WORDS.statement, "/issues/CORE-1/spec#b-p3"],
      [DECISION_LINK_WORDS.statement, "/issues/CORE-1/spec#b-p4"],
    ]);
    const stale = links[2]?.closest("li");
    if (stale === null || stale === undefined) throw new Error("the nameless link is in no item");
    expect(within(stale).getByText(DECISION_LINK_WORDS.changed_since)).toBeDefined();
    expect(within(stale).getByText(DECISION_LINK_WORDS.out_of_date)).toBeDefined();
    const fresh = links[3]?.closest("li");
    if (fresh === null || fresh === undefined) throw new Error("the nameless link is in no item");
    expect(within(fresh).queryByText(DECISION_LINK_WORDS.out_of_date)).toBeNull();
    expect(card.textContent).not.toContain("p3");
    expect(card.textContent).not.toContain("p4");
    expect(card.textContent).not.toContain("Block");
  } finally {
    view.unmount();
  }
});

test("a tie to a comment is a link by the comment's first line, and a deleted one is the word Deleted and no link", () => {
  const tied: CardDecision = {
    ...WHOLE,
    links: [
      {
        changed_since_tie: false,
        created_at: "2026-11-02T00:00:00Z",
        ref: `dispatch://${KEY}/comment/c1`,
        stale: false,
        text: "The ledger replays once.\nAt 03:00.",
      },
      {
        changed_since_tie: false,
        created_at: "2026-11-02T00:00:00Z",
        deleted: true,
        ref: `dispatch://${KEY}/comment/c2`,
        stale: false,
      },
    ],
  };
  const { card, view } = drawCard(tied);
  try {
    const items = [...card.querySelectorAll("[data-decision-statements] > li")];
    expect(items.map((item) => item.textContent)).toEqual([
      "The ledger replays once.",
      POST_MARK_WORDS.deleted,
    ]);
    expect(items[0]?.querySelector("a")?.textContent).toBe("The ledger replays once.");
    expect(items[1]?.querySelector("a")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a statement's link reads its first line as plain words", async () => {
  await warmMarkdownRenderer();
  const { card, view } = drawCard({
    ...WHOLE,
    links: [
      {
        block_id: "p1",
        changed_since_tie: false,
        created_at: "2026-11-02T00:00:00Z",
        stale: false,
        text: "**Warm** the [index](https://example.test/index) first.\nThen cut.",
      },
    ],
  });
  try {
    const link = await within(card).findByRole("link", { name: "Warm the index first." });
    expect(link.getAttribute("href")).toBe("/issues/CORE-1/spec#b-p1");
    expect(card.textContent).not.toContain("**");
    expect(card.textContent).not.toContain("Then cut.");
  } finally {
    view.unmount();
  }
});

test("a person's decision links each ask it answers", () => {
  const { card, view } = drawCard({
    ...WHOLE,
    asks: ["ask-1", "ask-2"],
    kind: "person",
    waiting_review: false,
  });
  try {
    expect(within(card).getByText(DECISION_KIND_WORDS.person)).toBeDefined();
    expect(
      within(card)
        .getAllByRole("link", { name: DECISION_LINK_WORDS.the_ask })
        .map((link) => link.getAttribute("href"))
    ).toEqual(["/issues/CORE-1/asks/ask-1", "/issues/CORE-1/asks/ask-2"]);
  } finally {
    view.unmount();
  }
});

test("the state word is the decision's own", () => {
  const states: readonly [CardDecision, string][] = [
    [WHOLE, DECISION_STATE_WORDS.waiting_review],
    [
      { ...WHOLE, kept_by: { id: "alice", kind: "user" }, waiting_review: false },
      `${DECISION_STATE_WORDS.kept_by} alice`,
    ],
    [{ ...WHOLE, replaced: true, waiting_review: false }, DECISION_STATE_WORDS.replaced],
  ];
  for (const [decision, word] of states) {
    const { card, view } = drawCard(decision);
    try {
      expect(card.querySelector("[data-decision-state]")?.textContent).toBe(word);
    } finally {
      view.unmount();
    }
  }
});

test("Keep and Change stand on a waiting decision alone, after every other part", () => {
  const waiting = drawCard(WHOLE, { change: CHANGE, keep: KEEP });
  try {
    const keep = within(waiting.card).getByRole("button", { name: DECISION_ACT_WORDS.keep });
    within(waiting.card).getByRole("button", { name: DECISION_ACT_WORDS.change });
    const parts = [
      waiting.card.querySelector("h3"),
      waiting.card.querySelector("[data-decision-text]"),
      waiting.card.querySelector("[data-decision-level]"),
      waiting.card.querySelector("[data-decision-statements]"),
      waiting.card.querySelector("[data-decision-state]"),
      keep,
    ];
    for (const [index, part] of parts.entries()) {
      const next = parts[index + 1];
      if (next === undefined) continue;
      expect(part !== null && next !== null && precedes(part, next), `part ${index}`).toBe(true);
    }
  } finally {
    waiting.view.unmount();
  }
  for (const decision of [
    { ...WHOLE, kept_by: { id: "alice", kind: "user" }, waiting_review: false },
    { ...WHOLE, replaced: true },
  ]) {
    const { card, view } = drawCard(decision, { change: CHANGE, keep: KEEP });
    try {
      expect(within(card).queryAllByRole("button")).toHaveLength(0);
    } finally {
      view.unmount();
    }
  }
});

test("Keep and Change call the acts the caller hands", async () => {
  const user = userEvent.setup();
  const keep = mock(() => {});
  const change = mock((_body: string, sent: () => void) => sent());
  const { card, view } = drawCard(WHOLE, {
    change: { ...CHANGE, change },
    keep: { ...KEEP, keep },
  });
  try {
    await user.click(within(card).getByRole("button", { name: DECISION_ACT_WORDS.keep }));
    expect(keep).toHaveBeenCalledTimes(1);
    await user.click(within(card).getByRole("button", { name: DECISION_ACT_WORDS.change }));
    const form = within(card).getByRole("form", {
      name: `${DECISION_ACT_WORDS.change} ${WHOLE.heading}`,
    });
    expect(within(form).getByTestId("decision-quote").textContent).toBe(CHANGE.quote);
    await user.type(within(form).getByLabelText(DECISION_ACT_WORDS.your_change), "Use a queue.");
    await user.click(within(form).getByRole("button", { name: DECISION_ACT_WORDS.send_change }));
    expect(change).toHaveBeenCalledTimes(1);
    expect(change.mock.calls[0]?.[0]).toBe("Use a queue.");
    expect(within(card).queryByRole("form")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("Change puts the caret in its box, by press and by key, and the card takes no focus as it is drawn", async () => {
  const user = userEvent.setup();
  const { card, view } = drawCard(WHOLE, { change: CHANGE, keep: KEEP });
  try {
    expect(document.body).toHaveFocus();
    const change = within(card).getByRole("button", { name: DECISION_ACT_WORDS.change });
    for (const open of [() => user.click(change), () => user.keyboard("{Enter}")]) {
      await open();
      const form = within(card).getByRole("form");
      expect(within(form).getByLabelText(DECISION_ACT_WORDS.your_change)).toHaveFocus();
      await user.click(within(form).getByRole("button", { name: DECISION_ACT_WORDS.cancel }));
      expect(change).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

test("Cancel gives the focus back to Change, with words in the box or none", async () => {
  const user = userEvent.setup();
  const { card, view } = drawCard(WHOLE, { change: CHANGE, keep: KEEP });
  try {
    const change = within(card).getByRole("button", { name: DECISION_ACT_WORDS.change });
    for (const words of ["", "Use a queue."]) {
      await user.click(change);
      const form = within(card).getByRole("form");
      if (words !== "") await user.type(within(form).getByRole("textbox"), words);
      await user.click(within(form).getByRole("button", { name: DECISION_ACT_WORDS.cancel }));
      expect(form.isConnected).toBe(false);
      expect(change).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

async function decisionPressHeld(kind: "keep" | "change", palette: CardPalette) {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const send = mock(() => answer.promise);
  function Card() {
    const [pending, setPending] = useState(false);
    const start = (done?: () => void) => {
      setPending(true);
      void send().then(() => {
        setPending(false);
        done?.();
      });
    };
    return (
      <DecisionCard
        authorLine={false}
        change={
          kind === "change"
            ? { ...CHANGE, change: (_body, done) => start(done), pending }
            : undefined
        }
        decision={WHOLE}
        heading={WHOLE.heading}
        keep={kind === "keep" ? { ...KEEP, keep: () => start(), pending } : undefined}
        palette={palette}
        paths={PATHS}
        renderText={renderText}
      >
        {WHOLE.heading}
      </DecisionCard>
    );
  }
  const view = render(
    <MemoryRouter>
      <Card />
    </MemoryRouter>
  );
  try {
    const name = kind === "keep" ? DECISION_ACT_WORDS.keep : DECISION_ACT_WORDS.send_change;
    if (kind === "change") {
      await user.click(view.getByRole("button", { name: DECISION_ACT_WORDS.change }));
      await user.type(view.getByLabelText(DECISION_ACT_WORDS.your_change), "Use a queue.");
    }
    const button = view.getByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => send.mock.calls.length });
    expect(button).toHaveAccessibleName(
      kind === "keep" ? DECISION_ACT_WORDS.keeping : DECISION_ACT_WORDS.sending_change
    );
    expect(button).toHaveAttribute("aria-busy", "true");
  } finally {
    await act(async () => answer.resolve());
    view.unmount();
  }
}

const PALETTES: CardPalette[] = ["main", "page"];

test.each(PALETTES)(
  "Keep keeps the focus and says it is busy while the keep runs, in the %s palette",
  (palette) => decisionPressHeld("keep", palette)
);

test.each(PALETTES)(
  "Send change keeps the focus and says it is busy while the change is sent, in the %s palette",
  (palette) => decisionPressHeld("change", palette)
);

test.each(PALETTES)("a held Enter on Change is one press, in the %s palette", async (palette) => {
  const user = userEvent.setup();
  const { card, view } = drawCard(WHOLE, { change: CHANGE, palette });
  try {
    const button = within(card).getByRole("button", { name: DECISION_ACT_WORDS.change });
    expect(button).not.toHaveAttribute("aria-busy");
    act(() => button.focus());
    await user.keyboard("{Enter>4/}");
    expect(button).toHaveAttribute("aria-expanded", "true");
    act(() => button.focus());
    await user.keyboard("{Enter>4/}");
    expect(button).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
  }
});

test.each(["main", "page"] as const)(
  "Send change is refused with its reason while the box is blank: Tab passes it, and a press sends nothing, in the %s palette",
  async (palette) => {
    const user = userEvent.setup();
    const change = mock(() => {});
    const { card, view } = drawCard(WHOLE, { change: { ...CHANGE, change }, palette });
    try {
      await user.click(within(card).getByRole("button", { name: DECISION_ACT_WORDS.change }));
      const send = within(card).getByRole<HTMLButtonElement>("button", {
        name: DECISION_ACT_WORDS.send_change,
      });
      const box = within(card).getByRole("textbox", { name: DECISION_ACT_WORDS.your_change });
      expect(heldNotDisabled(send, "Send change")).toBe(true);
      expect(send).toHaveAccessibleDescription(DECISION_ACT_WORDS.change_blank);
      expect(send).toHaveAttribute("title", DECISION_ACT_WORDS.change_blank);
      await user.click(send);
      await user.type(box, "   ");
      await user.click(send);
      expect(send).toHaveFocus();
      expect(change).not.toHaveBeenCalled();
      await user.click(box);
      await user.tab();
      expect(within(card).getByRole("button", { name: DECISION_ACT_WORDS.cancel })).toHaveFocus();

      await user.type(box, "Use a queue.");
      await user.tab();
      expect(send).toHaveFocus();
      expect(heldNotDisabled(send, "Send change")).toBe(false);
      expect(send).not.toHaveAccessibleDescription();
      await user.click(send);
      expect(change).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["main", null],
  ["page", "page"],
] as const)("the card's buttons in the %s palette have the mark %p", async (palette, mark) => {
  const user = userEvent.setup();
  const { card, view } = drawCard(WHOLE, { change: CHANGE, keep: KEEP, palette });
  try {
    await user.click(within(card).getByRole("button", { name: DECISION_ACT_WORDS.change }));
    const { cancel, change, keep, send_change } = DECISION_ACT_WORDS;
    expect(
      within(card)
        .getAllByRole("button")
        .map((button) => [button.textContent, button.getAttribute("data-palette")])
    ).toEqual([keep, change, send_change, cancel].map((name) => [name, mark]));
  } finally {
    view.unmount();
  }
});

test.each(PALETTES)(
  "a kept Change's Discard is held, not disabled, while the change is sent again, in the %s palette",
  async (palette) => {
    const user = userEvent.setup();
    const discard = mock(() => true);
    const { card, view } = drawCard(WHOLE, {
      change: {
        ...CHANGE,
        kept: {
          alert: false,
          body: "Use a queue.",
          discard,
          id: 1,
          method: "POST",
          refusal: new SendStoppedError(),
          retry: () => {},
        },
        pending: true,
      },
      palette,
    });
    try {
      const button = within(card).getByRole<HTMLButtonElement>("button", { name: DISCARD_LABEL });
      expect(heldNotDisabled(button, DISCARD_LABEL)).toBe(true);
      expect(button).toHaveAttribute("aria-busy", "true");
      await user.click(button);
      expect(discard).not.toHaveBeenCalled();
      expect(button).toHaveFocus();
    } finally {
      view.unmount();
    }
  }
);

test("a kept Change's Discard hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  function Card() {
    const [kept, setKept] = useState(true);
    return (
      <DecisionCard
        authorLine={false}
        change={{
          ...CHANGE,
          kept: kept
            ? {
                alert: false,
                body: "Use a queue.",
                discard: () => {
                  setKept(false);
                  return true;
                },
                id: 1,
                method: "POST",
                refusal: new SendStoppedError(),
                retry: () => {},
              }
            : undefined,
        }}
        decision={WHOLE}
        heading={WHOLE.heading}
        keep={KEEP}
        paths={PATHS}
        renderText={renderText}
      >
        {WHOLE.heading}
      </DecisionCard>
    );
  }
  const view = render(
    <MemoryRouter>
      <main>
        <Card />
      </main>
    </MemoryRouter>
  );
  try {
    const discard = view.getByRole("button", { name: DISCARD_LABEL });
    const change = view.getByRole("button", { name: DECISION_ACT_WORDS.change });
    act(() => discard.focus());
    await user.keyboard("{Enter}");
    expect(discard).not.toBeInTheDocument();
    expect(focusedName(change, DECISION_ACT_WORDS.change)).toBe(DECISION_ACT_WORDS.change);
  } finally {
    stopFocusFixup();
    view.unmount();
  }
});

test.each(lateEndings)(
  "a Keep and a change %s each say they may have been made",
  async (_ending, { stopped }) => {
    const user = userEvent.setup();
    const { card, view } = drawCard(WHOLE, {
      change: { ...CHANGE, error: stopped },
      keep: { ...KEEP, error: stopped },
    });
    try {
      expect(within(card).getByRole("alert").textContent).toBe(
        stoppedWriteNote("the Keep of “Store notices in a table”", "made", {
          anew: "Pressing Keep again sends a new Keep.",
          stopped,
        })
      );
      await user.click(within(card).getByRole("button", { name: DECISION_ACT_WORDS.change }));
      const form = within(card).getByRole("form");
      expect(within(form).getByRole("alert").textContent).toBe(
        stoppedWriteNote("your change", "posted", {
          anew: "Send posts it again as a new comment.",
          stopped,
        })
      );
    } finally {
      view.unmount();
    }
  }
);

test("the Change box says a mention of the issue's stopped role waits for its next session", async () => {
  const restore = answerStoppedRolePicker();
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter>
      <DecisionCard
        authorLine={false}
        change={CHANGE}
        decision={WHOLE}
        heading={WHOLE.heading}
        issueKey={KEY}
        keep={KEEP}
        paths={PATHS}
        renderText={renderText}
      >
        {WHOLE.heading}
      </DecisionCard>
    </MemoryRouter>
  );
  try {
    await user.click(view.getByRole("button", { name: DECISION_ACT_WORDS.change }));
    const field = view.getByLabelText(DECISION_ACT_WORDS.your_change) as HTMLTextAreaElement;
    const row = await stoppedReviewerRow(user, field);
    expect(row).toContain(KEPT_ROLE_ROW);
    expect(row).not.toContain("not told");
  } finally {
    view.unmount();
    restore();
  }
});

const ENTRY: CardDecision = {
  asks: [],
  change: { author: { id: "carol", kind: "user" } },
  changed_at: "2026-11-01T00:00:00Z",
  decided_by: { id: "dana", kind: "user" },
  heading: "Store notices in a table",
  kept_by: { id: "alice", kind: "user" },
  kind: "agent",
  links: [],
  replaced: false,
  text: "## Store notices in a table\n\nA table keeps them queryable.",
  uncertainty: "high",
  uncertainty_reason: "The index may be slow.",
  unsure: false,
  waiting_review: false,
};

const ANSWER = "Start with the first batch.";

const TREE_PERSON: CardDecision = {
  answer: ANSWER,
  asks: ["ask-1"],
  changed_at: "2026-11-02T00:00:00Z",
  decided_by: { id: "erin", kind: "user" },
  heading: "Which batch runs first",
  kind: "person",
  links: [],
  replaced: false,
  text: "## Which batch runs first\n\nDecided in the ask.",
  unsure: false,
  waiting_review: false,
};

function bareMember(): CardDecision {
  const entry: DecisionEntry = {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-11-01T00:00:00Z",
    changed_version: 3,
    decided_by: null,
    declined: false,
    declined_note: null,
    document: {
      artifact_id: "doc",
      block: `${KEY}/spec#store`,
      block_id: "store",
      ref: `dispatch://${KEY}/spec`,
    },
    from_ask: [],
    kept: {
      artifact_id: "doc",
      block_id: "store",
      changed_version: 3,
      kept_at: "2026-11-02T00:00:00Z",
      kept_by: "alice",
    },
    kept_by: "alice",
    kept_text_sum: "sha256:store",
    kind: "agent",
    multiple: null,
    node: { id: `${KEY}/spec#store`, kind: "block" },
    options: null,
    question: null,
    readings: null,
    ref: decisionRef("store"),
    replaced: false,
    resolution: null,
    selected: null,
    shaped: [],
    text: ":::decision{#store}\n## Store notices in a table\n\nA table keeps them queryable.\n\nUnsure: the index may be slow.\n:::\n",
    text_sha256: "sha256:store",
    uncertainty: null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: false,
  };
  return { ...fromEntry(entry), unsure: true };
}

test("setting off: the bare member draws no author, Unsure as its one level word, and its state", () => {
  const { card, view } = drawCard(bareMember());
  try {
    expect(card.textContent).not.toContain(DECISION_LINE_WORDS.author_unknown);
    expect(within(card).getByText(DECISION_LINE_WORDS.unsure)).toBeDefined();
    expect(card.querySelector("time")?.getAttribute("datetime")).toBe("2026-11-01T00:00:00Z");
    expect(within(card).getByTestId("decision-words").textContent).toContain(
      "Unsure: the index may be slow."
    );
    expect(card.querySelector("[data-decision-state]")?.textContent).toBe(
      `${DECISION_STATE_WORDS.kept_by} alice`
    );
  } finally {
    view.unmount();
  }
});

test("setting off: an entries-shaped decision draws no author, no level but Unsure, its reason, and no Changed by", () => {
  const { card, view } = drawCard(ENTRY);
  try {
    expect(card.textContent).not.toContain("dana");
    expect(card.textContent).not.toContain(DECISION_LINE_WORDS.author_unknown);
    expect(card.textContent).not.toContain("high");
    expect(within(card).getByText(DECISION_LINE_WORDS.unsure)).toBeDefined();
    expect(within(card).getByText("The index may be slow.")).toBeDefined();
    expect(card.textContent).not.toContain(DECISION_STATE_WORDS.changed_by);
    expect(card.querySelector("[data-decision-state]")?.textContent).toBe(
      `${DECISION_STATE_WORDS.kept_by} alice`
    );
  } finally {
    view.unmount();
  }
});

test("setting off: a tree-shaped person's decision draws the person's answer and the ask it answers, and no author", () => {
  const { card, view } = drawCard(TREE_PERSON);
  try {
    expect(within(card).getByText(DECISION_KIND_WORDS.person)).toBeDefined();
    expect(within(card).getByTestId("decision-words").textContent).toBe(ANSWER);
    expect(within(card).getByRole("link", { name: DECISION_LINK_WORDS.the_ask })).toBeDefined();
    expect(card.textContent).not.toContain("erin");
    expect(card.querySelector("[data-decision-state]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("setting on: the bare member draws Author unknown and Unsure as its level", () => {
  const { card, view } = drawCard(bareMember(), { authorLine: true });
  try {
    expect(within(card).getByText(DECISION_LINE_WORDS.author_unknown)).toBeDefined();
    expect(within(card).getByText(DECISION_LINE_WORDS.unsure)).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("setting on: an entries-shaped decision draws its author, its level and the change's author", () => {
  const { card, view } = drawCard(ENTRY, { authorLine: true });
  try {
    expect(within(card).getByText("dana")).toBeDefined();
    expect(card.textContent).not.toContain(DECISION_LINE_WORDS.author_unknown);
    expect(within(card).getByText("high")).toBeDefined();
    expect(card.querySelector("[data-decision-state]")?.textContent).toBe(
      `${DECISION_STATE_WORDS.changed_by} carol`
    );
  } finally {
    view.unmount();
  }
});

test("setting on: a tree-shaped person's decision draws its author", () => {
  const { card, view } = drawCard(TREE_PERSON, { authorLine: true });
  try {
    expect(within(card).getByText("erin")).toBeDefined();
    expect(card.textContent).not.toContain(DECISION_LINE_WORDS.author_unknown);
    expect(within(card).getByTestId("decision-words").textContent).toBe(ANSWER);
  } finally {
    view.unmount();
  }
});
