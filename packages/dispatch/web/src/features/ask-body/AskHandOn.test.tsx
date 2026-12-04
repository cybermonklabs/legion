import { expect, test } from "bun:test";

import type { IssueOpenAsk } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { AskHandOn } from "./AskHandOn";

// dispatch://INFRA-7682/spec#b-ask-source on the card: whom an open ask is asked of, and how that
// person was reached, drawn from the ask as the issue's open asks answer it (`IssueOpenAsk`), one
// row of the plan's state table each. This file imports only what the base of INFRA-7682 exports,
// so it runs in a tree of the base too: there each row whose words change fails on its words, and
// the older server's rows, whose words do not, pass.

const AT = "2026-12-01T09:30:00Z";

/** An open question on CORE-1, asked by a session, as `GET /api/v1/issues/{key}` lists it. */
function openAsk(overrides: Partial<IssueOpenAsk>): IssueOpenAsk {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-12-01T08:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "open",
    urgency: "med",
    waiting_on: "human",
    ...overrides,
  };
}

/** The asks of the state table, each with the whole text its card draws and the time it names. */
interface Row {
  readonly ask: IssueOpenAsk;
  /** The card's parts, each its own text, the picker's options and the time left out. */
  readonly text: string;
  /** The `datetime` of each time the card draws. */
  readonly times: readonly string[];
}

const named = openAsk({ asked_of: "bob", waiting_on_person: "bob", waiting_on_source: "asked_of" });
const handedOn = openAsk({
  asked_of: "bob",
  asked_of_at: AT,
  asked_of_by: "alice",
  waiting_on_person: "bob",
  waiting_on_source: "asked_of",
});
const handedBack = openAsk({
  asked_of_at: AT,
  asked_of_by: "bob",
  waiting_on_person: "alice",
  waiting_on_source: "assignee",
});
const assignee = openAsk({ waiting_on_person: "alice", waiting_on_source: "assignee" });
const projectDefault = openAsk({ waiting_on_person: "carol", waiting_on_source: "default_assignee" });

const rows: readonly (readonly [string, Row])[] = [
  ["named on the ask", { ask: named, text: "Asked of bob Named on the ask", times: [] }],
  ["handed on", { ask: handedOn, text: "Asked of bob Handed on by alice", times: [AT] }],
  [
    "handed back to the issue's assignee",
    {
      ask: handedBack,
      text: "Asked of alice Handed back to the issue's assignee by bob",
      times: [AT],
    },
  ],
  [
    "reached as the issue's assignee",
    { ask: assignee, text: "Asked of alice Reached as the issue's assignee", times: [] },
  ],
  [
    "reached as the project's default assignee",
    {
      ask: projectDefault,
      text: "Asked of carol Reached as the project's default assignee",
      times: [],
    },
  ],
  [
    // A hand-back whose issue later lost its assignee: the default reached the person, whoever
    // handed the ask back.
    "reached as the project's default assignee after a hand-back",
    {
      ask: openAsk({
        asked_of_at: AT,
        asked_of_by: "bob",
        waiting_on_person: "carol",
        waiting_on_source: "default_assignee",
      }),
      text: "Asked of carol Reached as the project's default assignee",
      times: [],
    },
  ],
  [
    "reached by no step",
    { ask: openAsk({ waiting_on_source: "none" }), text: "Asked of nobody", times: [] },
  ],
  [
    // An older server names no step: the card draws today's words.
    "an older server, handed on",
    {
      ask: openAsk({
        asked_of: "bob",
        asked_of_at: AT,
        asked_of_by: "alice",
        waiting_on_person: "bob",
      }),
      text: "Asked of bob handed on by alice",
      times: [AT],
    },
  ],
  [
    "an older server, handed on by nobody",
    { ask: openAsk({ waiting_on_person: "alice" }), text: "Asked of alice", times: [] },
  ],
];

/** Each part the card draws - the badge, the line after it - as its own text, the picker's
 *  options and the time left out, one space between parts and between words. */
function cardText(card: Element): string {
  return [...card.children]
    .map((part) => {
      const copy = part.cloneNode(true) as Element;
      for (const left of copy.querySelectorAll("select, time")) left.remove();
      return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
    })
    .filter((text) => text !== "")
    .join(" ");
}

/** Draws the card of `ask`, as the issue page's facts draw it (no Inbox row, so no assignee). */
function drawCard(ask: IssueOpenAsk) {
  const { view } = renderCard(<AskHandOn ask={ask} assignee={null} />);
  const card = view.container.firstElementChild;
  if (card === null) throw new Error("the card drew nothing");
  return { card, unmount: view.unmount };
}

test.each(rows)("the card says how its person was reached: %s", (_name, row) => {
  const { card, unmount } = drawCard(row.ask);
  try {
    expect(cardText(card)).toBe(row.text);
    expect([...card.querySelectorAll("time")].map((time) => time.getAttribute("datetime"))).toEqual(
      [...row.times]
    );
  } finally {
    unmount();
  }
});

// The measure of dispatch://INFRA-7682/spec#b-ask-source: over the five cases, how many different
// texts the card draws once the logins are read as who is asked (X) and who handed the ask on (Y).
// At the base it is 2 (`Asked of X`, and `Asked of X handed on by Y`), so its failure prints them.
test("the five cases draw five different source texts", () => {
  const texts: string[] = [];
  for (const ask of [named, handedOn, handedBack, assignee, projectDefault]) {
    const { card, unmount } = drawCard(ask);
    try {
      texts.push(
        cardText(card)
          .split(" ")
          .map((word) =>
            word === ask.waiting_on_person ? "X" : word === ask.asked_of_by ? "Y" : word
          )
          .join(" ")
      );
    } finally {
      unmount();
    }
  }
  const distinct = [...new Set(texts)];
  expect(
    distinct,
    `the five cases drew ${distinct.length} different source texts: ${JSON.stringify(distinct)}`
  ).toHaveLength(5);
});
