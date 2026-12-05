import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate, useNavigationType } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { useFollowing } from "./slots/following";
import { ProvidersSlot } from "./slots/providers";
import { SLOT_FILLED, StageSlot, type ViewSlotProps, type ViewSlots } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";
import { useOfferFilter, useStateOn, type ViewFilter } from "./view-row-tools";

/**
 * The view row's one Filter control and its menu (design part 5), which holds part N's filter by
 * words (its R4, decision 375): one case per rule of the words box as the menu holds it, of the
 * states a view hands the menu, and of the location's state each writes. Each case draws the
 * page's own view row over the page's own stage, whose views are stand-ins that say which view
 * they are and the words and the state they draw with, at the address the router holds.
 */

/** The issue's spec and a document of no role. */
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [artifact("artifact-spec", "spec", true), artifact("artifact-notes", "notes-md")],
};

/** How many views the stage has drawn anew, so a view drawn again reads as a new one. */
let viewsDrawn = 0;

/** A view as the stage draws it in place of the outline: which view it is, the words and the
 *  state it draws with, and which drawing of a view it is. */
function StandInView({ route }: ViewSlotProps): ReactNode {
  const { search } = useLocation();
  const [drawing] = useState(() => {
    viewsDrawn += 1;
    return viewsDrawn;
  });
  return (
    <div
      data-drawing={drawing}
      data-stand-in-view={route.kind}
      data-state={useStateOn() ?? ""}
      data-words={new URLSearchParams(search).get("q") ?? ""}
    />
  );
}

/** The states the Verification stand-in hands the Filter control: All with its count, the issue's
 *  checks as Verification's header counts them, and two groups, as Verification's are, one state
 *  of which holds no row. */
const STATES: ViewFilter = {
  all: 50,
  groups: [
    {
      heading: "Checks",
      states: [
        { count: 12, token: "failed", word: "Failed" },
        { count: 0, token: "unreadable", word: "Could not read" },
      ],
      total: 50,
      unit: { many: "checks", one: "check" },
    },
    {
      heading: "Statements",
      states: [{ count: 3, token: "met", word: "Met" }],
      total: 44,
      unit: { many: "statements", one: "statement" },
    },
  ],
};

/** A view that hands the Filter control its states, as Verification's body does. */
function StatesView(props: ViewSlotProps): ReactNode {
  useOfferFilter(STATES);
  return <StandInView {...props} />;
}

/** Every view is a stand-in, Dashboard among them; Conversation is the outline itself;
 *  Verification hands the Filter control states. */
const STAND_INS: ViewSlots = {
  conversation: undefined,
  dashboard: StandInView,
  decisions: StandInView,
  plan: StandInView,
  spec: StandInView,
  threads: StandInView,
  verification: StatesView,
};

/** Where the router is: the address with its words, how it got there, the location's state, and
 *  the following the stage and the views read; Back; and a link to other words. */
function Where(): ReactNode {
  const { pathname, search, state } = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output
        data-following={useFollowing()}
        data-move={useNavigationType()}
        data-state={JSON.stringify(state)}
        data-testid="where"
      >
        {`${pathname}${search}`}
      </output>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
      <Link to="/issues/CORE-1/spec?q=other">Other words</Link>
    </>
  );
}

/** The view row over the stage at the address the router holds, under the page's own
 *  providers, as the page's root draws them. */
function Page(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot filled={SLOT_FILLED} issue={ISSUE} route={route} views={STAND_INS} />
      <Where />
    </ProvidersSlot>
  );
}

let restoreViewport: () => void = () => {};
let restoreReads: { mockRestore(): void }[] = [];

beforeEach(() => {
  restoreReads = stubReads();
});

afterEach(() => {
  restoreViewport();
  restoreViewport = () => {};
  for (const read of restoreReads) read.mockRestore();
});

/** The window as happy-dom draws it, whose width it answers every media query from. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** Sets the window's own width until the restore it returns runs: for a case that draws the
 *  outline, whose media queries include a `not all and` that `stubViewport` does not read. */
function windowAt(width: number): () => void {
  const before = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width });
  return () => testWindow.happyDOM.setViewport({ width: before });
}

