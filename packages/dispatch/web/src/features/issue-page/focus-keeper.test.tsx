import { expect, mock, test } from "bun:test";
import { hearPresses } from "@legion/design/ui";
// biome-ignore lint/style/noRestrictedImports: the press case needs a press, a blur and a removal inside one task, and user-event's press awaits between its events; the tap cases need a tap's order, its pointer up before the blur its mousedown makes, and user-event moves the focus as its pointer goes down; the cancelled, right-button, clickless and window-blur press cases need a pointercancel, a press of another button that moves no focus, a contextmenu with no pointerup, a pointerup with no click after it, and a blur of the window with a press under way; the press reader's own cases need each way a press ends, a dragend and the window's blur among them, alone after a bare pointerdown, which user-event has no form for.
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { userOnFakeClock } from "../../__tests__/user";
import { heldPress } from "../../components/held-press";
import { focusLossOwnerOf } from "../../lib/focus-loss";
import { holdHandOff } from "../../lib/write-press";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { type FocusFallback, useFocusKeeper } from "./focus-keeper";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

type SaveControl = "drawn" | "disabled" | "removed" | "replaced";

function Region({
  firstFallbackDisabled = false,
  save = "drawn",
  sibling = true,
}: {
  firstFallbackDisabled?: boolean;
  save?: SaveControl;
  sibling?: boolean;
}) {
  const region = useRef<HTMLDivElement>(null);
  useFocusKeeper(region, [
    ({ added, lost }) => added.find((element) => element.textContent === lost.textContent),
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='first']"),
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='second']"),
  ]);
  return (
    <div ref={region}>
      {save === "removed" ? null : (
        <button
          disabled={save === "disabled"}
          key={save === "replaced" ? "anew" : "first"}
          type="button"
        >
          Save
        </button>
      )}
      {sibling ? <button type="button">Sibling</button> : null}
      <button onMouseDown={(event) => event.preventDefault()} type="button">
        Details
      </button>
      <button data-fallback="first" disabled={firstFallbackDisabled} type="button">
        First fallback
      </button>
      <button data-fallback="second" type="button">
        Second fallback
      </button>
    </div>
  );
}

function button(name: string): HTMLElement {
  return screen.getByRole("button", { name });
}

test("a focused control that is removed hands the focus to the first fallback", async () => {
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    view.rerender(<Region save="removed" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
  }
});

test("a focused control drawn anew hands the focus to the replacement a fallback finds", async () => {
  const view = render(<Region />);
  try {
    const before = button("Save");
    act(() => before.focus());
    view.rerender(<Region save="replaced" />);
    await waitFor(() => expect(button("Save")).toHaveFocus());
    expect(button("Save")).not.toBe(before);
  } finally {
    view.unmount();
  }
});

test("a fallback that cannot hold the focus is passed over for the next one", async () => {
  const view = render(<Region firstFallbackDisabled />);
  try {
    act(() => button("Save").focus());
    view.rerender(<Region firstFallbackDisabled save="removed" />);
    await waitFor(() => expect(button("Second fallback")).toHaveFocus());
  } finally {
    view.unmount();
  }
});

