import { expect, test } from "bun:test";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { FollowRecordProvider } from "./chip-return";
import { useWayBack } from "./document-address";
import { presetPath } from "./issue-address";

/**
 * The one rule that names the address a document goes back to through Documents' list
 * (`useWayBack`, part N's R1, R2): on a document, the address a link outside every row was
 * pressed at, else the address the location hands over (its `outline`), else Documents' list,
 * as a cold load goes back there; on a view or the outline, the location's own address, which
 * each in-page navigation that opens a document from there hands over.
 */

/** The notes' own address, which every way below opens. */
const NOTES = "/issues/CORE-1/artifacts/notes-md";

/** A view's address with words and a node, where the links below are pressed. */
const PRESSED_AT = "/issues/CORE-1/spec?q=plan#b-r1";

/** The address a link below hands over as the document's `outline`. */
const HANDED_OVER = presetPath("CORE-1", "plan");

/** What the rule reads at the location the router holds, as the page last drew it. */
let wayBack = "";

function WayBack(): null {
  wayBack = useWayBack("CORE-1");
  return null;
}

/** The page at the address the router holds, under the page's record of a follow: a row that
 *  cites the notes as a chip, and a link outside every row to the notes that hands over an
 *  `outline` of its own. */
function Page(): ReactNode {
  const { hash, pathname, search } = useLocation();
  return createElement(
    FollowRecordProvider,
    { issueKey: "CORE-1" },
    createElement(WayBack),
    createElement("output", { "data-testid": "where" }, `${pathname}${search}${hash}`),
    createElement(
      "div",
      { "data-node-id": "head-b", "data-node-row": "", "data-row-key": "head-b" },
      createElement(Link, { to: NOTES }, "the notes' chip")
    ),
    createElement(Link, { state: { outline: HANDED_OVER }, to: NOTES }, "the notes, handed over")
  );
}

/** The page at `address`, with `state` in its location where one is given. */
function drawPage(address: string, state?: unknown) {
  const [rest = "", hash = ""] = address.split("#");
  const [pathname = "", search = ""] = rest.split("?");
  return render(
    createElement(
      MemoryRouter,
      {
        initialEntries: [
          {
            hash: hash === "" ? "" : `#${hash}`,
            pathname,
            search: search === "" ? "" : `?${search}`,
            state,
          },
        ],
      },
      createElement(Page)
    )
  );
}

/** The address the router is at, as the page draws it. */
function where(): string {
  return screen.getByTestId("where").textContent ?? "";
}

test("the way back is the follow record's address, else the location's outline, else Documents' list on a document, and the location's own address on a view", async () => {
  const user = userEvent.setup();
  // A view and the outline go back to themselves, words, node and all.
  for (const address of [PRESSED_AT, presetPath("CORE-1", "conversation")]) {
    const view = drawPage(address);
    try {
      expect(wayBack, address).toBe(address);
    } finally {
      view.unmount();
    }
  }
  // A cold load of the document's address goes back to Documents' list.
  const cold = drawPage(NOTES);
  try {
    expect(wayBack, "a cold load").toBe(presetPath("CORE-1", "documents"));
  } finally {
    cold.unmount();
  }
  // A document whose location hands over an address goes back there.
  const handed = drawPage(NOTES, { outline: HANDED_OVER });
  try {
    expect(wayBack, "a location that hands over an outline").toBe(HANDED_OVER);
  } finally {
    handed.unmount();
  }
  // A link outside every row records the address it was pressed at, which comes before what the
  // location hands over.
  const linked = drawPage(PRESSED_AT);
  try {
    await user.click(screen.getByRole("link", { name: "the notes, handed over" }));
    await waitFor(() => expect(where()).toBe(NOTES));
    expect(wayBack, "a link outside every row").toBe(PRESSED_AT);
  } finally {
    linked.unmount();
  }
  // A chip's record names a row, which is no address of Documents' list's: the document a chip
  // opened, which hands over nothing, goes back through the list as a cold load does.
  const chip = drawPage(PRESSED_AT);
  try {
    await user.click(screen.getByRole("link", { name: "the notes' chip" }));
    await waitFor(() => expect(where()).toBe(NOTES));
    expect(wayBack, "a chip's follow").toBe(presetPath("CORE-1", "documents"));
  } finally {
    chip.unmount();
  }
});