/** The page at `address`, at `width` px: 1440, where the row is the row of controls with its
 *  small controls at its end, unless given. A case whose page draws the outline says so
 *  (`outline`). */
function drawPage(
  address: string,
  { outline = false, width = DESKTOP_WIDTH }: { outline?: boolean; width?: number } = {}
): RenderResult {
  // A case that draws the page twice stubs the width once at a time.
  restoreViewport();
  restoreViewport = outline ? windowAt(width) : stubViewport(width);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const [pathname, search = ""] = address.split("?");
  return render(
    <MemoryRouter initialEntries={[{ pathname, search: search === "" ? "" : `?${search}` }]}>
      <AppProviders client={client}>
        <Page />
      </AppProviders>
    </MemoryRouter>
  );
}

/** Where the router is, as `Where` draws it. */
function where(): HTMLElement {
  return screen.getByTestId("where");
}

/** The following the page is at. */
function following(): string {
  return where().dataset.following ?? "";
}

/** The view row, as the page draws it. */
function viewRow(view: RenderResult): HTMLElement {
  const row = view.container.querySelector<HTMLElement>("[data-filter-row]");
  if (row === null) throw new Error("the page draws no view row");
  return row;
}

/** The view row's Filter control, by the name it carries: "Filter", or "Filter · <state>". */
function filterControl(view: RenderResult, name = "Filter"): HTMLElement {
  return within(viewRow(view)).getByRole("button", { name });
}

/** The Filter control's menu, open. */
function menu(): HTMLElement {
  return screen.getByRole("dialog", { name: "Filter" });
}

/** The menu's words box. */
function box(): HTMLElement {
  return within(menu()).getByRole("searchbox", { name: "Filter" });
}

/** Opens the menu from the Filter control, as a press does, once the row has drawn it: the row
 *  draws no control until the page's reads have answered (`slots/view-row.tsx`). */
async function openMenu(user: UserEvent, view: RenderResult, name = "Filter"): Promise<void> {
  await user.click(await within(viewRow(view)).findByRole("button", { name }));
  await waitFor(() => expect(box()).toHaveFocus());
}

/** Opens the menu and types `words` into its box. */
async function typeWords(user: UserEvent, view: RenderResult, words: string): Promise<void> {
  await openMenu(user, view);
  await user.type(box(), words);
  await waitFor(() => expect(where()).toHaveTextContent(`?q=${words}`));
}

test("a press on Filter opens its menu with the caret in the words box and writes no address", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(screen.queryByRole("searchbox", { name: "Filter" })).toBeNull();
    await openMenu(user, view);
    // A view that hands no states has the words box alone in the menu.
    expect(within(menu()).queryAllByRole("radio")).toEqual([]);
    expect(where()).toHaveTextContent("/issues/CORE-1/spec");
    expect(where()).toHaveAttribute("data-move", "POP");
  } finally {
    view.unmount();
  }
});

test("t f opens the Filter menu with the caret in its words box, at 760 px and below too, and writes no address", async () => {
  const user = userEvent.setup();
  for (const width of [DESKTOP_WIDTH, 1000, PHONE_WIDTH]) {
    const view = drawPage("/issues/CORE-1/spec", { width });
    try {
      // The row draws its one Filter control at every width.
      await waitFor(() => expect(filterControl(view)).toBeVisible());
      await user.keyboard("tf");
      await waitFor(() => expect(box(), `${width} px`).toHaveFocus());
      expect(where()).toHaveTextContent("/issues/CORE-1/spec");
      expect(where()).toHaveAttribute("data-move", "POP");
    } finally {
      view.unmount();
    }
  }
});

test("typing a writes ?q=a by a replace marked as the box's own, in one following", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    const before = following();
    await openMenu(user, view);
    await user.type(box(), "a");
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-1/spec?q=a"));
    expect(where()).toHaveAttribute("data-move", "REPLACE");
    expect(JSON.parse(where().dataset.state ?? "null")).toMatchObject({ words: before });
    expect(following()).toBe(before);
  } finally {
    view.unmount();
  }
});

