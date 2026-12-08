import { afterEach, expect, jest, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: the hold is armed by raw pointermove/pointerleave/pointerdown on the list root, a hover-intent timer user-event's hover/unhover cannot send.
import { act, fireEvent, render, screen } from "@testing-library/react";
import { useRef } from "react";

import { useMotionHold } from "./motion-hold";

/**
 * `card` is what the one hover card is doing while the harness renders: none, the card a
 * reference in this list opened (`RefPreview` marks that reference with `aria-describedby`
 * while its card is shown), or a card some other surface opened. The card itself is never
 * inside the list - it is `fixed` over the page - so it is rendered beside the root here too.
 */
function Harness({
  card = "none",
  data,
  onPick,
  settleMs = 400,
}: {
  card?: "none" | "other" | "own";
  data: string | undefined;
  onPick?: (data: string | undefined) => void;
  settleMs?: number;
}) {
  const root = useRef<HTMLDivElement>(null);
  const listed = useMotionHold(data, root, settleMs);
  return (
    <>
      <div data-testid="motion-root" ref={root}>
        <a
          aria-describedby={card === "own" ? "ref-preview" : undefined}
          data-dispatch-ref="dispatch://CORE-1"
          href="/issues/CORE-1"
        >
          owner
        </a>
        <span data-testid="motion-data">{listed}</span>
        <button onClick={() => onPick?.(listed)} type="button">
          Pick
        </button>
      </div>
      {card === "none" ? null : <div data-testid="ref-card" id="ref-preview" role="tooltip" />}
    </>
  );
}

/** What the list is showing: the data the hold has adopted. */
function shown(): string | null {
  return screen.getByTestId("motion-data").textContent;
}

afterEach(() => {
  jest.useRealTimers();
});

test("holds new data until the pointer has settled", () => {
  jest.useFakeTimers();
  const view = render(<Harness data="first" />);

  try {
    const root = screen.getByTestId("motion-root");
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move this hold arms on.
    fireEvent.pointerMove(root);
    view.rerender(<Harness data="second" />);
    expect(shown()).toBe("first");

    act(() => {
      jest.advanceTimersByTime(399);
    });
    expect(shown()).toBe("first");
    act(() => {
      jest.advanceTimersByTime(1);
    });
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("a later pointer move re-arms the hold", () => {
  jest.useFakeTimers();
  const view = render(<Harness data="first" />);

  try {
    const root = screen.getByTestId("motion-root");
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move this hold arms on.
    fireEvent.pointerMove(root);
    view.rerender(<Harness data="second" />);
    act(() => {
      jest.advanceTimersByTime(200);
    });
    // user-event has no bare pointermove: a second move is what re-arms the hold, and hover would send a whole sequence.
    fireEvent.pointerMove(root);
    act(() => {
      jest.advanceTimersByTime(200);
    });
    expect(shown()).toBe("first");
    act(() => {
      jest.advanceTimersByTime(200);
    });
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("pointerleave adopts held data immediately", () => {
  jest.useFakeTimers();
  const view = render(<Harness data="first" />);

  try {
    const root = screen.getByTestId("motion-root");
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move this hold arms on.
    fireEvent.pointerMove(root);
    view.rerender(<Harness data="second" />);
    expect(shown()).toBe("first");
    // user-event has no bare pointerleave: unhover sends a mouse sequence and can set no relatedTarget.
    fireEvent.pointerLeave(root);
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("a press after movement keeps held data through its click, then adopts the latest data", () => {
  jest.useFakeTimers();
  const picked: (string | undefined)[] = [];
  const onPick = (data: string | undefined) => picked.push(data);
  const view = render(<Harness data="first" onPick={onPick} />);

  try {
    const pick = screen.getByRole("button", { name: "Pick" });
    // Bare events let the read land between movement and the press, and the settle timer expire
    // while the button is down, without user-event adding a different pointer sequence.
    fireEvent.pointerMove(pick);
    view.rerender(<Harness data="second" onPick={onPick} />);
    expect(shown()).toBe("first");
    fireEvent.pointerDown(pick);
    expect(shown()).toBe("first");
    act(() => jest.advanceTimersByTime(400));
    expect(shown()).toBe("first");
    view.rerender(<Harness data="third" onPick={onPick} />);
    // Release the raw down without user-event adding another press or advancing the held clock.
    fireEvent.pointerUp(pick);
    // Send this press's click in the same task as pointerup, before advancing the release timer.
    fireEvent.click(pick);
    expect(picked).toEqual(["first"]);
    expect(shown()).toBe("first");
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("third");
  } finally {
    view.unmount();
  }
});

test("a press with the pointer at rest before the list's first answer keeps that answer back through its click, then adopts it", () => {
  jest.useFakeTimers();
  const picked: (string | undefined)[] = [];
  const onPick = (data: string | undefined) => picked.push(data);
  const view = render(<Harness data={undefined} onPick={onPick} />);

  try {
    const pick = screen.getByRole("button", { name: "Pick" });
    // Only the raw down, with no move before it: the pointer rests on the button as it presses,
    // and user-event's click would send a move and the release with it.
    fireEvent.pointerDown(pick);
    view.rerender(<Harness data="first" onPick={onPick} />);
    expect(shown()).toBe("");
    // Release the raw down without user-event adding another press or advancing the held clock.
    fireEvent.pointerUp(pick);
    // Send this press's click in the same task as pointerup, before advancing the release timer.
    fireEvent.click(pick);
    expect(picked).toEqual([undefined]);
    expect(shown()).toBe("");
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

test("a press with the pointer at rest once the list shows its data holds nothing, and what lands under it is drawn at once", () => {
  jest.useFakeTimers();
  const view = render(<Harness data={undefined} />);

  try {
    view.rerender(<Harness data="first" />);
    const pick = screen.getByRole("button", { name: "Pick" });
    // Only the raw down, with no move before it: the pointer rests on the button as it presses.
    fireEvent.pointerDown(pick);
    view.rerender(<Harness data="second" />);
    expect(shown()).toBe("second");
    // Release the raw down without user-event adding another press or advancing the held clock.
    fireEvent.pointerUp(pick);
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test.each(["pointerUp", "pointerCancel"] as const)(
  "a press released outside the list by %s ends the hold",
  (release) => {
    jest.useFakeTimers();
    const view = render(<Harness data="first" />);
    try {
      const root = screen.getByTestId("motion-root");
      // user-event's hover sends a mouse sequence; arm only the motion hold before the read lands.
      fireEvent.pointerMove(root);
      view.rerender(<Harness data="second" />);
      // Send only pointerdown so the press stays held; user-event's click would release it too.
      fireEvent.pointerDown(root);
      // user-event's unhover sends a mouse sequence; send only pointerleave with an outside relatedTarget.
      fireEvent.pointerLeave(root, { relatedTarget: document.body });
      // user-event's hover adds mouse transitions; send only a move while this raw press stays down.
      fireEvent.pointerMove(root);
      act(() => jest.advanceTimersByTime(400));
      expect(shown()).toBe("first");
      fireEvent[release](document.body);
      act(() => jest.advanceTimersByTime(0));
      expect(shown()).toBe("second");
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["press lifetime H3 outside release", "pointerUp"],
  ["press lifetime H4 outside cancel", "pointerCancel"],
] as const)("%s", (_name, ending) => {
  jest.useFakeTimers();
  const picked: (string | undefined)[] = [];
  const onPick = (data: string | undefined) => picked.push(data);
  const view = render(<Harness data={undefined} onPick={onPick} />);
  try {
    fireEvent.pointerDown(screen.getByRole("button", { name: "Pick" }), { button: 0 });
    view.rerender(<Harness data="first" onPick={onPick} />);
    expect(shown()).toBe("");
    fireEvent[ending](document.body);
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("first");
    expect(picked).toEqual([]);
  } finally {
    view.unmount();
  }
});

// These are the shared press reader's synthetic interruption sequences, not observations of a
// browser's native menu or drag. Neither user-event's click nor its hover can send them alone.
for (const [name, button, end] of [
  ["press lifetime H5 contextmenu", 2, () => fireEvent.contextMenu(document.body, { button: 2 })],
  ["press lifetime H6 dragend", 0, () => fireEvent.dragEnd(document.body)],
  ["press lifetime H7 window blur", 0, () => fireEvent.blur(window)],
] as const) {
  for (const moving of [false, true]) {
    test(`${name}${moving ? " with a moving pointer" : ""}`, () => {
      jest.useFakeTimers();
      const picked: (string | undefined)[] = [];
      const onPick = (data: string | undefined) => picked.push(data);
      const initial = moving ? "previous" : undefined;
      const view = render(<Harness data={initial} onPick={onPick} />);
      try {
        const root = screen.getByTestId("motion-root");
        if (moving) fireEvent.pointerMove(root);
        fireEvent.pointerDown(root, { button });
        act(() => jest.advanceTimersByTime(400));
        expect(shown()).toBe(initial ?? "");
        end();
        // The answer can arrive after the interruption, but before its adoption task.
        view.rerender(<Harness data="first" onPick={onPick} />);
        act(() => jest.advanceTimersByTime(0));
        expect(shown()).toBe("first");
        expect(picked).toEqual([]);
      } finally {
        view.unmount();
      }
    });
  }
}

test("press lifetime H8 release before answer", () => {
  jest.useFakeTimers();
  const view = render(<Harness data={undefined} />);
  try {
    const pick = screen.getByRole("button", { name: "Pick" });
    fireEvent.pointerDown(pick, { button: 0 });
    fireEvent.pointerUp(document.body);
    act(() => jest.advanceTimersByTime(0));
    view.rerender(<Harness data="first" />);
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

test("press lifetime H8 undefined input later answers", () => {
  jest.useFakeTimers();
  const picked: (string | undefined)[] = [];
  const onPick = (data: string | undefined) => picked.push(data);
  const view = render(<Harness data={undefined} onPick={onPick} />);
  try {
    const pick = screen.getByRole("button", { name: "Pick" });
    fireEvent.pointerDown(pick, { button: 0 });
    fireEvent.pointerUp(pick);
    fireEvent.click(pick);
    act(() => jest.advanceTimersByTime(0));
    expect(picked).toEqual([undefined]);
    expect(shown()).toBe("");
    view.rerender(<Harness data="first" onPick={onPick} />);
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

function ChangingRoot({ data, version }: { data: string | undefined; version: string | null }) {
  const root = useRef<HTMLDivElement>(null);
  const listed = useMotionHold(data, root);
  return (
    <section data-testid="outer-scroller">
      <output data-testid="motion-data">{listed}</output>
      {version === null ? null : <div data-testid="motion-root" key={version} ref={root} />}
    </section>
  );
}

test.each([
  ["press lifetime H9 root replacement", "replacement"],
  ["press lifetime H9 root removal", null],
] as const)("%s", (_name, version) => {
  jest.useFakeTimers();
  const view = render(<ChangingRoot data={undefined} version="original" />);
  try {
    const previous = screen.getByTestId("motion-root");
    fireEvent.pointerDown(previous, { button: 0 });
    view.rerender(<ChangingRoot data={undefined} version={version} />);
    view.rerender(<ChangingRoot data="first" version="replacement" />);
    expect(shown()).toBe("first");
    // The detached node no longer arms this hook.
    fireEvent.pointerMove(previous);
    fireEvent.pointerDown(previous, { button: 0 });
    view.rerender(<ChangingRoot data="second" version="replacement" />);
    expect(shown()).toBe("second");
    act(() => jest.advanceTimersByTime(400));
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("press lifetime H10 movement after release", () => {
  jest.useFakeTimers();
  const view = render(<Harness data={undefined} />);
  try {
    const root = screen.getByTestId("motion-root");
    fireEvent.pointerDown(root, { button: 0 });
    view.rerender(<Harness data="first" />);
    fireEvent.pointerUp(document.body);
    fireEvent.pointerMove(root);
    act(() => jest.advanceTimersByTime(1));
    expect(shown()).toBe("");
    act(() => jest.advanceTimersByTime(398));
    expect(shown()).toBe("");
    act(() => jest.advanceTimersByTime(1));
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

test("press lifetime H13 touch compatibility click follows pointerup and focus", () => {
  jest.useFakeTimers();
  const picked: (string | undefined)[] = [];
  const onPick = (data: string | undefined) => picked.push(data);
  const view = render(<Harness data={undefined} onPick={onPick} />);
  try {
    const owner = screen.getByRole("link", { name: "owner" });
    const pick = screen.getByRole("button", { name: "Pick" });
    act(() => owner.focus());
    fireEvent.pointerDown(pick, { button: 0, pointerType: "touch" });
    view.rerender(<Harness data="first" onPick={onPick} />);
    fireEvent.pointerUp(pick, { button: 0, pointerType: "touch" });
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("");
    // A tap's compatibility mousedown moves focus after pointerup; user-event focuses at down.
    fireEvent.mouseDown(pick);
    act(() => pick.focus());
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("");
    fireEvent.mouseUp(pick);
    fireEvent.click(pick);
    expect(picked).toEqual([undefined]);
    expect(shown()).toBe("");
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

test("a press on the outer scrollbar does not hold the inner list's first data", () => {
  const view = render(<ChangingRoot data={undefined} version="list" />);
  try {
    fireEvent.pointerDown(screen.getByTestId("outer-scroller"), { button: 0 });
    view.rerender(<ChangingRoot data="first" version="list" />);
    expect(shown()).toBe("first");
    fireEvent.pointerUp(document.body);
  } finally {
    view.unmount();
  }
});

test("an unrelated completed press releases a stale list press it replaced", () => {
  jest.useFakeTimers();
  const view = render(<Harness data={undefined} />);
  try {
    fireEvent.pointerDown(screen.getByTestId("motion-root"), { button: 0 });
    view.rerender(<Harness data="first" />);
    fireEvent.pointerDown(document.body, { button: 0, pointerType: "touch" });
    fireEvent.pointerUp(document.body, { button: 0, pointerType: "touch" });
    fireEvent.click(document.body);
    act(() => jest.advanceTimersByTime(0));
    expect(shown()).toBe("first");
  } finally {
    view.unmount();
  }
});

test("without pointer movement, the next render adopts data synchronously", () => {
  const view = render(<Harness data="first" />);

  try {
    view.rerender(<Harness data="second" />);
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("the pointer moving onto the card a row opened keeps the hold until it settles", () => {
  jest.useFakeTimers();
  const view = render(<Harness card="own" data="first" />);

  try {
    const root = screen.getByTestId("motion-root");
    const card = screen.getByTestId("ref-card");
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move this hold arms on.
    fireEvent.pointerMove(root);
    view.rerender(<Harness card="own" data="second" />);
    expect(shown()).toBe("first");

    // The card opened under the resting pointer, so the next move lands inside it and the list
    // is left. The reader left nothing: the card is the row's own.
    // user-event has no bare pointerleave: unhover sends a mouse sequence and can set no relatedTarget.
    fireEvent.pointerLeave(root, { relatedTarget: card });
    expect(shown()).toBe("first");

    // Nothing more is heard from the pointer while it is over the card, so the settle ends the
    // hold as it ends any other.
    act(() => {
      jest.advanceTimersByTime(399);
    });
    expect(shown()).toBe("first");
    act(() => {
      jest.advanceTimersByTime(1);
    });
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});

test("a card no row of the list opened is somewhere else, and the hold is let go", () => {
  jest.useFakeTimers();
  const view = render(<Harness card="other" data="first" />);

  try {
    const root = screen.getByTestId("motion-root");
    const card = screen.getByTestId("ref-card");
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move this hold arms on.
    fireEvent.pointerMove(root);
    view.rerender(<Harness card="other" data="second" />);
    expect(shown()).toBe("first");
    // user-event has no bare pointerleave: unhover sends a mouse sequence and can set no relatedTarget.
    fireEvent.pointerLeave(root, { relatedTarget: card });
    expect(shown()).toBe("second");
  } finally {
    view.unmount();
  }
});
