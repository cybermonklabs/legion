import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigationType } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS } from "./page-words";
import { expectRecordedNavigation } from "./reader-entry-fixture";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";
import { FocusAsAddressDraws, StandInStage } from "./stand-in-stage-fixture";
import { useIssueKeymap } from "./useIssueKeymap";

/**
 * The view row's chords (`useIssueKeymap.ts`): `t f` opens the Filter menu with the caret in its
 * words box (part N's R4, design part 5), and a chord that turns another view on takes the focus
 * off the view it leaves first (`tree-focus.ts`'s `leaveTheView`).
 * The cases of `t f` and `t s` draw the page's own view row, which binds them, over the page's own
 * stage, at 1440 px, where the row draws its small controls at its end. The cases of the focus
 * draw the chords alone, over a stand-in of the stage (`StandInStage`).
 */

/** The issue's spec and a document of no role, the spec first. */
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [artifact("artifact-notes", "notes-md"), artifact("artifact-spec", "spec", true)],
};

/** Where the router is, and how it got there. */
function Where(): ReactNode {
  const { pathname, search } = useLocation();
  return (
    <output data-move={useNavigationType()} data-testid="where">
      {`${pathname}${search}`}
    </output>
  );
}

/** The view row over the stage at the address the router holds, under the page's own
 *  providers. */
function Row(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot issue={ISSUE} route={route} />
      <Where />
    </ProvidersSlot>
  );
}

let restore: () => void = () => {};

afterEach(() => restore());

/** The window as happy-dom draws it, whose width every media query of the page is answered
 *  from: the outline's own include a `not all and` that no stub reads (`stubViewport`). */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The view row over the stage at `address`, at 1440 px, with the focus on the page's body, and
 *  with the asks' read held out until `asks` answers where it is given. */
function drawRow(address: string, asks?: Promise<never[]>): RenderResult {
  const reads = stubReads();
  if (asks !== undefined) spyOn(api, "listIssueAsks").mockReturnValue(asks as never);
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <Row />
      </AppProviders>
    </MemoryRouter>
  );
}

test("t f opens the Filter menu with the caret in its words box", async () => {
  const user = userEvent.setup();
  for (const address of ["/issues/CORE-1/conversation", "/issues/CORE-1/spec"]) {
    const view = drawRow(address);
    try {
      await screen.findByRole("button", { name: "Filter" });
      await user.keyboard("tf");
      const menu = await screen.findByRole("dialog", { name: "Filter" });
      await waitFor(() =>
        expect(within(menu).getByRole("searchbox", { name: "Filter" }), address).toHaveFocus()
      );
      // The words narrow the view the reader is on: the chord opens no address of its own.
      expect(screen.getByTestId("where").textContent, address).toBe(address);
      expect(screen.getByTestId("where"), address).toHaveAttribute("data-move", "POP");
      await user.keyboard("ab");
      await waitFor(() =>
        expect(screen.getByTestId("where").textContent, address).toBe(`${address}?q=ab`)
      );
    } finally {
      view.unmount();
      restore();
      restore = () => {};
    }
  }
});

// The view row draws no control until the page's reads have answered (design part 5), so `t f`
// pressed before then finds no Filter control: it opens the menu in the frame in which the row
// draws it, with the caret in its words box, however long the read takes.
test("t f pressed while the row draws no control opens the Filter menu once the row draws it", async () => {
  const user = userEvent.setup();
  const asks = Promise.withResolvers<never[]>();
  const view = drawRow("/issues/CORE-1/spec", asks.promise);
  try {
    expect(
      screen.queryByRole("button", { name: "Filter" }),
      "the row drew a control with a read out"
    ).toBeNull();
    await user.keyboard("tf");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    await act(async () => asks.resolve([]));
    const menu = await screen.findByRole("dialog", { name: "Filter" });
    await waitFor(() =>
      expect(within(menu).getByRole("searchbox", { name: "Filter" })).toHaveFocus()
    );
    expect(screen.getByTestId("where").textContent).toBe("/issues/CORE-1/spec");
  } finally {
    asks.resolve([]);
    view.unmount();
    restore();
    restore = () => {};
  }
});