test("typing more replaces each time in the following the box began in, and the view stays drawn", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    const before = following();
    const specView = () => view.container.querySelector<HTMLElement>('[data-stand-in-view="spec"]');
    await waitFor(() => expect(specView()).not.toBeNull());
    const drawing = specView()?.dataset.drawing;
    await typeWords(user, view, "a");
    for (const words of ["ab", "abc", "abcd"]) {
      await user.type(box(), words.slice(-1));
      await waitFor(() => expect(where()).toHaveTextContent(`/issues/CORE-1/spec?q=${words}`));
      expect(where()).toHaveAttribute("data-move", "REPLACE");
      expect(following(), `typing ${words} began a new following`).toBe(before);
      expect(specView()?.dataset.drawing, `typing ${words} drew the view anew`).toBe(drawing);
      expect(specView()).toHaveAttribute("data-words", words);
    }
  } finally {
    view.unmount();
  }
});

test("deleting every word removes ?q= by a replace, and the box keeps the caret", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    const before = following();
    await typeWords(user, view, "ab");
    await user.clear(box());
    await waitFor(() => expect(where().textContent).toBe("/issues/CORE-1/spec"));
    expect(where()).toHaveAttribute("data-move", "REPLACE");
    expect(following()).toBe(before);
    expect(box()).toHaveFocus();
    expect(box()).toHaveValue("");
  } finally {
    view.unmount();
  }
  // A box the address filled with its words, which the reader then empties, as well.
  const linked = drawPage("/issues/CORE-1/spec?q=ab");
  try {
    const before = following();
    await openMenu(user, linked);
    expect(box()).toHaveValue("ab");
    await user.clear(box());
    await waitFor(() => expect(where().textContent).toBe("/issues/CORE-1/spec"));
    expect(following()).toBe(before);
    expect(box()).toHaveFocus();
  } finally {
    linked.unmount();
  }
});

test("Escape closes the menu with the focus on the Filter control, and the words stay for its next opening", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    await typeWords(user, view, "ab");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull());
    expect(filterControl(view)).toHaveFocus();
    expect(where()).toHaveTextContent("/issues/CORE-1/spec?q=ab");
    await openMenu(user, view);
    expect(box()).toHaveValue("ab");
  } finally {
    view.unmount();
  }
});

test("a link or Back to an address whose ?q= differs starts a new following and the box shows that address's words", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    await typeWords(user, view, "ab");
    const typed = following();
    await user.click(screen.getByRole("link", { name: "Other words" }));
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-1/spec?q=other"));
    const linked = following();
    expect(linked).not.toBe(typed);
    expect(view.container.querySelector('[data-stand-in-view="spec"]')).toHaveAttribute(
      "data-words",
      "other"
    );
    await openMenu(user, view);
    expect(box()).toHaveValue("other");

    await user.click(screen.getByRole("button", { name: "Back" }));
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-1/spec?q=ab"));
    expect(following()).not.toBe(linked);
    await openMenu(user, view);
    expect(box()).toHaveValue("ab");
  } finally {
    view.unmount();
  }
});

test("with words, a press on a view draws the view with the words and the box keeps them", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/spec");
  try {
    await typeWords(user, view, "ab");
    await user.click(screen.getByRole("button", { name: "Plan" }));
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-1/plan?q=ab"));
    await waitFor(() =>
      expect(view.container.querySelector('[data-stand-in-view="plan"]')).toHaveAttribute(
        "data-words",
        "ab"
      )
    );
    await openMenu(user, view);
    expect(box()).toHaveValue("ab");
    // And on to another view, the words still with the reader.
    await user.click(screen.getByRole("button", { name: "Verification" }));
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-1/verification?q=ab"));
    expect(view.container.querySelector('[data-stand-in-view="verification"]')).toHaveAttribute(
      "data-words",
      "ab"
    );
  } finally {
    view.unmount();
  }
});

