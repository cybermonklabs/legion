import { expect, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for a scroll of the page.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { PanelPopover } from "./PanelPopover";
import type { PanelDismissal } from "./PanelPopoverBody";

function List({
  anchored = true,
  closings = [],
  dialog,
  focusOnOpen,
  staysPut,
}: {
  anchored?: boolean;
  closings?: PanelDismissal[];
  dialog?: boolean;
  focusOnOpen?: boolean;
  staysPut?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLButtonElement>(null);
  return (
    <>
      {anchored ? (
        <div data-testid="row" ref={row}>
          <button onClick={() => setOpen(true)} ref={opener} type="button">
            Hand on
          </button>
        </div>
      ) : null}
      <button type="button">Elsewhere</button>
      <button
        onClick={(event) => event.stopPropagation()}
        onMouseDown={(event) => event.stopPropagation()}
        onPointerDown={(event) => event.stopPropagation()}
        type="button"
      >
        Stopped
      </button>
      <PanelPopover
        anchorRef={row}
        className=""
        data-testid="panel"
        dialog={dialog}
        focusOnOpen={focusOnOpen}
        label="People"
        onOpenChange={(_open, how) => {
          closings.push(how);
          setOpen(false);
        }}
        open={open}
        returnFocusRef={opener}
        staysPut={staysPut}
      >
        <button type="button">Ann</button>
        <p>No one else</p>
      </PanelPopover>
    </>
  );
}

test("a panel under a row gives the focus back to the control it is told to, not to the row", async () => {
  const user = userEvent.setup();
  const view = render(<List />);
  try {
    const opener = screen.getByRole("button", { name: "Hand on" });
    await user.click(opener);
    expect(screen.getByRole("button", { name: "Ann" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByTestId("panel")).toBeNull();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a panel tells its host what closes it: Escape, Tab past its end, a press outside, its row gone", async () => {
  const user = userEvent.setup();
  const closings: PanelDismissal[] = [];
  const resizes = installResizeObserver();
  const view = render(<List closings={closings} />);
  try {
    const opener = screen.getByRole("button", { name: "Hand on" });
    await user.click(opener);
    await user.keyboard("{Escape}");
    await user.click(opener);
    await user.tab();
    await user.click(opener);
    await user.click(document.body);
    await user.click(opener);
    const row = screen.getByTestId("row");
    view.rerender(<List anchored={false} closings={closings} />);
    row.getClientRects = () => [] as unknown as DOMRectList;
    resizes.resize(row);
    expect(closings).toEqual(["escape", "tab", "press", "gone"]);
    expect(screen.queryByTestId("panel")).toBeNull();
  } finally {
    view.unmount();
    resizes.restore();
  }
});

test("a press of a control that keeps its press to itself closes the panel, and the panel says so", async () => {
  const user = userEvent.setup();
  const closings: PanelDismissal[] = [];
  const view = render(<List closings={closings} />);
  try {
    await user.click(screen.getByRole("button", { name: "Hand on" }));
    await user.click(screen.getByRole("button", { name: "Stopped" }));
    expect(closings).toEqual(["press"]);
    expect(screen.queryByTestId("panel")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a panel is a dialog unless its host says what is in it has a role of its own", async () => {
  const user = userEvent.setup();
  for (const dialog of [undefined, false]) {
    const view = render(<List dialog={dialog} />);
    try {
      await user.click(screen.getByRole("button", { name: "Hand on" }));
      expect(screen.getByTestId("panel").getAttribute("role")).toBe(
        dialog === false ? null : "dialog"
      );
    } finally {
      view.unmount();
    }
  }
});

test("a press on a panel's words takes the focus into the panel, and one with the focus already inside leaves it", async () => {
  const user = userEvent.setup();
  const view = render(<List />);
  try {
    await user.click(screen.getByRole("button", { name: "Hand on" }));
    const inside = screen.getByRole("button", { name: "Ann" });
    const words = screen.getByText("No one else");
    fireEvent.pointerDown(words);
    expect(inside).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    fireEvent.pointerDown(words);
    expect(screen.getByTestId("panel")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a panel takes the focus when it opens where its host says so by then, also where the host said otherwise while it was shut", async () => {
  const user = userEvent.setup();
  const view = render(<List focusOnOpen={false} />);
  try {
    view.rerender(<List focusOnOpen />);
    await user.click(screen.getByRole("button", { name: "Hand on" }));
    expect(screen.getByRole("button", { name: "Ann" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a panel leaves the focus where it is when it opens where its host says so by then, also where the host said otherwise while it was shut", async () => {
  const user = userEvent.setup();
  const view = render(<List focusOnOpen />);
  try {
    view.rerender(<List focusOnOpen={false} />);
    const opener = screen.getByRole("button", { name: "Hand on" });
    await user.click(opener);
    expect(screen.getByTestId("panel")).toBeTruthy();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

async function placeOf(panel: HTMLElement): Promise<number[]> {
  await act(async () => undefined);
  const { left, top, transform } = panel.parentElement?.style ?? {};
  const [, across = "", down = ""] = /^translate\((.+)px, (.+)px\)$/.exec(transform ?? "") ?? [];
  return [
    Number.parseFloat(left ?? "") + Number(across),
    Number.parseFloat(top ?? "") + Number(down),
  ];
}

test("a panel that stays put keeps its place while its row moves, and follows the row again from the reader's next scroll of the page", async () => {
  const user = userEvent.setup();
  const root = document.documentElement;
  const { innerHeight, innerWidth } = window;
  Object.defineProperties(root, {
    clientHeight: { configurable: true, get: () => innerHeight },
    clientWidth: { configurable: true, get: () => innerWidth },
  });
  const measure = Element.prototype.getBoundingClientRect;
  let top = 100;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-testid") === "row"
      ? new DOMRect(40, top, 90, 30)
      : measure.call(this);
  });
  const places: Record<string, number[][]> = {};
  const resizes = installResizeObserver();
  try {
    for (const staysPut of [false, true]) {
      top = 100;
      const view = render(<List staysPut={staysPut} />);
      try {
        await user.click(screen.getByRole("button", { name: "Hand on" }));
        const panel = screen.getByTestId("panel");
        const seen = [await placeOf(panel)];
        top = 160;
        fireEvent.scroll(panel);
        resizes.resize(screen.getByTestId("row"));
        seen.push(await placeOf(panel));
        fireEvent.scroll(window);
        seen.push(await placeOf(panel));
        places[staysPut ? "stays put" : "follows"] = seen;
      } finally {
        view.unmount();
      }
    }
  } finally {
    resizes.restore();
    spy.mockRestore();
    Reflect.deleteProperty(root, "clientHeight");
    Reflect.deleteProperty(root, "clientWidth");
  }
  expect(places).toEqual({
    follows: [
      [40, 134],
      [40, 194],
      [40, 194],
    ],
    "stays put": [
      [40, 134],
      [40, 134],
      [40, 194],
    ],
  });
});
