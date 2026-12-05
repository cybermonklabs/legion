import { expect, test } from "bun:test";
import type { AskEventPayload, DispatchEvent } from "@legion/contracts";
import { eventTexts } from "../dispatch-picture-tools";
import { pictureAddresses } from "../dispatch-pictures";

const PICTURE = "dispatch://DSP-1/artifact/layout-png@v1";
const QUESTION = `Two layouts fit the page. Which one ships?\n\n![layout.png](${PICTURE})`;

/** The `ask.opened` of an ask an agent session wrote, as an issue's event list carries it. */
const opening = {
  id: 7,
  seq: 7,
  issue_key: "DSP-1",
  type: "ask.opened",
  actor: { kind: "session", id: "session-1" },
  notify: true,
  created_at: "2026-12-02T09:00:00Z",
  payload: {
    id: "0a000000-0000-4000-8000-000000000002",
    issue_key: "DSP-1",
    author: { kind: "session", id: "session-1" },
    kind: "question",
    question: QUESTION,
    options: [{ label: "Two columns" }, { label: "One column" }],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 7,
    created_at: "2026-12-02T09:00:00Z",
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
  },
} as const satisfies DispatchEvent;

// An agent session that asks with `force` past the repeat check has `forced` on its
// `ask.opened`: what the ask went past, each match a reference and, for a decision, a heading.
// A read lists an opening's pictures from its question alone, so the record adds none and takes
// none away, whichever of its three states it is in.
test("a forced ask's opening gives the pictures of an ordinary one", () => {
  const ordinary = eventTexts(opening);
  expect(ordinary).toEqual([{ text: QUESTION, at: "2026-12-02T09:00:00Z" }]);
  expect(ordinary.flatMap(({ text }) => pictureAddresses(text))).toEqual([PICTURE]);

  const states: NonNullable<AskEventPayload["forced"]>[] = [
    {
      past: [
        { kind: "ask", ref: "dispatch://DSP-1/ask/0a000000-0000-4000-8000-000000000001" },
        {
          kind: "decision",
          ref: "dispatch://DSP-1/artifact/decisions-md@v3",
          // A heading that holds a picture of its own names no picture of the opening.
          heading: "![old.png](dispatch://DSP-1/artifact/old-png@v2)",
          occurrence: 1,
        },
      ],
    },
    { past: [] },
    { past: [], not_made: true },
  ];
  for (const forced of states) {
    const forcedOpening: DispatchEvent = { ...opening, payload: { ...opening.payload, forced } };
    expect(eventTexts(forcedOpening), JSON.stringify(forced)).toEqual(ordinary);
  }
});