test("Dashboard or Threads drawn, t f turns Conversation on and opens the Filter menu with the caret in its box, the words kept", async () => {
  const user = userEvent.setup();
  // Dashboard and Threads draw the stand-in view the stage draws there (`drawn`), and no Filter
  // control: the chord lands on Conversation, at its own address (`/conversation`, Dashboard's
  // spec), whose stage is the outline, at every width.
  for (const [address, width, words, drawn] of [
    ["/issues/CORE-1/dashboard?q=ab", DESKTOP_WIDTH, "ab", "dashboard"],
    ["/issues/CORE-1/threads?q=ab", DESKTOP_WIDTH, "ab", "threads"],
    ["/issues/CORE-1/dashboard", PHONE_WIDTH, "", "dashboard"],
    ["/issues/CORE-1/threads", PHONE_WIDTH, "", "threads"],
  ] as const) {
    const view = drawPage(address, { outline: true, width });
    try {
      await waitFor(() =>
        expect(
          view.container.querySelector(`[data-stand-in-view="${drawn}"]`),
          address
        ).not.toBeNull()
      );
      expect(within(viewRow(view)).queryByRole("button", { name: "Filter" }), address).toBeNull();
      await user.keyboard("tf");
      await waitFor(() =>
        expect(where().textContent).toBe(
          `/issues/CORE-1/conversation${words === "" ? "" : `?q=${words}`}`
        )
      );
      await waitFor(() => expect(box(), address).toHaveFocus());
      expect(box()).toHaveValue(words);
    } finally {
      view.unmount();
    }
  }
});

test("a view on, below 1024 px, Filter stands at the row's end and the Outline sheet holds no words box", async () => {
  const user = userEvent.setup();
  for (const width of [1000, PHONE_WIDTH]) {
    const view = drawPage("/issues/CORE-1/spec", { width });
    try {
      const outline = await within(viewRow(view)).findByRole("button", { name: "Outline" });
      expect(filterControl(view), `${width} px`).toBeVisible();
      await user.click(outline);
      const sheet = await screen.findByRole("dialog", { name: "Contents" });
      expect(within(sheet).queryByRole("searchbox", { name: "Filter" })).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("the menu draws the states a view hands it, each with its count, and All with the view's total; a press on one writes ?state= in the following and names it on the control", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/verification");
  try {
    const before = following();
    await openMenu(user, view);
    for (const name of ["All 50", "Failed 12", "Could not read 0", "Met 3"]) {
      expect(within(menu()).getByRole("radio", { name }), name).toBeVisible();
    }
    expect(within(menu()).getAllByRole("radio")).toHaveLength(4);
    expect(within(menu()).getByRole("radio", { name: "All 50" })).toBeChecked();
    await user.click(within(menu()).getByRole("radio", { name: "Failed 12" }));
    await waitFor(() =>
      expect(where().textContent).toBe("/issues/CORE-1/verification?state=failed")
    );
    expect(where()).toHaveAttribute("data-move", "REPLACE");
    expect(following()).toBe(before);
    expect(view.container.querySelector('[data-stand-in-view="verification"]')).toHaveAttribute(
      "data-state",
      "failed"
    );
    expect(filterControl(view, "Filter · Failed")).toBeVisible();
    expect(within(menu()).getByRole("radio", { name: "Failed 12" })).toBeChecked();
    expect(within(menu()).getByRole("radio", { name: "All 50" })).not.toBeChecked();
    // The words stand beside the state in the address, and All takes the state out alone.
    await user.type(box(), "ab");
    await waitFor(() =>
      expect(where().textContent).toBe("/issues/CORE-1/verification?state=failed&q=ab")
    );
    await user.click(within(menu()).getByRole("radio", { name: "All 50" }));
    await waitFor(() => expect(where().textContent).toBe("/issues/CORE-1/verification?q=ab"));
    expect(filterControl(view)).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("a state the address names is on at a load, and a press on another view leaves it behind with the words kept", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/verification?state=unreadable&q=ab");
  try {
    await waitFor(() => expect(filterControl(view, "Filter · Could not read")).toBeVisible());
    await openMenu(user, view, "Filter · Could not read");
    expect(within(menu()).getByRole("radio", { name: "Could not read 0" })).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Spec" }));
    await waitFor(() => expect(where().textContent).toBe("/issues/CORE-1/spec?q=ab"));
    // Spec hands no state named so, and its control names none.
    expect(filterControl(view)).toBeVisible();
  } finally {
    view.unmount();
  }
});
