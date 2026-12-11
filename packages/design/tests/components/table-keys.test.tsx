import { expect, mock, test } from "bun:test";
import { useRowKeymap } from "@legion/design/components/table-keys";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { useKeymapScope } from "@legion/design/shell/keymap";
import { DEPLOY_NAMES } from "@legion/design/testing/deploy-table";
import { getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";

function WindowedRows({
  drawn,
  ids,
  scrollToIndex,
}: {
  drawn: readonly string[];
  ids: string[];
  scrollToIndex: (index: number) => void;
}) {
  useKeymapScope(DEPLOY_NAMES.keymap.scope);
  const scrollRef = useRef<HTMLDivElement>(null);
  const table = useReactTable({
    columns: [{ accessorKey: "id" }],
    data: ids.map((id) => ({ id })),
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => row.id,
  });
  const model = table.getRowModel();
  useRowKeymap({
    displayRows: model.rows.map((row) => ({ row })),
    keymap: DEPLOY_NAMES.keymap,
    landNearest: (element) => element.focus(),
    linkAttribute: DEPLOY_NAMES.linkAttribute,
    rowAttribute: DEPLOY_NAMES.rowAttribute,
    rowsById: model.rowsById,
    scrollRef,
    scrollToIndex,
  });
  return (
    <>
      <input aria-label="Search" />
      <div data-testid="outside">Outside</div>
      <div ref={scrollRef}>
        {drawn.map((id) => (
          <div data-deploy-row={id} key={id} tabIndex={-1}>
            {id}
          </div>
        ))}
      </div>
    </>
  );
}

function windowedRows() {
  const scrollToIndex = mock((_index: number) => undefined);
  const draw = (ids: string[], drawn: string[]) => (
    <KeymapProvider>
      <WindowedRows drawn={drawn} ids={ids} scrollToIndex={scrollToIndex} />
    </KeymapProvider>
  );
  const view = render(draw(["A", "Y", "Z"], ["A"]));
  act(() => screen.getByText("A").focus());
  return {
    ...view,
    draw: (ids: string[], drawn: string[]) => view.rerender(draw(ids, drawn)),
    scrollToIndex,
  };
}

test("a pending next row removed before its draw never takes focus when a live update puts it back", async () => {
  const view = windowedRows();
  try {
    await userEvent.setup().keyboard("j");
    expect(view.scrollToIndex.mock.calls).toEqual([[1]]);
    expect(screen.queryByText("Y")).toBeNull();
    view.draw(["Z"], ["Z"]);
    expect(document.activeElement === document.body).toBe(true);
    view.draw(["Y", "Z"], ["Y", "Z"]);
    expect(document.activeElement === document.body).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a pending next row leaves focus in the search box the reader moved to before its draw", async () => {
  const view = windowedRows();
  const user = userEvent.setup();
  try {
    await user.keyboard("j");
    expect(view.scrollToIndex.mock.calls).toEqual([[1]]);
    await user.click(screen.getByRole("textbox", { name: "Search" }));
    view.draw(["A", "Y", "Z"], ["A", "Y"]);
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Search");
  } finally {
    view.unmount();
  }
});

test("a pointer press elsewhere ends a pending next row even when the press moves no focus", async () => {
  const view = windowedRows();
  try {
    await userEvent.setup().keyboard("j");
    expect(view.scrollToIndex.mock.calls).toEqual([[1]]);
    act(() =>
      screen
        .getByTestId("outside")
        .dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))
    );
    view.draw(["A", "Y", "Z"], ["A", "Y"]);
    expect(document.activeElement?.getAttribute("data-deploy-row")).toBe("A");
  } finally {
    view.unmount();
  }
});

test("a pending next row still takes focus once drawn while the reader stays", async () => {
  const view = windowedRows();
  try {
    await userEvent.setup().keyboard("j");
    expect(view.scrollToIndex.mock.calls).toEqual([[1]]);
    view.draw(["A", "Y", "Z"], ["A", "Y"]);
    expect(document.activeElement?.getAttribute("data-deploy-row")).toBe("Y");
  } finally {
    view.unmount();
  }
});
