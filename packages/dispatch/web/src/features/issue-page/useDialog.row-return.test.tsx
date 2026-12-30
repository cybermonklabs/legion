import { expect, type Mock, spyOn, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, useState } from "react";

import { KeymapProvider } from "../shell/KeymapProvider";
import { DIALOG_RETURN_ATTRIBUTE, useDialog } from "../shell/useDialog";

function Palette({ onClose }: { onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      <button type="button">Search</button>
    </div>
  );
}

function FieldPalette({ onClose }: { onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      {/* biome-ignore lint/a11y/noAutofocus: a field that takes the focus as it is drawn is the case under test */}
      <input aria-label="Search for" autoFocus />
    </div>
  );
}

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
    <main>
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
    </main>
  );
}

async function closeAfterTheActWent({
  field = false,
  marked,
}: {
  field?: boolean;
  marked: boolean;
}): Promise<{ rowFocus: Mock<HTMLElement["focus"]>; unmount: () => void }> {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Page field={field} marked={marked} />
    </KeymapProvider>
  );
  act(() => screen.getByRole("treeitem").focus());
  act(() => screen.getByRole("button", { name: "Copy reference" }).focus());
  await user.keyboard("{Control>}k{/Control}");
  await waitFor(() =>
    expect(
      field
        ? screen.getByRole("textbox", { name: "Search for" })
        : screen.getByRole("button", { name: "Search" })
    ).toHaveFocus()
  );
  expect(
    screen.queryByRole("button", { hidden: true, name: "Copy reference" }),
    `the act stayed drawn once the row lost the focus to the palette${field ? "'s box" : ""}`
  ).toBeNull();
  const rowFocus = spyOn(screen.getByRole("treeitem", { hidden: true }), "focus");
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog"), "Escape left the palette open").toBeNull();
  return { rowFocus, unmount: () => view.unmount() };
}

test("a dialog closed after its act has gone gives the focus to the act's row", async () => {
  const { rowFocus, unmount } = await closeAfterTheActWent({ marked: true });
  try {
    expect(
      screen.getByRole("treeitem"),
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
    expect(rowFocus.mock.calls, "the palette's close scrolled the page to the row").toEqual([
      [{ preventScroll: true }],
    ]);
  } finally {
    unmount();
  }
});

test("with no marked ancestor or preceding control the focus goes to the region's own stop", async () => {
  const { unmount } = await closeAfterTheActWent({ marked: false });
  try {
    expect(
      screen.getByRole("main"),
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    unmount();
  }
});

test("a dialog whose field focused itself, closed after its act has gone, gives the focus to the act's row", async () => {
  const { rowFocus, unmount } = await closeAfterTheActWent({ field: true, marked: true });
  try {
    expect(
      screen.getByRole("treeitem"),
      `the palette's close left the focus on ${document.activeElement?.tagName}`
    ).toHaveFocus();
    expect(rowFocus.mock.calls, "the palette's close scrolled the page to the row").toEqual([
      [{ preventScroll: true }],
    ]);
  } finally {
    unmount();
  }
});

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
      screen.queryByRole("button", { hidden: true, name: "Menu" }),
      "the act stayed drawn once the row lost the focus to the sheet"
    ).toBeNull();
    await user.click(screen.getByRole("button", { name: "Open search" }));
    expect(
      screen.queryByRole("dialog", { hidden: true, name: "Sheet" }),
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