test("a focus the reader put on the body stays there when the control is then disabled", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    await onFakeClock(async () => {
      act(() => button("Save").focus());
      act(() => button("Save").blur());
      await act(async () => {});
      view.rerender(<Region save="disabled" />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a focus on a control stays there when a sibling is removed", async () => {
  const view = render(<Region />);
  try {
    await onFakeClock(async () => {
      act(() => button("Save").focus());
      view.rerender(<Region sibling={false} />);
      await jump(1);
      expect(button("Save")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press on the page is the reader's move, even when the control then goes", async () => {
  const view = render(<Region />);
  try {
    await onFakeClock(async () => {
      act(() => button("Save").focus());
      // its press awaits between its events, and the keeper's check would run in that gap.
      fireEvent.pointerDown(document.body);
      act(() => button("Save").blur());
      view.rerender(<Region save="removed" />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press on the focused control is no move of the reader's when its write disables it", async () => {
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    await user.click(button("Save"));
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a press that moves no focus is no move of the reader's once they press a key", async () => {
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    await user.click(button("Details"));
    expect(button("Save")).toHaveFocus();
    await user.keyboard("{Enter}");
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a press that moves no focus is no move of the reader's when a write then disables the control", async () => {
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    await user.click(button("Details"));
    expect(button("Save")).toHaveFocus();
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a touch the browser cancels is no move of the reader's when a write then disables the control", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    // reader's write then disables Save. user-event has no form for a cancelled pointer.
    fireEvent.pointerDown(document.body, { button: 0, pointerType: "touch" });
    fireEvent.pointerCancel(document.body, { pointerType: "touch" });
    expect(button("Save")).toHaveFocus();
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a right press that moves no focus is no move of the reader's when a write then disables the control", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    // then disables Save. user-event moves the focus as its pointer goes down.
    fireEvent.pointerDown(document.body, { button: 2 });
    fireEvent.pointerUp(document.body, { button: 2 });
    expect(button("Save")).toHaveFocus();
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a right press whose context menu takes its pointerup is no move of the reader's when a write then disables the control", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    // contextmenu without a pointerup.
    fireEvent.pointerDown(document.body, { button: 2 });
    fireEvent.contextMenu(document.body, { button: 2 });
    expect(button("Save")).toHaveFocus();
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a press under way as the window blurs is no move of the reader's when a write then disables the control", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    // a blur of the window.
    fireEvent.pointerDown(document.body);
    fireEvent.blur(window);
    expect(button("Save")).toHaveFocus();
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a tap on the page is the reader's move, even when the control then goes", async () => {
  const view = render(<Region />);
  try {
    await onFakeClock(async () => {
      act(() => button("Save").focus());
      // click. user-event moves the focus as its pointer goes down.
      fireEvent.pointerDown(document.body);
      fireEvent.pointerUp(document.body);
      expect(button("Save")).toHaveFocus();
      act(() => button("Save").blur());
      // Save, all before the keeper's check of the blur runs.
      fireEvent.click(document.body);
      view.rerender(<Region save="removed" />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

function hearOnPage() {
  const view = render(
    <>
      <button type="button">Before</button>
      <button type="button">After</button>
    </>
  );
  act(() => button("Before").focus());
  const begin = mock(() => "begun");
  const done = mock(() => undefined);
  const stopHearing = hearPresses(document, begin, done);
  return {
    begin,
    done,
    stop: () => {
      stopHearing();
      view.unmount();
    },
  };
}

test.each([
  [
    "its pointerup once it has moved the focus",
    0,
    () => {
      act(() => button("After").focus());
      // A mouse press has moved the focus by its pointerup; user-event moves it as it goes down.
      fireEvent.pointerUp(document.body);
    },
  ],
  // A press of another button sends no click, so its pointerup alone ends it.
  ["the pointerup of a right press", 2, () => fireEvent.pointerUp(document.body, { button: 2 })],
  // A click with no pointerup before it, so that the click alone is what ends the press.
  ["its click", 0, () => fireEvent.click(document.body)],
  // A press the browser cancels, as a touch it turns into a scroll; user-event cancels none.
  ["its pointercancel", 0, () => fireEvent.pointerCancel(document.body)],
  // A press that becomes a drag with no pointercancel; user-event has no form for a drag.
  ["its dragend", 0, () => fireEvent.dragEnd(document.body)],
  // A right press whose context menu takes its pointerup; user-event sends none without one.
  ["the contextmenu of a right press", 2, () => fireEvent.contextMenu(document.body)],
  // The reader leaves the window mid-press; user-event has no form for a blur of the window.
  ["the window's blur", 0, () => fireEvent.blur(window)],
] as const)(
  "a press is over at %s, and done hears where the focus was as it began",
  (_ending, pressed, end) => {
    const { begin, done, stop } = hearOnPage();
    try {
      // A bare pointerdown, so that the ending alone is what ends the press.
      fireEvent.pointerDown(document.body, { button: pressed });
      expect(begin).toHaveBeenCalledTimes(1);
      expect(done).not.toHaveBeenCalled();
      end();
      expect(done).toHaveBeenCalledTimes(1);
      expect(done).toHaveBeenCalledWith(button("Before"), "begun");
    } finally {
      stop();
    }
  }
);

test.each([
  ["its pointerdown alone", (): void => undefined],
  // A tap moves the focus only after its pointer is up, from the mousedown the browser sends it.
  ["the pointerup of a tap that has moved no focus yet", () => fireEvent.pointerUp(document.body)],
  ["the blur of the control that held the focus", () => act(() => button("Before").blur())],
] as const)("a press is still under way after %s", (_step, step) => {
  const { done, stop } = hearOnPage();
  try {
    // A bare pointerdown of the primary button, which user-event follows with its own events.
    fireEvent.pointerDown(document.body, { button: 0 });
    step();
    expect(done).not.toHaveBeenCalled();
    // The press's click, which user-event sends only after a pointerdown of its own.
    fireEvent.click(document.body);
    expect(done).toHaveBeenCalledTimes(1);
    expect(done).toHaveBeenCalledWith(button("Before"), "begun");
  } finally {
    stop();
  }
});

test("a control that turns disabled gets the focus back once it is enabled again", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
    view.rerender(<Region />);
    await waitFor(() => expect(button("Save")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a Retry that fails twice has the focus back after each failure", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
    view.rerender(<Region />);
    await waitFor(() => expect(button("Save")).toHaveFocus());
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
    view.rerender(<Region />);
    await waitFor(() => expect(button("Save")).toHaveFocus());
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("a key the reader presses where the keeper put the focus keeps it there", async () => {
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(<Region />);
  try {
    act(() => button("Save").focus());
    view.rerender(<Region save="disabled" />);
    await waitFor(() => expect(button("First fallback")).toHaveFocus());
    await user.keyboard("{Enter}");
    view.rerender(<Region />);
    await act(async () => {});
    expect(button("First fallback")).toHaveFocus();
  } finally {
    view.unmount();
    stopFixup();
  }
});

function HandOnRegion({ answer, onHandOn }: { answer: Promise<void>; onHandOn: () => void }) {
  const region = useRef<HTMLDivElement>(null);
  const second = useRef<HTMLButtonElement>(null);
  const [answered, setAnswered] = useState(false);
  useFocusKeeper(region, [
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='first']"),
  ]);
  useEffect(() => {
    void answer.then(() => setAnswered(true));
  }, [answer]);
  useEffect(() => {
    if (!answered) return;
    if (document.activeElement === document.body) second.current?.focus();
    onHandOn();
  }, [answered, onHandOn]);
  return (
    <div ref={region}>
      {answered ? null : <button type="button">Save</button>}
      <button data-fallback="first" type="button">
        First fallback
      </button>
      <button ref={second} type="button">
        Second fallback
      </button>
    </div>
  );
}

const reactGlobals = globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean };

test("a site that hands the focus on from a passive effect keeps its own choice", async () => {
  const answer = Promise.withResolvers<void>();
  const handedOn = Promise.withResolvers<void>();
  const view = render(<HandOnRegion answer={answer.promise} onHandOn={handedOn.resolve} />);
  const actEnvironment = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  try {
    await onFakeClock(async () => {
      act(() => button("Save").focus());
      reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
      answer.resolve();
      await handedOn.promise;
      reactGlobals.IS_REACT_ACT_ENVIRONMENT = actEnvironment;
    });
    expect(button("Second fallback")).toHaveFocus();
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = actEnvironment;
    view.unmount();
  }
});

function HeldRetryRegion({
  fallbackDisabled,
  gone,
  onPress,
}: {
  fallbackDisabled: boolean;
  gone: boolean;
  onPress: () => void;
}) {
  const region = useRef<HTMLDivElement>(null);
  useFocusKeeper(region, [
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='first']"),
  ]);
  return (
    <main>
      <div ref={region}>
        <button data-fallback="first" disabled={fallbackDisabled} type="button">
          First fallback
        </button>
        {gone ? null : (
          <button {...heldPress(false, onPress)} type="button">
            Retry
          </button>
        )}
      </div>
      <button type="button">Next</button>
    </main>
  );
}

test.each([
  { fallbackDisabled: false, landing: "First fallback" },
  { fallbackDisabled: true, landing: "Next" },
])(
  "a control that goes while its press is live hands the focus to $landing",
  async ({ fallbackDisabled, landing }) => {
    const user = userEvent.setup();
    let release: () => void = () => {};
    const onPress = () => {
      release = holdHandOff();
    };
    const view = render(
      <HeldRetryRegion fallbackDisabled={fallbackDisabled} gone={false} onPress={onPress} />
    );
    try {
      act(() => button("Retry").focus());
      await user.keyboard("{Enter}");
      view.rerender(<HeldRetryRegion fallbackDisabled={fallbackDisabled} gone onPress={onPress} />);
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(button(landing));
    } finally {
      release();
      await afterFrameAndTasks();
      view.unmount();
    }
  }
);

const firstInBox: FocusFallback = ({ place }) =>
  place?.closest("[data-box]")?.querySelector("button");

function BoxRegion({ act: acts = true, shown = true }: { act?: boolean; shown?: boolean }) {
  const region = useRef<HTMLDivElement>(null);
  useFocusKeeper(region, [firstInBox]);
  return (
    <div ref={region}>
      <div data-box>
        {shown ? <span>{acts ? <button type="button">Act</button> : null}</span> : null}
        <button type="button">Chip</button>
      </div>
    </div>
  );
}

test("a control removed with its wrapper hands the focus to the one beside where it stood", async () => {
  const view = render(<BoxRegion />);
  try {
    act(() => button("Act").focus());
    view.rerender(<BoxRegion shown={false} />);
    await waitFor(() => expect(button("Chip")).toHaveFocus());
  } finally {
    view.unmount();
  }
});

test("a control removed just before its wrapper hands the focus to the one beside where it stood", async () => {
  const view = render(<BoxRegion />);
  try {
    act(() => button("Act").focus());
    view.rerender(<BoxRegion act={false} />);
    view.rerender(<BoxRegion shown={false} />);
    await waitFor(() => expect(button("Chip")).toHaveFocus());
  } finally {
    view.unmount();
  }
});

type LayerState = "open" | "hidden" | "removed";

function Popover({ onDismiss, onDone }: { onDismiss: () => void; onDone: () => void }) {
  const panel = useRef<HTMLDivElement>(null);
  const first = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    first.current?.focus();
  }, []);
  useEffect(() => {
    const outside = (event: PointerEvent) => {
      if (event.target instanceof Node && panel.current?.contains(event.target)) return;
      onDismiss();
    };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [onDismiss]);
  return createPortal(
    <div ref={panel}>
      <button ref={first} type="button">
        Label one
      </button>
      <button type="button">Label two</button>
      <button onClick={onDone} type="button">
        Done
      </button>
    </div>,
    document.body
  );
}

function LayerRegion({
  close = true,
  layer = "open",
  loadMore = false,
  opener = true,
  palette = false,
}: {
  close?: boolean;
  layer?: LayerState;
  loadMore?: boolean;
  opener?: boolean;
  palette?: boolean;
}) {
  const region = useRef<HTMLDivElement>(null);
  const editLabels = useRef<HTMLButtonElement>(null);
  const [popover, setPopover] = useState(false);
  const [shut, setShut] = useState(false);
  useFocusKeeper(region, [
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='first']"),
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='second']"),
  ]);
  return (
    <>
      <div ref={region}>
        {opener ? <button type="button">Opener</button> : null}
        <button
          onClick={() => setShut(true)}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
        >
          Details
        </button>
        <button data-fallback="first" type="button">
          First fallback
        </button>
        <button data-fallback="second" type="button">
          Second fallback
        </button>
      </div>
      {loadMore ? <button type="button">Load more</button> : null}
      {layer === "removed" ? null : (
        <aside hidden={layer === "hidden" || shut} {...{ [DETAILS_ATTRIBUTE]: "" }}>
          {close ? <button type="button">Close</button> : null}
          <button onClick={() => setPopover(true)} ref={editLabels} type="button">
            Edit labels
          </button>
          {popover ? (
            <Popover
              onDismiss={() => setPopover(false)}
              onDone={() => {
                editLabels.current?.focus();
                setPopover(false);
              }}
            />
          ) : null}
          <aside role="dialog">
            <button type="button">Field</button>
          </aside>
        </aside>
      )}
      {palette ? (
        <div aria-label="Search" role="dialog">
          <button type="button">Search</button>
        </div>
      ) : null}
    </>
  );
}

async function openLayer(): Promise<void> {
  act(() => button("Opener").focus());
  act(() => button("Close").focus());
  await act(async () => {});
}

test("a layer that closes after a write removed its opener hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      expect(button("Close")).toHaveFocus();
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      expect(document.body).toHaveFocus();
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("the loss of a layer's opener is the keeper's own from the moment the opener goes until the reader is back on the page", async () => {
  const view = render(<LayerRegion loadMore />);
  try {
    await onFakeClock(async () => {
      const owns = focusLossOwnerOf(button("Opener"));
      await openLayer();
      expect(owns?.(), "the opener still stands").toBe(false);
      view.rerender(<LayerRegion loadMore opener={false} />);
      await jump(1);
      expect(owns?.(), "the opener is gone and its layer is open").toBe(true);
      act(() => button("Load more").focus());
      expect(owns?.(), "the reader is back on the page").toBe(false);
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes while its opener stays moves no focus", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion layer="removed" />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press on the page before the layer closes is the reader's move, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      await user.click(document.body);
      expect(document.body).toHaveFocus();
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes after a press on the page and a focus back in the layer hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      await user.click(document.body);
      expect(document.body).toHaveFocus();
      act(() => button("Close").focus());
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a focus lost inside a layer still open stays where it fell, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      view.rerender(<LayerRegion close={false} opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer hidden with the focus still on its Close hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      expect(screen.getByRole("button", { hidden: true, name: "Close" })).toHaveFocus();
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer closed after the focus left a dialog inside it for the layer's Close hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      act(() => button("Opener").focus());
      act(() => button("Field").focus());
      await act(async () => {});
      act(() => button("Close").focus());
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      expect(button("Close")).toHaveFocus();
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes after a popover it opened gave the focus back hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      await user.click(button("Edit labels"));
      expect(button("Label one")).toHaveFocus();
      await user.click(button("Label two"));
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      await user.click(button("Done"));
      expect(button("Edit labels")).toHaveFocus();
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes with the focus in a popover it opened hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      await user.click(button("Edit labels"));
      await user.click(button("Label two"));
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      expect(button("Label two")).toHaveFocus();
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      expect(document.body).toHaveFocus();
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes while a popover it opened keeps the focus moves no focus, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      await user.click(button("Edit labels"));
      expect(button("Label one")).toHaveFocus();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      await jump(1);
      expect(button("Label one")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press that keeps the focus where it is and closes the layer is no move of the reader's, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      await user.click(button("Details"));
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press that moves no focus from the body, after a press inside the layer, is no move of the reader's, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      const layer = document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`);
      if (layer === null) throw new Error("the layer is not drawn");
      await user.click(layer);
      expect(document.body).toHaveFocus();
      await user.click(button("Details"));
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press that shuts a popover as it begins, keeps the focus where it fell and closes the layer is no move of the reader's, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await openLayer();
      await user.click(button("Edit labels"));
      expect(button("Label one")).toHaveFocus();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      await user.click(button("Details"));
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a tap on the page before the layer closes is the reader's move, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      // the body, before its click. user-event moves the focus as its pointer goes down.
      fireEvent.pointerDown(document.body);
      fireEvent.pointerUp(document.body);
      expect(button("Close")).toHaveFocus();
      act(() => button("Close").blur());
      // The tap's click comes last, on the same blank part of the page.
      fireEvent.click(document.body);
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a press on the page that moved the focus by its pointerup is the reader's move with no click after it, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      const region = button("Details").parentElement;
      if (region === null) throw new Error("the region is not drawn");
      // user-event moves the focus as its pointer goes down, and sends a click on release.
      fireEvent.pointerDown(document.body);
      act(() => button("Close").blur());
      fireEvent.pointerUp(region);
      expect(document.body).toHaveFocus();
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes after the focus came back into the region moves no focus, though its opener is gone", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      act(() => button("Second fallback").focus());
      act(() => button("Second fallback").blur());
      await act(async () => {});
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      view.rerender(<LayerRegion layer="removed" opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes after the reader went on to the page moves no focus, though its opener is gone", async () => {
  const view = render(<LayerRegion loadMore />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion loadMore opener={false} />);
      await jump(1);
      act(() => button("Load more").focus());
      view.rerender(<LayerRegion opener={false} />);
      expect(document.body).toHaveFocus();
      await jump(1);
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      await jump(1);
      expect(document.body).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

test("a layer that closes after a dialog the app drew gave the focus back into it hands the focus to the first fallback", async () => {
  const view = render(<LayerRegion />);
  try {
    await onFakeClock(async () => {
      await openLayer();
      view.rerender(<LayerRegion opener={false} />);
      await jump(1);
      view.rerender(<LayerRegion opener={false} palette />);
      act(() => button("Search").focus());
      view.rerender(<LayerRegion opener={false} />);
      act(() => button("Close").focus());
      await jump(1);
      expect(button("Close")).toHaveFocus();
      view.rerender(<LayerRegion layer="hidden" opener={false} />);
      await jump(1);
      expect(button("First fallback")).toHaveFocus();
    });
  } finally {
    view.unmount();
  }
});

function PlaceLayerRegion({
  layer = "open",
  opener = true,
  places,
  wrapped,
}: {
  layer?: LayerState;
  opener?: boolean;
  places: (HTMLElement | null)[];
  wrapped: boolean;
}) {
  const region = useRef<HTMLDivElement>(null);
  useFocusKeeper(region, [
    (loss) => {
      places.push(loss.place);
      return firstInBox(loss);
    },
    ({ root }) => root.querySelector<HTMLElement>("[data-fallback='first']"),
  ]);
  const control = <button type="button">Opener</button>;
  const drawn = wrapped ? <span>{control}</span> : control;
  return (
    <>
      <div ref={region}>
        <div data-box>
          {opener ? drawn : null}
          <button type="button">Chip</button>
        </div>
        <button data-fallback="first" type="button">
          First fallback
        </button>
      </div>
      {layer === "removed" ? null : (
        <aside hidden={layer === "hidden"} {...{ [DETAILS_ATTRIBUTE]: "" }}>
          <button type="button">Close</button>
        </aside>
      )}
    </>
  );
}

test.each([
  ["alone", false],
  ["inside a wrapper that goes with it", true],
] as const)(
  "a layer that closes after a write removed its opener, %s, hands the focus to the control beside where it stood",
  async (_where, wrapped) => {
    const places: (HTMLElement | null)[] = [];
    const view = render(<PlaceLayerRegion places={places} wrapped={wrapped} />);
    try {
      await onFakeClock(async () => {
        const box = document.querySelector<HTMLElement>("[data-box]");
        await openLayer();
        view.rerender(<PlaceLayerRegion opener={false} places={places} wrapped={wrapped} />);
        await jump(1);
        view.rerender(
          <PlaceLayerRegion layer="removed" opener={false} places={places} wrapped={wrapped} />
        );
        await jump(1);
        expect(places).toHaveLength(1);
        expect(places[0]).toBe(box);
        expect(button("Chip")).toHaveFocus();
      });
    } finally {
      view.unmount();
    }
  }
);
