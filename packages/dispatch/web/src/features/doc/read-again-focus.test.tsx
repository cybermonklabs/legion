import { describe, expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { useReadAgainFocus } from "./read-again-focus";

type Kind = "rows" | "part";

function Part({
  again,
  drawn,
  gone = false,
  heading = 0,
  kind,
}: {
  again: boolean;
  drawn: number;
  gone?: boolean;
  heading?: number;
  kind: Kind;
}): ReactNode {
  const holder = useRef<HTMLHeadingElement>(null);
  const rows = useRef<HTMLUListElement>(null);
  const focus = useReadAgainFocus(
    kind === "rows"
      ? { attribute: "data-row", holder, readingAgain: again, rows }
      : { holder, readingAgain: again }
  );
  return (
    <div>
      <button type="button">Aside</button>
      <h2 key={heading} ref={holder} tabIndex={-1}>
        Rows
      </h2>
      <ul {...focus} ref={rows}>
        {again || gone
          ? null
          : ["a", "b"].map((row) => (
              <li data-row={row} key={row}>
                <button type="button">Open {row}</button>
              </li>
            ))}
        {again ? null : (
          <li>
            <button type="button">More</button>
          </li>
        )}
      </ul>
      <button type="button">Elsewhere</button>
      <output>{drawn}</output>
    </div>
  );
}

function focused(): string {
  const active = document.activeElement;
  return active === null || active === document.body ? "body" : (active.textContent ?? "");
}

function button(name: string): HTMLElement {
  return screen.getByRole("button", { name });
}

function holder(): HTMLElement {
  return screen.getByRole("heading", { name: "Rows" });
}

async function settle(): Promise<void> {
  await act(async () => {});
}

const BEFORE = {
  "in a row": async () => {},
  "on body": async (user: UserEvent) => {
    await user.click(document.body);
  },
  "on another control": async () => {
    act(() => button("Aside").focus());
  },
} as const;

const WHILE_READ = {
  "in a row": "Rows",
  "on body": "body",
  "on another control": "Aside",
} as const;

const ACTS = {
  nothing: async () => {},
  "focus elsewhere": async () => {
    act(() => button("Elsewhere").focus());
  },
  "blur to body": async () => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) act(() => active.blur());
  },
  "press on the page": async (user: UserEvent) => {
    await user.click(document.body);
  },
  "press on the holder": async (user: UserEvent) => {
    await user.click(holder());
  },
  "moving key": async (user: UserEvent) => {
    await user.keyboard("{ArrowDown}");
  },
  "Space key": async (user: UserEvent) => {
    await user.keyboard(" ");
  },
  wheel: async () => {
    act(() => void document.body.dispatchEvent(new WheelEvent("wheel", { bubbles: true })));
  },
  "touch that goes on": async () => {
    act(() => void document.body.dispatchEvent(new Event("touchmove", { bubbles: true })));
  },
  "leave and come back to the holder": async () => {
    act(() => button("Elsewhere").focus());
    act(() => holder().focus());
  },
  "blur to body and come back to the holder": async () => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) act(() => active.blur());
    await settle();
    act(() => holder().focus());
  },
} as const;

const CASES: readonly (readonly [keyof typeof BEFORE, keyof typeof ACTS, string, string])[] = [
  ["in a row", "nothing", "Open b", "Rows"],
  ["in a row", "focus elsewhere", "Elsewhere", "Elsewhere"],
  ["in a row", "blur to body", "body", "body"],
  ["in a row", "press on the page", "body", "body"],
  ["in a row", "press on the holder", "Rows", "Rows"],
  ["in a row", "moving key", "Rows", "Rows"],
  ["in a row", "Space key", "Rows", "Rows"],
  ["in a row", "wheel", "Rows", "Rows"],
  ["in a row", "touch that goes on", "Rows", "Rows"],
  ["in a row", "leave and come back to the holder", "Rows", "Rows"],
  ["in a row", "blur to body and come back to the holder", "Rows", "Rows"],
  ["on body", "nothing", "body", "body"],
  ["on body", "focus elsewhere", "Elsewhere", "Elsewhere"],
  ["on body", "blur to body", "body", "body"],
  ["on body", "press on the page", "body", "body"],
  ["on body", "press on the holder", "Rows", "Rows"],
  ["on body", "moving key", "body", "body"],
  ["on body", "Space key", "body", "body"],
  ["on body", "leave and come back to the holder", "Rows", "Rows"],
  ["on body", "blur to body and come back to the holder", "Rows", "Rows"],
  ["on another control", "nothing", "Aside", "Aside"],
  ["on another control", "focus elsewhere", "Elsewhere", "Elsewhere"],
  ["on another control", "blur to body", "body", "body"],
  ["on another control", "press on the page", "body", "body"],
  ["on another control", "press on the holder", "Rows", "Rows"],
  ["on another control", "moving key", "Aside", "Aside"],
  ["on another control", "Space key", "Aside", "Aside"],
  ["on another control", "leave and come back to the holder", "Rows", "Rows"],
  ["on another control", "blur to body and come back to the holder", "Rows", "Rows"],
];

