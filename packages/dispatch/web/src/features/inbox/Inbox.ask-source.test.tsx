import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen } from "@testing-library/react";

import { api } from "../../api/client";
import type { InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import { renderInbox, shortRow } from "./inbox-page-fixture";

// dispatch://INFRA-7682/spec#b-ask-source on the Inbox row: under its title each ask's row says
// whom it is asked of and how that person was reached, from the ask as the Inbox lists it
// (`InboxRow`), one row of the plan's state table each. Every assertion reads the row's own
// element, so the card the reading column draws for the selected row cannot answer for it. This
// file imports only what the base of INFRA-7682 exports, so it runs in a tree of the base too,
// where every row fails: the base's row names no person.

// The rows draw their questions through the shared renderer, whose Markdown engine loads lazily.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const AT = "2026-12-01T09:30:00Z";

/** An open question `id` on issue `key`, which alice holds unless `overrides` says otherwise, of
 *  a project whose default assignee is carol unless `projectDefault` says otherwise. */
function ask(
  id: string,
  key: string,
  question: string,
  overrides: Partial<InboxRow> = {},
  projectDefault: string | null = "carol"
): InboxRow {
  return issueAsk(
    {
      id,
      issue: { assignee: "alice", key, title: `${key} title` },
      issue_key: key,
      question,
      ...overrides,
    },
    projectDefault
  );
}

/** `row` as a server that names no step sends it: with no `waiting_on_source`. */
function fromOlderServer(row: InboxRow): InboxRow {
  const { waiting_on_source: _step, ...older } = row;
  return older;
}

/** One row of the table: its ask, what its row says, and whether it names when it was handed. */
interface Case {
  readonly ask: InboxRow;
  /** What the row says under its title, whole. */
  readonly line: string;
  /** Words no part of the row says. */
  readonly absent: readonly string[];
  /** Whether the row draws the time `AT`, when its ask was handed on or back. */
  readonly handedAt: boolean;
}

const SOURCE_WORDS = ["Named on the ask", "Handed on by", "Handed back", "Reached as"];

const cases: readonly Case[] = [
  {
    absent: [],
    ask: ask("named", "CORE-1", "Named question?", {
      asked_of: "bob",
      waiting_on_source: "asked_of",
    }),
    handedAt: false,
    line: "Asked of bob · Named on the ask",
  },
  {
    absent: [],
    ask: ask("handed-on", "CORE-2", "Handed-on question?", {
      asked_of: "bob",
      asked_of_at: AT,
      asked_of_by: "alice",
      waiting_on_source: "asked_of",
    }),
    handedAt: true,
    line: "Asked of bob · Handed on by alice",
  },
  {
    absent: [],
    ask: ask("handed-back", "CORE-3", "Handed-back question?", {
      asked_of_at: AT,
      asked_of_by: "bob",
      waiting_on_source: "assignee",
    }),
    handedAt: true,
    line: "Asked of alice · Handed back to the issue's assignee by bob",
  },
  {
    absent: [],
    ask: ask("assignee", "CORE-4", "Assignee question?", { waiting_on_source: "assignee" }),
    handedAt: false,
    line: "Asked of alice · Reached as the issue's assignee",
  },
  {
    absent: [],
    ask: ask("default", "CORE-5", "Default question?", {
      issue: { assignee: null, key: "CORE-5", title: "CORE-5 title" },
      waiting_on_source: "default_assignee",
    }),
    handedAt: false,
    line: "Asked of carol · Reached as the project's default assignee",
  },
  {
    // A hand-back whose issue later lost its assignee: the default reached the person.
    absent: ["by bob"],
    ask: ask("default-after", "CORE-6", "Default after a hand-back?", {
      asked_of_at: AT,
      asked_of_by: "bob",
      issue: { assignee: null, key: "CORE-6", title: "CORE-6 title" },
      waiting_on_source: "default_assignee",
    }),
    handedAt: false,
    line: "Asked of carol · Reached as the project's default assignee",
  },
  {
    absent: SOURCE_WORDS,
    ask: ask(
      "nobody",
      "CORE-7",
      "Nobody's question?",
      {
        issue: { assignee: null, key: "CORE-7", title: "CORE-7 title" },
        waiting_on_source: "none",
      },
      null
    ),
    handedAt: false,
    line: "Asked of nobody",
  },
  {
    // An older server names no step: the row says what the card says for it today.
    absent: SOURCE_WORDS,
    ask: fromOlderServer(
      ask("older-handed", "CORE-8", "Older handed-on question?", {
        asked_of: "bob",
        asked_of_at: AT,
        asked_of_by: "alice",
      })
    ),
    handedAt: true,
    line: "Asked of bob · handed on by alice",
  },
  {
    absent: [...SOURCE_WORDS, "handed on by"],
    ask: fromOlderServer(ask("older", "CORE-9", "Older question?")),
    handedAt: false,
    line: "Asked of alice",
  },
];

test("the Inbox row says how its person was reached", async () => {
  const rows = cases.map(({ ask }) => ask);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Older question?");
    const wrong: string[] = [];
    for (const { absent, ask, handedAt, line } of cases) {
      const row = shortRow(ask.id);
      const text = (row.textContent ?? "").replace(/\s+/g, " ");
      if (!text.includes(line)) wrong.push(`${ask.id}: says no "${line}" in "${text}"`);
      for (const words of absent) {
        if (text.includes(words)) wrong.push(`${ask.id}: says "${words}" in "${text}"`);
      }
      const time = row.querySelector(`time[datetime="${AT}"]`) !== null;
      if (time !== handedAt) wrong.push(`${ask.id}: ${time ? "draws" : "draws no"} ${AT}`);
    }
    expect(wrong).toEqual([]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
