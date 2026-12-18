import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { AskUrgency } from "../../api/types";
import { dsRedText, textPrimaryOnSurface } from "../../theme/classes";
import { pageInkText, pageMutedText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { UrgencyBadge, UrgencyHeadWord } from "./urgency";
import { URGENCY_LABELS } from "./urgency-words";

const URGENCIES: readonly AskUrgency[] = ["blocking", "high", "med", "low"];

/** The colour classes of a drawn word, among the ones an urgency may take. */
function tones(element: Element | null): string[] {
  return [dsRedText, textPrimaryOnSurface, textMutedOnSurfaceMuted, pageInkText, pageMutedText]
    .flatMap((tone) => tone.split(" "))
    .filter((tone) => element?.classList.contains(tone));
}

// A row's urgency is one word with no chip: grey but for Blocking's red and High's ink, so no
// second filled badge stands in the row (the design's Part 5, rule 7).
test("a row draws each urgency as its word, grey but for Blocking red, with no fill", () => {
  const expected: Record<AskUrgency, string> = {
    blocking: dsRedText,
    high: textPrimaryOnSurface,
    low: textMutedOnSurfaceMuted,
    med: textMutedOnSurfaceMuted,
  };
  for (const urgency of URGENCIES) {
    const view = render(<UrgencyBadge urgency={urgency} />);
    try {
      const word = view.container.firstElementChild;
      expect({ urgency, text: word?.textContent, tones: tones(word ?? null) }).toEqual({
        urgency,
        text: URGENCY_LABELS[urgency],
        tones: [expected[urgency]],
      });
      expect(Array.from(word?.classList ?? []).some((name) => name.startsWith("bg-"))).toBe(false);
      expect(word).toHaveAttribute("data-inbox-urgency", urgency);
    } finally {
      view.unmount();
    }
  }
});

// On a card's head the word is named as the urgency it says, so a screen reader that meets it
// among the head's controls hears what it is.
test("a card's head names each urgency's word as the urgency, Blocking red and High in the ink", () => {
  const expected: Record<AskUrgency, string> = {
    blocking: dsRedText,
    high: pageInkText,
    low: pageMutedText,
    med: pageMutedText,
  };
  for (const urgency of URGENCIES) {
    const word = URGENCY_LABELS[urgency];
    const view = render(<UrgencyHeadWord urgency={urgency} />);
    try {
      const drawn = view.getByRole("img", { name: `Urgency: ${word}` });
      expect(drawn.textContent).toBe(word);
      expect(tones(drawn)).toEqual([expected[urgency]]);
      expect(drawn).toHaveAttribute("data-ask-urgency", urgency);
      expect(drawn.className).toContain("h-7");
      expect(drawn.className).toContain("pointer-coarse:h-9");
      expect(drawn.className).not.toContain("max-md:h-9");
    } finally {
      view.unmount();
    }
  }
});

test("a thread, which has no urgency, draws no word in a row", () => {
  const view = render(<UrgencyBadge urgency={null} />);
  try {
    expect(view.container.childElementCount).toBe(0);
  } finally {
    view.unmount();
  }
});
