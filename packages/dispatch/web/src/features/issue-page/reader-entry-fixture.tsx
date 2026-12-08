import { expect, spyOn } from "bun:test";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import {
  createPath,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { KeymapProvider } from "../shell/KeymapProvider";
import { FocusedNodeProvider } from "./focused-node";
import { presetPath } from "./issue-address";
import type { Preset } from "./page-words";
import { recordedRowOf, useOfferDrawings } from "./readers-row-record";

const DRAWINGS = [{ id: "reader-row" }];

/** The router's live entry, so an outgoing-record assertion reads Back's state, not a spy of
 *  the implementation's navigation calls. */
export interface ReaderEntry {
  address?: string;
  key?: string;
  navigate?: NavigateFunction;
  state?: unknown;
}

export function EntryProbe({ into }: { into: ReaderEntry }): ReactNode {
  const location = useLocation();
  into.address = createPath(location);
  into.key = location.key;
  into.navigate = useNavigate();
  into.state = location.state;
  return null;
}

/** One drawn reader row and the whole view's order; opening a menu retains this row even when
 *  its control takes focus. The blur caused by leaving a view changes its mocked geometry. */
function ReaderRow({ preset }: { preset: Preset }): ReactNode {
  useOfferDrawings(DRAWINGS);
  return (
    <div data-stage-view={preset}>
      <div role="tree">
        <div data-node-id="reader-row" data-node-row="" role="treeitem" tabIndex={0}>
          The reader's row
        </div>
      </div>
    </div>
  );
}

export function drawReaderNavigation(
  children: ReactNode,
  preset: Preset = "decisions",
  { basename }: { basename?: string } = {}
): RenderResult & { held: ReaderEntry; restore(): void } {
  const held: ReaderEntry = {};
  const view = render(
    <MemoryRouter
      basename={basename}
      initialEntries={[
        {
          pathname: `${basename?.replace(/\/$/, "") ?? ""}${presetPath("CORE-1", preset)}`,
          state: { kept: true },
        },
      ]}
    >
      <KeymapProvider>
        <FocusedNodeProvider>
          <EntryProbe into={held} />
          <ReaderRow preset={preset} />
          {children}
        </FocusedNodeProvider>
      </KeymapProvider>
    </MemoryRouter>
  );
  const row = view.getByRole("treeitem");
  const original = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this === row
      ? new DOMRect(0, document.activeElement === document.body ? 250 : 332, 600, 100)
      : original.call(this);
  });
  // A unit test's stand-in for the reader's own hand on the scrollbar before the press it reads.
  window.scrollTo(0, 100);
  act(() => row.focus());
  return {
    ...view,
    held,
    restore(): void {
      view.unmount();
      boxes.mockRestore();
      // A unit test's teardown: puts happy-dom's window back at the top for the next case.
      window.scrollTo(0, 0);
    },
  };
}

/** Exercises a real control's push and reads the row and top Back finds on the outgoing entry.
 *  Its unrelated state survives, and one Back reaches it: the writer added exactly one entry. */
export async function expectRecordedNavigation(
  children: ReactNode,
  press: (view: RenderResult) => Promise<void>,
  preset: Preset = "decisions"
): Promise<void> {
  const view = drawReaderNavigation(children, preset);
  const before = view.held.address;
  try {
    await press(view);
    expect(view.held.address).not.toBe(before);
    await act(async () => {
      await view.held.navigate?.(-1);
    });
    expect(view.held.address).toBe(before);
    expect(view.held.state).toMatchObject({ kept: true });
    expect(recordedRowOf(view.held.state)).toEqual({
      readerPlace: { at: 0, drawings: DRAWINGS, top: 332 },
      readerRow: "reader-row",
      readerTop: false,
    });
  } finally {
    view.restore();
  }
}

/** Supplies the column geometry happy-dom does not lay out. Rows keep their view order and
 *  content inserted above them adds `grown.by` pixels; the page's real scroll moves their tops. */
export function readerColumn(selector: string, grown: { readonly by: number }): () => void {
  const original = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (!this.matches(selector)) return original.call(this);
    const rows = [...document.querySelectorAll(selector)];
    // A unit test's layout: happy-dom draws no rows, so the page's own offset moves their tops.
    return new DOMRect(0, 1000 + rows.indexOf(this) * 100 + grown.by - window.scrollY, 600, 80);
  });
  return () => boxes.mockRestore();
}

/** Restores a saved browser offset as Back is drawn, then waits for the recorded row's focus
 *  and completed landing. Both chart and card tests use this same traversal ordering. */
export async function returnToReader(
  entry: ReaderEntry,
  row: () => HTMLElement,
  offset: number
): Promise<void> {
  await act(async () => {
    await entry.navigate?.(-1);
    // A unit test's stand-in for the browser restoring its saved offset as Back draws the entry.
    window.scrollTo(0, offset);
  });
  await waitFor(() => expect(row()).toHaveFocus());
  await afterFrameAndTasks();
}