describe.each<Kind>(["rows", "part"])("%s", (kind) => {
  for (const [before, between, rowsAfter, partAfter] of CASES) {
    for (const pending of [0, 2]) {
      const after = kind === "rows" ? rowsAfter : partAfter;
      test(`focus ${before}, then ${between}, ${pending} pending renders: ${after} after the read`, async () => {
        const user = userEvent.setup();
        const view = render(<Part again={false} drawn={0} kind={kind} />);
        try {
          act(() => button("Open b").focus());
          await BEFORE[before](user);
          await settle();

          view.rerender(<Part again drawn={0} kind={kind} />);
          await settle();
          expect(focused()).toBe(WHILE_READ[before]);

          await ACTS[between](user);
          await settle();
          const placed = focused();
          for (let drawn = 1; drawn <= pending; drawn += 1) {
            view.rerender(<Part again drawn={drawn} kind={kind} />);
            await settle();
          }
          expect(focused()).toBe(placed);

          view.rerender(<Part again={false} drawn={pending} kind={kind} />);
          await settle();
          expect(focused()).toBe(after);
        } finally {
          view.unmount();
        }
      });
    }
  }

  test("a row that went with the focus in it before the read gives the holder no focus when the rows are read again", async () => {
    const view = render(<Part again={false} drawn={0} kind={kind} />);
    try {
      act(() => button("Open b").focus());
      view.rerender(<Part again={false} drawn={0} gone kind={kind} />);
      await settle();
      view.rerender(<Part again={false} drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("body");

      view.rerender(<Part again drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("body");
      view.rerender(<Part again={false} drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("body");
    } finally {
      view.unmount();
    }
  });

  test("a holder drawn anew while the rows are read again leaves the focus where it fell", async () => {
    const view = render(<Part again={false} drawn={0} kind={kind} />);
    try {
      act(() => button("Open b").focus());
      view.rerender(<Part again drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("Rows");

      view.rerender(<Part again drawn={0} heading={1} kind={kind} />);
      await settle();
      expect(focused()).toBe("body");
      view.rerender(<Part again={false} drawn={0} heading={1} kind={kind} />);
      await settle();
      expect(focused()).toBe("body");
    } finally {
      view.unmount();
    }
  });

  test("a control of the part in no row that goes while the rows are read again gives the holder the focus, and nothing back after the read", async () => {
    const view = render(<Part again={false} drawn={0} kind={kind} />);
    try {
      act(() => button("More").focus());
      view.rerender(<Part again drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("Rows");
      view.rerender(<Part again={false} drawn={0} kind={kind} />);
      await settle();
      expect(focused()).toBe("Rows");
    } finally {
      view.unmount();
    }
  });
});

function Landing({
  again,
  controls,
  gone = false,
  land,
  places,
  standIn,
}: {
  again: boolean;
  controls: readonly string[];
  gone?: boolean;
  land?: (element: HTMLElement) => void;
  places?: (row: HTMLElement) => readonly HTMLElement[];
  standIn?: (row: string) => HTMLElement | null;
}): ReactNode {
  const holder = useRef<HTMLHeadingElement>(null);
  const rows = useRef<HTMLUListElement>(null);
  const focus = useReadAgainFocus({
    attribute: "data-row",
    holder,
    readingAgain: again,
    rows,
    ...(land === undefined ? {} : { land }),
    ...(places === undefined ? {} : { places }),
    ...(standIn === undefined ? {} : { standIn }),
  });
  return (
    <div>
      <h2 ref={holder} tabIndex={-1}>
        Rows
      </h2>
      <ul {...focus} ref={rows}>
        {again || gone ? null : (
          <li data-row="b">
            Row b
            {controls.map((name) => (
              <button key={name} type="button">
                {name}
              </button>
            ))}
          </li>
        )}
        {standIn === undefined ? null : (
          <li>
            <button type="button">Fold</button>
          </li>
        )}
      </ul>
    </div>
  );
}

test("a row read again without the control that held the focus gives the focus to its first control", async () => {
  const view = render(<Landing again={false} controls={["Open b", "Close b"]} />);
  try {
    act(() => button("Close b").focus());
    view.rerender(<Landing again controls={[]} />);
    await settle();
    expect(focused()).toBe("Rows");
    view.rerender(<Landing again={false} controls={["Open b"]} />);
    await settle();
    expect(focused()).toBe("Open b");
  } finally {
    view.unmount();
  }
});

test("a row read again with no control takes the focus itself", async () => {
  const view = render(<Landing again={false} controls={["Open b"]} />);
  try {
    act(() => button("Open b").focus());
    view.rerender(<Landing again controls={[]} />);
    await settle();
    view.rerender(<Landing again={false} controls={[]} />);
    await settle();
    expect(focused()).toBe("Row b");
    expect(document.activeElement, "a row no browser would focus").toHaveAttribute(
      "tabindex",
      "-1"
    );
  } finally {
    view.unmount();
  }
});

test.each([
  ["in the page leaves the page where it was", "static", [[{ top: 900 }]]],
  ["in a panel over the page that does not scroll moves nothing beside it", "fixed", []],
])("a list read again without the row that held the focus, %s", async (_, position, scrolls) => {
  const own = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrolledTo = (value: number) =>
    Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });
  const scrollTo = spyOn(window, "scrollTo").mockImplementation(() => undefined);
  const view = render(<Part again={false} drawn={0} kind="rows" />);
  view.container.style.position = position;
  try {
    act(() => button("Open b").focus());
    scrolledTo(900);
    document.dispatchEvent(new Event("scroll"));
    view.rerender(<Part again drawn={0} kind="rows" />);
    await settle();
    scrolledTo(100);
    view.rerender(<Part again={false} drawn={0} gone kind="rows" />);
    await settle();
    expect(focused()).toBe("Rows");
    expect(scrollTo.mock.calls as unknown[]).toEqual(scrolls);
  } finally {
    view.unmount();
    scrollTo.mockRestore();
    if (own === undefined) Reflect.deleteProperty(window, "scrollY");
    else Object.defineProperty(window, "scrollY", own);
  }
});

test("a row read again stands where it last stood on the screen, while lines above it still change, until the reader acts", async () => {
  const sizes = installResizeObserver();
  const view = render(<Part again={false} drawn={0} kind="rows" />);
  const panel = view.container;
  panel.style.overflowY = "auto";
  let above = 300;
  let scrolled = 200;
  Object.defineProperties(panel, {
    clientHeight: { configurable: true, value: 600 },
    scrollHeight: { configurable: true, value: 4000 },
    scrollTop: {
      configurable: true,
      get: () => scrolled,
      set: (value: number) => {
        scrolled = value;
      },
    },
  });
  const rects = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return new DOMRect(0, this.dataset.row === "b" ? above - scrolled : 0, 300, 40);
  });
  const top = () =>
    view.container.querySelector<HTMLElement>('[data-row="b"]')?.getBoundingClientRect().top;
  const readAgain = async (taller: number) => {
    view.rerender(<Part again drawn={0} kind="rows" />);
    await settle();
    above += taller;
    view.rerender(<Part again={false} drawn={0} kind="rows" />);
    await settle();
    expect(focused()).toBe("Open b");
  };
  try {
    act(() => button("Open b").focus());
    above += 40;
    sizes.resize();
    expect(top(), "a line that came in above the row").toBe(140);

    await readAgain(25);
    expect(top(), "the first read").toBe(140);
    await readAgain(-10);
    expect(top(), "a second read at once").toBe(140);
    above += 30;
    sizes.resize();
    expect(top(), "a line above it that got taller after the read").toBe(140);

    act(() => void document.body.dispatchEvent(new WheelEvent("wheel", { bubbles: true })));
    above += 50;
    sizes.resize();
    expect(top(), "the same once the reader acted").toBe(190);
  } finally {
    view.unmount();
    rects.mockRestore();
    sizes.restore();
  }
  expect(sizes.live(), "the page still watches the list after it went").toBe(0);
});

test("the caller's landing gives the focus back to the row read again", async () => {
  const landed: string[] = [];
  const land = (element: HTMLElement) => {
    landed.push(element.textContent ?? "");
    element.focus();
  };
  const view = render(<Landing again={false} controls={["Open b"]} land={land} />);
  try {
    act(() => button("Open b").focus());
    view.rerender(<Landing again controls={[]} land={land} />);
    await settle();
    view.rerender(<Landing again={false} controls={["Open b"]} land={land} />);
    await settle();
    expect(landed).toEqual(["Open b"]);
    expect(focused()).toBe("Open b");
  } finally {
    view.unmount();
  }
});

test("a caller that counts the row itself among its places gives the focus back to the row, not to its first control", async () => {
  const places = (row: HTMLElement) => [row, ...row.querySelectorAll<HTMLElement>("button")];
  const view = render(<Landing again={false} controls={["Open b"]} places={places} />);
  try {
    act(() => {
      const row = document.querySelector<HTMLElement>('[data-row="b"]');
      if (row !== null) row.tabIndex = -1;
      row?.focus();
    });
    expect(document.activeElement?.getAttribute("data-row")).toBe("b");
    view.rerender(<Landing again controls={[]} places={places} />);
    await settle();
    expect(focused()).toBe("Rows");
    view.rerender(<Landing again={false} controls={["Open b"]} places={places} />);
    await settle();
    expect(document.activeElement?.getAttribute("data-row")).toBe("b");
  } finally {
    view.unmount();
  }
});

test("a row the read again no longer draws gives the focus to the caller's stand-in for it", async () => {
  const asked: string[] = [];
  const standIn = (row: string) => {
    asked.push(row);
    return button("Fold");
  };
  const view = render(<Landing again={false} controls={["Open b"]} standIn={standIn} />);
  try {
    act(() => button("Open b").focus());
    view.rerender(<Landing again controls={[]} standIn={standIn} />);
    await settle();
    expect(focused()).toBe("Rows");
    view.rerender(<Landing again={false} controls={["Open b"]} gone standIn={standIn} />);
    await settle();
    expect([asked, focused()]).toEqual([["b"], "Fold"]);
  } finally {
    view.unmount();
  }
});
