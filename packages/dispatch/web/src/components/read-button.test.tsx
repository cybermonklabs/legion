import { expect, jest, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { realClock, tick } from "../__tests__/fake-clock";
import { userOnFakeClock } from "../__tests__/user";
import { ApiError } from "../api/client";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { ACTION_BOUND_MS } from "./focus-place";
import { type ButtonRead, useReadButton } from "./read-button";

const IDLE: ButtonRead = { fetchStatus: "idle" };
const OUT: ButtonRead = { fetchStatus: "fetching" };
const WAITS_FOR_THE_NETWORK: ButtonRead = { fetchStatus: "paused" };
const NO_ANSWER: ButtonRead = { error: new ApiError(503, { error: "busy" }), fetchStatus: "idle" };
const REFUSED: ButtonRead = { error: new ApiError(403, { error: "no" }), fetchStatus: "idle" };

type Step =
  | { readonly after: number }
  | { readonly gone: readonly ButtonRead[] }
  | { readonly reads: readonly ButtonRead[] };

interface Shown {
  readonly gone: boolean;
  readonly reads: readonly ButtonRead[];
}

/** Presses Show more, takes `steps`, and names what has the focus then. */
async function focusAfter(
  steps: readonly Step[],
  { first = [IDLE], landing = false }: { first?: readonly ButtonRead[]; landing?: boolean } = {}
): Promise<string> {
  let show: (next: Shown) => void = () => undefined;
  let starts = 0;
  function More({ reads }: { readonly reads: readonly ButtonRead[] }): ReactNode {
    const more = useReadButton({
      ...(landing ? { landing: () => document.getElementById("named") } : {}),
      reads,
      start: () => {
        starts += 1;
        show({ gone: false, reads: reads.map(() => OUT) });
      },
      words: { busy: "Loading…", idle: "Show more" },
    });
    return (
      <button type="button" {...more.props}>
        {more.label}
      </button>
    );
  }
  function Place(): ReactNode {
    const [{ gone, reads }, setShown] = useState<Shown>({ gone: false, reads: first });
    show = setShown;
    return (
      <main tabIndex={-1}>
        <button id="named" type="button">
          Named
        </button>
        <button type="button">Row</button>
        {gone ? null : <More reads={reads} />}
      </main>
    );
  }
  jest.useFakeTimers();
  const stop = emulateChromiumFocusFixup();
  const view = render(<Place />);
  try {
    const user = userOnFakeClock();
    const button = screen.getByRole("button", { name: "Show more" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    expect(button).toHaveAccessibleName("Loading…");
    expect(button).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(starts, "a held button started a second read").toBe(1);
    for (const step of steps) {
      if ("after" in step) await tick(step.after, 1_000);
      else {
        act(() =>
          show(
            "gone" in step ? { gone: true, reads: step.gone } : { gone: false, reads: step.reads }
          )
        );
        await tick(300, 100);
      }
    }
    const { activeElement } = document;
    return activeElement === document.body ? "the body" : (activeElement?.textContent ?? "nothing");
  } finally {
    view.unmount();
    stop();
    realClock();
  }
}

test.each([
  ["a moment", 1_000, OUT],
  ["longer than a press lasts by itself", ACTION_BOUND_MS * 2, OUT],
  ["long, for the network", ACTION_BOUND_MS * 2, WAITS_FOR_THE_NETWORK],
])(
  "a read that is out for %s hands the focus on when its answer takes the button away",
  async (_for, ms, out) => {
    expect(await focusAfter([{ reads: [out] }, { after: ms }, { gone: [IDLE] }])).toBe("Row");
  }
);

test("of two reads, the one that ends first leaves the press to the other", async () => {
  const steps = [{ reads: [REFUSED, OUT] }, { after: 5_000 }, { gone: [REFUSED, IDLE] }];
  expect(await focusAfter(steps, { first: [NO_ANSWER, NO_ANSWER] })).toBe("Row");
});

test("a read that got no answer keeps the press for the next read's answer, and no longer than the bound", async () => {
  const later = [{ reads: [OUT] }, { after: 1_000 }, { gone: [IDLE] }];
  expect(await focusAfter([{ reads: [NO_ANSWER] }, { after: 20_000 }, ...later])).toBe("Row");
  expect(await focusAfter([{ reads: [NO_ANSWER] }, { after: ACTION_BOUND_MS }, ...later])).toBe(
    "the body"
  );
});

test("once a read has answered, what takes its button away later is not the reader's press", async () => {
  for (const answered of [IDLE, REFUSED]) {
    expect(await focusAfter([{ reads: [answered] }, { after: 1_000 }, { gone: [IDLE] }])).toBe(
      "the body"
    );
  }
});

test("a button that leaves with its component by its own press hands the focus to its landing", async () => {
  expect(await focusAfter([{ gone: [IDLE] }], { landing: true })).toBe("Named");
  expect(
    await focusAfter([{ reads: [IDLE] }, { after: 1_000 }, { gone: [IDLE] }], { landing: true }),
    "the landing took the focus of a removal that was not the reader's"
  ).toBe("the body");
});