/** More frames than any count a chord could wait for the view it opens: the frames the page
 *  draws while a read keeps the view's first frame back. */
const FRAMES_WAITED = 40;

/** The tree the Spec view draws, which the chord `t s` puts the focus in. */
function specTree(view: RenderResult): HTMLElement | null {
  return view.container.querySelector<HTMLElement>(
    `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
  );
}

/** Lets the page draw `FRAMES_WAITED` frames. */
async function drawFrames(): Promise<void> {
  for (let frame = 0; frame < FRAMES_WAITED; frame += 1) await act(() => nextFrame());
}

// A view draws nothing before the page's first frame, which waits for every read of the tree
// (`slots/first-frame.ts`), and no count of frames says how long a read takes. The chord that
// opens a view waits for what it opens by what the page tells, so a view drawn long after the
// chord is still the focus's place.
test("t s pressed while a read keeps the page's first frame back puts the focus in the Spec view's tree once the view draws it, however many frames later", async () => {
  const user = userEvent.setup();
  const asks = Promise.withResolvers<never[]>();
  const view = drawRow("/issues/CORE-1/conversation", asks.promise);
  try {
    await user.keyboard("ts");
    await waitFor(() =>
      expect(screen.getByTestId("where").textContent).toBe("/issues/CORE-1/spec")
    );
    await drawFrames();
    expect(specTree(view), "the Spec view drew its tree with a read out").toBeNull();
    await act(async () => asks.resolve([]));
    await waitFor(() =>
      expect(
        specTree(view)?.contains(document.activeElement),
        "the chord left the focus off the Spec view's tree, drawn after the frames it could wait"
      ).toBe(true)
    );
  } finally {
    asks.resolve([]);
    view.unmount();
    restore();
    restore = () => {};
  }
});

// The chord's wait ends with the reader's next act: a turn of the wheel while the view is not
// drawn is the later intent, and the focus stays where the reader left it.
test("a turn of the wheel after t s, before the Spec view draws its tree, keeps the focus out of it", async () => {
  const user = userEvent.setup();
  const asks = Promise.withResolvers<never[]>();
  const view = drawRow("/issues/CORE-1/conversation", asks.promise);
  try {
    await user.keyboard("ts");
    await waitFor(() =>
      expect(screen.getByTestId("where").textContent).toBe("/issues/CORE-1/spec")
    );
    await act(() => nextFrame());
    await act(async () => window.dispatchEvent(new Event("wheel")));
    await act(async () => asks.resolve([]));
    await waitFor(() => expect(specTree(view), "the Spec view drew no tree").not.toBeNull());
    await drawFrames();
    expect(
      specTree(view)?.contains(document.activeElement),
      "the chord took the focus into the tree after the reader's wheel"
    ).toBe(false);
  } finally {
    asks.resolve([]);
    view.unmount();
    restore();
    restore = () => {};
  }
});

/** The view row's chords on the issue CORE-1, bound alone. */
function Chords(): ReactNode {
  useIssueKeymap("CORE-1");
  return null;
}

/** The chords at `address`, over a stand-in of the stage that draws the outline at each address
 *  of `outlineAt` (`StandInStage`), between the page's header and its Contents pane, each with a
 *  control of its own. */
function drawChords(
  address: string,
  outlineAt: readonly string[],
  seen: Map<string, Element | null>
): RenderResult {
  return render(
    <MemoryRouter initialEntries={[address]}>
      <KeymapProvider>
        <header>
          <button type="button">Approve</button>
        </header>
        <Chords />
        <aside>
          <button type="button">an entry of Contents</button>
        </aside>
        <StandInStage outlineAt={outlineAt} />
        <FocusAsAddressDraws seen={seen} />
        <Where />
      </KeymapProvider>
    </MemoryRouter>
  );
}

// A chord moves no focus, so where it stood on a row of what the stage draws, the commit that
// draws the view the chord turns on took a focused element out, React ran no blur of the view it
// left, and Details kept that row's facts, where a press of the view's control clears them
// (dispatch://INFRA-6968/comment/332a2c70-472a-45ac-a1b9-b8eb663cf730). The chord takes the focus
// off that row, onto the page's body, before it moves: from a view to another (`t t`), from the
// outline to a view (`t d`), and from Threads to Conversation by the filter's chord (`t f`).
test.each([
  { chord: "t t", from: presetPath("CORE-1", "decisions"), outlineAt: [], to: "threads" },
  {
    chord: "t d",
    from: presetPath("CORE-1", "conversation"),
    outlineAt: [presetPath("CORE-1", "conversation")],
    to: "decisions",
  },
  { chord: "t f", from: presetPath("CORE-1", "threads"), outlineAt: [], to: "conversation" },
] as const)(
  "$chord from a row of what the stage draws at $from takes the focus off it, onto the page's body, before it moves",
  async ({ chord, from, outlineAt, to }) => {
    const user = userEvent.setup();
    const seen = new Map<string, Element | null>();
    const view = drawChords(from, outlineAt, seen);
    try {
      const row = within(view.container).getByRole("button", { name: /^a row of the / });
      act(() => row.focus());
      await user.keyboard(chord.replace(" ", ""));
      const address = presetPath("CORE-1", to);
      expect(screen.getByTestId("where").textContent).toBe(address);
      expect(seen.get(address), "the focus was off the page's body as the chord moved").toBe(
        document.body
      );
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
    }
  }
);

// A chord leaves a focus outside what the stage draws where it is: in the page's header, and in
// the Contents pane.
test.each([
  ["the header", "Approve"],
  ["the Contents pane", "an entry of Contents"],
])("t t with the focus in %s leaves it there", async (_where, name) => {
  const user = userEvent.setup();
  const seen = new Map<string, Element | null>();
  const view = drawChords(presetPath("CORE-1", "decisions"), [], seen);
  try {
    const held = screen.getByRole("button", { name });
    act(() => held.focus());
    await user.keyboard("tt");
    const address = presetPath("CORE-1", "threads");
    expect(screen.getByTestId("where").textContent).toBe(address);
    expect(seen.get(address), "the focus left its place as the chord moved").toBe(held);
    expect(document.activeElement).toBe(held);
  } finally {
    view.unmount();
  }
});

// A chord that keeps what the stage draws takes no row out, and leaves the focus on its row:
// `t s` at the Spec view's address naming a node beside it, which the stage draws the outline
// for, turns Spec off, and the outline stays.
test("t s that keeps the outline the stage draws leaves the focus on the outline's row", async () => {
  const user = userEvent.setup();
  const seen = new Map<string, Element | null>();
  const spec = presetPath("CORE-1", "spec");
  const conversation = presetPath("CORE-1", "conversation");
  const view = drawChords(`${spec}#b-r1`, [spec, conversation], seen);
  try {
    const row = screen.getByRole("button", { name: "a row of the outline" });
    act(() => row.focus());
    await user.keyboard("ts");
    expect(screen.getByTestId("where").textContent).toBe(conversation);
    expect(seen.get(conversation), "the focus left the outline's row as the chord moved").toBe(row);
    expect(document.activeElement).toBe(row);
  } finally {
    view.unmount();
  }
});

test.each([
  ["tp", "decisions"],
  ["ts", "conversation"],
  ["tf", "threads"],
] as const)("%s records the outgoing reader row and top before navigating", async (keys, from) => {
  const user = userEvent.setup();
  await expectRecordedNavigation(<Chords />, async () => user.keyboard(keys), from);
});
