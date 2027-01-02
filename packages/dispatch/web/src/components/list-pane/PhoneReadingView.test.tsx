import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { PhoneReadingView } from "./PhoneReadingView";

function View({ selectionShown, strip }: { selectionShown: boolean; strip: boolean }): ReactNode {
  return (
    <PhoneReadingView
      id="ask-1"
      itemControlsHost={null}
      onBack={() => undefined}
      row={undefined}
      selectionShown={selectionShown}
      steps={{ next: undefined, previous: undefined }}
      strip={strip}
    >
      <div data-testid="inbox-pane-scroller" />
    </PhoneReadingView>
  );
}

function stripHidden(): boolean | null {
  const bar = document.querySelector("[data-inbox-reading-bar]");
  return bar === null ? null : bar.hasAttribute("data-inbox-strip-hidden");
}

test.each([
  ["the selection bar comes and goes", { selectionShown: true, strip: true }],
  ["the strip goes and comes back", { selectionShown: false, strip: false }],
] as const)("a reading strip a scroll down hid is drawn shown once %s", (_case, between) => {
  const { rerender, unmount } = render(<View selectionShown={false} strip />);
  try {
    const seen: (boolean | null)[] = [stripHidden()];
    const scroller = screen.getByTestId("inbox-pane-scroller");
    act(() => {
      scroller.scrollTop = 200;
      scroller.dispatchEvent(new Event("scroll"));
    });
    seen.push(stripHidden());
    rerender(<View selectionShown={between.selectionShown} strip={between.strip} />);
    seen.push(stripHidden());
    rerender(<View selectionShown={false} strip />);
    seen.push(stripHidden());
    expect(seen).toEqual([false, true, null, false]);
  } finally {
    unmount();
  }
});

test("Next item puts the reading pane's scroller at its top and steps with the press, and Previous item with no step is disabled and takes no press", () => {
  const stepped: Event[] = [];
  const { unmount } = render(
    <PhoneReadingView
      id="ask-1"
      itemControlsHost={null}
      onBack={() => undefined}
      row={undefined}
      selectionShown={false}
      steps={{ next: (event) => stepped.push(event), previous: undefined }}
    >
      <div data-testid="inbox-pane-scroller" />
    </PhoneReadingView>
  );
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    const tops: unknown[] = [];
    scroller.scrollTop = 300;
    scroller.scrollTo = ((options: ScrollToOptions) =>
      tops.push(options.top)) as typeof scroller.scrollTo;
    const previous = screen.getByRole("button", { name: "Previous item" });
    const next = screen.getByRole("button", { name: "Next item" });
    act(() => previous.click());
    const afterPrevious = { stepped: stepped.length, tops: [...tops] };
    act(() => next.click());
    expect({
      afterPrevious,
      nextDisabled: next.getAttribute("aria-disabled"),
      previousDisabled: previous.getAttribute("aria-disabled"),
      stepped: stepped.map((event) => event.type),
      tops,
    }).toEqual({
      afterPrevious: { stepped: 0, tops: [] },
      nextDisabled: null,
      previousDisabled: "true",
      stepped: ["click"],
      tops: [0],
    });
  } finally {
    unmount();
  }
});
