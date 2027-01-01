import { expect, test } from "bun:test";
import type { AskUrgency } from "@legion/contracts";
import { render } from "@testing-library/react";
import { NoTooltips } from "../../features/issue-page/NoTooltips";
import { UrgencyBadge, UrgencyHeadWord, UrgencyNotch } from "./urgency";
import { URGENCY_LABELS } from "./urgency-words";

const URGENCIES: readonly AskUrgency[] = ["blocking", "high", "med", "low"];

test("each urgency row shows its word without a fill", () => {
  for (const urgency of URGENCIES) {
    const view = render(<UrgencyBadge urgency={urgency} />);
    try {
      const word = view.container.firstElementChild;
      expect(word?.textContent).toBe(URGENCY_LABELS[urgency]);
      expect(Array.from(word?.classList ?? []).some((name) => name.startsWith("bg-"))).toBe(false);
      expect(word).toHaveAttribute("data-inbox-urgency", urgency);
    } finally {
      view.unmount();
    }
  }
});

test("a card's head names the visible word as the urgency", () => {
  for (const urgency of URGENCIES) {
    const word = URGENCY_LABELS[urgency];
    const view = render(<UrgencyHeadWord urgency={urgency} />);
    try {
      const drawn = view.getByRole("img", { name: `Urgency: ${word}` });
      expect(drawn.textContent).toBe(word);
      expect(drawn).toHaveAttribute("data-ask-urgency", urgency);
    } finally {
      view.unmount();
    }
  }
});

test("a completed ask keeps its urgency notch with and without tooltips", () => {
  for (const urgency of ["high", "blocking"] as const) {
    const notch = <UrgencyNotch ask={{ urgency }} inBlock={false} />;
    for (const surface of [notch, <NoTooltips key="page">{notch}</NoTooltips>]) {
      const view = render(surface);
      try {
        const drawn = view.container.querySelectorAll("[data-ask-urgency-notch]");
        expect(drawn).toHaveLength(1);
        expect(drawn[0]?.textContent).toContain(URGENCY_LABELS[urgency]);
      } finally {
        view.unmount();
      }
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
