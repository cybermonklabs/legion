import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { AskUrgency } from "../api/types";
import { URGENCY_LABELS } from "../features/inbox/ask-urgency";
import { UrgencyWord } from "./UrgencyWord";

const URGENCIES: readonly AskUrgency[] = ["blocking", "high", "med", "low"];

// On the card's head the word is named as the urgency it says, so a screen reader that meets it
// among the head's controls hears what it is; a row draws the word itself.
test("each urgency draws its one word, named as the urgency on a card and drawn as the word in a row", () => {
  for (const urgency of URGENCIES) {
    const word = URGENCY_LABELS[urgency];
    const card = render(<UrgencyWord place="card" urgency={urgency} />);
    const row = render(<UrgencyWord place="row" urgency={urgency} />);
    try {
      expect(card.getByRole("img", { name: `Urgency: ${word}` }).textContent).toBe(word);
      expect(row.container.textContent).toBe(word);
    } finally {
      card.unmount();
      row.unmount();
    }
  }
});

test("a thread, which has no urgency, wears no word in either place", () => {
  const card = render(<UrgencyWord place="card" urgency={null} />);
  const row = render(<UrgencyWord place="row" urgency={null} />);
  try {
    expect(card.container.childElementCount).toBe(0);
    expect(row.container.childElementCount).toBe(0);
  } finally {
    card.unmount();
    row.unmount();
  }
});
