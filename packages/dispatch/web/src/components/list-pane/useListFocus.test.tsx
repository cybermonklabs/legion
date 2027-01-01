import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { createRef, type ReactNode, type RefObject, useLayoutEffect } from "react";

import type { PaneSelection } from "./pane-selection";
import type { ListRow } from "./selection-place";
import { type PhoneBarFocus, useListFocus } from "./useListFocus";

interface Row extends ListRow {
  readonly kind: "ask";
}

interface FocusRefs {
  readonly bulkBar: RefObject<HTMLElement | null>;
  readonly list: RefObject<HTMLElement | null>;
  readonly listScroller: RefObject<HTMLElement | null>;
  readonly pane: RefObject<HTMLDivElement | null>;
  readonly phoneBarFocus: RefObject<PhoneBarFocus | null>;
  readonly region: RefObject<HTMLElement | null>;
}

type ListFocus = ReturnType<typeof useListFocus<Row>>;

const queryClient = new QueryClient();
const paneSelection = { paneId: undefined } as unknown as PaneSelection<Row>;
const ignorePane = (): void => undefined;

function focusRefs(): FocusRefs {
  return {
    bulkBar: createRef<HTMLElement>(),
    list: createRef<HTMLElement>(),
    listScroller: createRef<HTMLElement>(),
    pane: createRef<HTMLDivElement>(),
    phoneBarFocus: createRef<PhoneBarFocus>(),
    region: createRef<HTMLElement>(),
  };
}

function Column({
  column,
  focusRef,
  refs,
}: {
  column: boolean;
  focusRef: RefObject<ListFocus | null>;
  refs: FocusRefs;
}): ReactNode {
  const focus = useListFocus<Row>({
    bulkBarRef: refs.bulkBar,
    byId: new Map(),
    columns: true,
    composing: false,
    dismissedRowIndex: () => -1,
    dismissedWindow: createRef(),
    done: false,
    idOf: (row) => row.kind,
    keysOnShownRow: true,
    listRef: refs.list,
    listScroller: refs.listScroller,
    mode: "cards",
    ownSend: { tookRow: () => false },
    paneAt: ignorePane,
    paneRef: refs.pane,
    paneScroller: () => null,
    paneSelection,
    phoneBarFocus: refs.phoneBarFocus,
    presented: () => [],
    queryClient,
    readerTook: () => false,
    regionRef: refs.region,
    rows: () => [],
    startOpenTiming: () => undefined,
    tightHead: false,
  });
  const { holdPane } = focus;
  useLayoutEffect(() => {
    focusRef.current = focus;
  });
  return (
    <>
      <button type="button">Outside the column</button>
      {column ? (
        <div data-testid="column" ref={holdPane}>
          <button type="button">Inside the column</button>
        </div>
      ) : null}
    </>
  );
}

function listenerCount(spy: { mock: { calls: unknown[][] } }): number {
  return spy.mock.calls.filter(([type]) => type === "focusin").length;
}

test("the column's wrapper keeps the record across a rerender with the same refs, and its unmount drops it", () => {
  const refs = focusRefs();
  const focusRef = createRef<ListFocus>();
  const { rerender, unmount } = render(<Column column focusRef={focusRef} refs={refs} />);
  try {
    const column = screen.getByTestId("column");
    expect(refs.pane.current).toBe(column as HTMLDivElement);
    const record = focusRef.current?.paneReturn;
    if (record === undefined) throw new Error("the hook was not rendered");
    record.current = "ask-a";

    rerender(<Column column focusRef={focusRef} refs={refs} />);
    expect(refs.pane.current).toBe(column as HTMLDivElement);
    expect(record.current).toBe("ask-a");

    rerender(<Column column={false} focusRef={focusRef} refs={refs} />);
    expect(refs.pane.current).toBeNull();
    expect(record.current).toBeNull();
  } finally {
    unmount();
  }
});

test("the document's focusin listener binds once across rerenders with the same refs, drops the record for a focus outside the column, and binds again for a new selection bar", () => {
  const added = spyOn(document, "addEventListener");
  const removed = spyOn(document, "removeEventListener");
  const refs = focusRefs();
  const focusRef = createRef<ListFocus>();
  const { rerender, unmount } = render(<Column column focusRef={focusRef} refs={refs} />);
  try {
    const boundOnMount = listenerCount(added);
    expect(boundOnMount).toBeGreaterThan(0);
    const unboundOnMount = listenerCount(removed);

    rerender(<Column column focusRef={focusRef} refs={refs} />);
    expect(listenerCount(added)).toBe(boundOnMount);
    expect(listenerCount(removed)).toBe(unboundOnMount);

    const record = focusRef.current?.paneReturn;
    if (record === undefined) throw new Error("the hook was not rendered");
    record.current = "ask-a";
    act(() => screen.getByRole("button", { name: "Inside the column" }).focus());
    expect(record.current).toBe("ask-a");
    act(() => screen.getByRole("button", { name: "Outside the column" }).focus());
    expect(record.current).toBeNull();

    const moved = { ...refs, bulkBar: createRef<HTMLElement>() };
    rerender(<Column column focusRef={focusRef} refs={moved} />);
    expect(listenerCount(removed)).toBe(unboundOnMount + 1);
    expect(listenerCount(added)).toBe(boundOnMount + 1);
  } finally {
    unmount();
    added.mockRestore();
    removed.mockRestore();
  }
});
