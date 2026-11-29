import { expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, useState } from "react";

import { KeymapProvider } from "../shell/KeymapProvider";
import { DIALOG_RETURN_ATTRIBUTE, useDialog } from "../shell/useDialog";

/** The search palette's stand-in: a dialog drawn beside the page, outside every row. */
function Palette({ onClose }: { onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      <button type="button">Search</button>
    </div>
  );
}

/** The search bar's stand-in: the same palette, whose box focuses itself as it is drawn
 *  (`autoFocus`), in the commit that opens the dialog, before any layout effect of the dialog's. */
function FieldPalette({ onClose }: { onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      {/* biome-ignore lint/a11y/noAutofocus: a field that takes the focus as it is drawn is the case under test */}
      <input aria-label="Search for" autoFocus />
    </div>
  );
}

/** The navigation sheet's stand-in: a dialog whose Open search closes it and opens the palette in
 *  one handler, as the navigation sheet's Search and New issue do (`app.tsx`). */
function Sheet({ onClose, onSearch }: { onClose: () => void; onSearch: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Sheet" ref={dialog.containerRef} role="dialog">
      <button onClick={onSearch} type="button">
        Open search
      </button>
    </div>
  );
}

/**
 * A row whose acts are drawn only while the focus is inside the row, as a focused row of the new
 * page draws its Copy reference, a palette that Ctrl+K opens and Escape closes, and a sheet that
 * the row's Menu opens. `marked` puts the dialog's return mark on the row, as `NodeRow` does on
 * its focusable element, and `field` draws the palette whose box focuses itself.
 */
function Page({ field = false, marked }: { field?: boolean; marked: boolean }) {
  const [open, setOpen] = useState(false);
  const [sheet, setSheet] = useState(false);
  const [within, setWithin] = useState(false);
  useEffect(() => {
    const openOnK = (event: KeyboardEvent) => {
      if (event.ctrlKey && event.key === "k") setOpen(true);
    };
    document.addEventListener("keydown", openOnK);
    return () => document.removeEventListener("keydown", openOnK);
  }, []);
  return (
    <>
      <div
        {...{ [DIALOG_RETURN_ATTRIBUTE]: marked ? "" : undefined }}
        onBlur={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget)) setWithin(false);
        }}
        onFocus={() => setWithin(true)}
        role="treeitem"
        tabIndex={-1}
      >
        The row's words
        {within ? <button type="button">Copy reference</button> : null}
        {within ? (
          <button onClick={() => setSheet(true)} type="button">
            Menu
          </button>
        ) : null}
      </div>
      {open ? (
        field ? (
          <FieldPalette onClose={() => setOpen(false)} />
        ) : (
          <Palette onClose={() => setOpen(false)} />
        )
      ) : null}
      {sheet ? (
        <Sheet
          onClose={() => setSheet(false)}
          onSearch={() => {
            setSheet(false);
            setOpen(true);
          }}
        />
      ) : null}
    </>
  );
}

/** Draws the page, focuses the row's act, opens the palette from it and closes it with Escape,
 *  once the palette has taken the focus and the act has gone with the row's focus. `beforeEscape`
 *  is given the row just before the Escape. */
async function closeAfterTheActWent(
  marked: boolean,
  beforeEscape?: (row: HTMLElement) => void
): Promise<() => void> {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Page marked={marked} />
    </KeymapProvider>
  );
  act(() => screen.getByRole("treeitem").focus());
  act(() => screen.getByRole("button", { name: "Copy reference" }).focus());
  await user.keyboard("{Control>}k{/Control}");
  await waitFor(() => expect(screen.getByRole("button", { name: "Search" })).toHaveFocus());
  expect(
    screen.queryByRole("button", { name: "Copy reference" }),
    "the act stayed drawn once the row lost the focus to the palette"
  ).toBeNull();
  beforeEscape?.(screen.getByRole("treeitem"));
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog"), "Escape left the palette open").toBeNull();
  return () => view.unmount();
}

// The close gives the focus back without scrolling the page (`preventScroll`), as every return of
// the focus does: a reader who scrolled while the palette was open stays where they scrolled.
test("a dialog closed after its act has gone gives the focus to the act's row", async () => {
  let rowFocus: { mock: { calls: unknown[][] } } | undefined;
  const unmount = await closeAfterTheActWent(true, (row) => {
    rowFocus = spyOn(row, "focus");
  });
  try {
    expect(
      screen.getByRole("treeitem"),
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
    expect(rowFocus?.mock.calls, "the palette's close scrolled the page to the row").toEqual([
      [{ preventScroll: true }],
    ]);
  } finally {
    unmount();
  }
});

test("with no marked ancestor the focus goes to the body, as before", async () => {
  const unmount = await closeAfterTheActWent(false);
  try {
    expect(
      document.body,
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    unmount();
  }
});

// A dialog whose field focuses itself as it opens - the search bar's box, by `autoFocus` - finds
// the focus in that field at its layout effect, and reads the act it was opened from before that
// field took it (`openerRef`). The row marked around the act is the act's: closed after the act
// has gone with the row's focus, the palette gives the focus to that row, without scrolling the
// page. Read around the field, which stands in no row, the mark gave it to the body.
test("a dialog whose field focused itself, closed after its act has gone, gives the focus to the act's row", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Page field marked />
    </KeymapProvider>
  );
  try {
    act(() => screen.getByRole("treeitem").focus());
    act(() => screen.getByRole("button", { name: "Copy reference" }).focus());
    await user.keyboard("{Control>}k{/Control}");
    await waitFor(() => expect(screen.getByRole("textbox", { name: "Search for" })).toHaveFocus());
    expect(
      screen.queryByRole("button", { name: "Copy reference" }),
      "the act stayed drawn once the row lost the focus to the palette's box"
    ).toBeNull();
    const row = screen.getByRole("treeitem");
    const rowFocus = spyOn(row, "focus");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog"), "Escape left the palette open").toBeNull();
    expect(
      row,
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
    expect(rowFocus.mock.calls, "the palette's close scrolled the page to the row").toEqual([
      [{ preventScroll: true }],
    ]);
  } finally {
    view.unmount();
  }
});

// The row's Menu opens the sheet, whose Open search closes it and opens the palette in one
// handler: the sheet hands its target, the Menu, to the palette (`handOverFocus`). The Menu went
// with the row's focus as the sheet opened, so the palette gives the focus to the Menu's row.
test("a dialog that the act's dialog hands its target to gives the focus to the act's row", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Page marked />
    </KeymapProvider>
  );
  try {
    act(() => screen.getByRole("treeitem").focus());
    act(() => screen.getByRole("button", { name: "Menu" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(screen.getByRole("button", { name: "Open search" })).toHaveFocus());
    expect(
      screen.queryByRole("button", { name: "Menu" }),
      "the act stayed drawn once the row lost the focus to the sheet"
    ).toBeNull();
    await user.click(screen.getByRole("button", { name: "Open search" }));
    expect(
      screen.queryByRole("dialog", { name: "Sheet" }),
      "Open search left the sheet open"
    ).toBeNull();
    await waitFor(() => expect(screen.getByRole("button", { name: "Search" })).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog"), "Escape left the palette open").toBeNull();
    expect(
      screen.getByRole("treeitem"),
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});
