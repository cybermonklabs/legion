import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { openList, pick, pickNamed } from "../../__tests__/list-picks";
import type { Artifact, IssueDetails, Version } from "../../api/types";
import { parseIssuePath } from "../refs/page-routes";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { shortDay } from "./node-time";
import type { SlotProps } from "./slot-props";
import { ProvidersSlot } from "./slots/providers";
import { stubReads } from "./slots/stage-fixtures";
import { useViewRowTools } from "./view-row-tools";

/** The reads the page's providers make of the issue (its asks, comments and messages), answered
 *  with none. */
let restoreReads: { mockRestore(): void }[] = [];

beforeEach(() => {
  restoreReads = stubReads();
});

afterEach(() => {
  for (const read of restoreReads) read.mockRestore();
});

/**
 * The view row's version control hands each document it opens the address that document goes
 * back to through Documents' list (part N's R1, R2, R4): under a view, the comparison opens the
 * view's document at the pinned version, which goes back to the view's own address; in an
 * opened document, a version picked goes back where the document does, and keeps the address
 * Documents' list was opened from where the list opened it.
 */

/** Version `number` of a document, named `summary` where one is given. */
function version(number: number, summary?: string): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: `2026-11-0${number}T00:00:00Z`,
    named: summary !== undefined,
    number,
    summary: summary ?? null,
  };
}

/** The issue's spec, its plan and a document of no role, each with two versions. */
const SPEC = {
  ...artifact("artifact-spec", "spec", true),
  versions: [version(1), version(2, "Settled the scope")],
} as unknown as Artifact;
const PLAN = {
  ...artifact("artifact-plan", "plan-md"),
  versions: [version(1), version(2, "Split the work")],
};
const NOTES = {
  ...artifact("artifact-notes", "notes-md"),
  versions: [version(1, "First notes"), version(2)],
};
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [SPEC, PLAN, NOTES],
  plan_artifact_id: PLAN.id,
};

/** The notes' own address, the spec's, the Spec view's, the Plan view's and Documents' list's. */
const NOTES_ADDRESS = "/issues/CORE-1/artifacts/notes-md";
const SPEC_ADDRESS = "/issues/CORE-1/artifacts/spec";
const SPEC_VIEW = presetPath("CORE-1", "spec");
const PLAN_VIEW = presetPath("CORE-1", "plan");
const DOCUMENTS = presetPath("CORE-1", "documents");

/** The view row's version control for the slot's props. */
function RowTools(props: SlotProps): ReactNode {
  const tools = useViewRowTools(props);
  return (
    <>
      <output
        data-active={tools.active ?? ""}
        data-filterable={String(tools.onFilterChange !== undefined)}
        data-testid="row-tools"
      />
      {tools.toolbar}
    </>
  );
}

/** The row's version control at the address the router holds, under the page's providers, as
 *  the page's root draws them; where the router is, with the location's state; a link to the
 *  notes in Details, as Details' links to a document are drawn there, outside every row; and
 *  links to the Plan view and to the spec's own address. */
function Page(): ReactNode {
  const { pathname, search, state } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <RowTools issue={ISSUE} route={route} />
      <output data-state={JSON.stringify(state ?? null)} data-testid="where">
        {`${pathname}${search}`}
      </output>
      <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
        <Link to={NOTES_ADDRESS}>The notes, in Details</Link>
      </aside>
      <div data-node-row="" data-row-key="r1">
        <Link data-row-chip="" to={NOTES_ADDRESS}>
          The notes, in a row
        </Link>
      </div>
      <nav>
        <Link to={PLAN_VIEW}>The Plan view</Link>
        <Link to={SPEC_ADDRESS}>The spec, opened</Link>
      </nav>
    </ProvidersSlot>
  );
}

/** The page at `address`, with `state` in its location where one is given. */
function drawPage(address: string, state?: unknown): RenderResult {
  const [pathname = "", search = ""] = address.split("?");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[{ pathname, search: search === "" ? "" : `?${search}`, state }]}>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Where the router is, and the state of its location. */
function where(): HTMLElement {
  return screen.getByTestId("where");
}

function stateHere(): unknown {
  return JSON.parse(where().dataset.state ?? "null");
}

test("the comparison toggle under a view and a version picked in an opened document hand over the way back", async () => {
  const user = userEvent.setup();
  // Under the Spec view at a pinned version, the comparison opens the spec at that version: its
  // way back is the view's own address, the version and all.
  const underView = drawPage(`${SPEC_VIEW}?v=1`);
  try {
    const control = await screen.findByTestId("issue-version-control");
    await user.click(within(control).getByRole("button", { name: "Diff vs current" }));
    await waitFor(() => expect(where().textContent).toBe("/issues/CORE-1/artifacts/spec?v=1"));
    expect(stateHere(), "the comparison under a view").toEqual({ outline: `${SPEC_VIEW}?v=1` });
  } finally {
    underView.unmount();
  }
  // A version picked in a document a link in Details opened over the Spec view goes back where
  // the document does: the Spec view.
  const fromDetails = drawPage(SPEC_VIEW);
  try {
    await user.click(screen.getByRole("link", { name: "The notes, in Details" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES_ADDRESS));
    await screen.findByTestId("issue-version-control");
    await pick(user, "Version", `Version 1 — First notes · ${shortDay(version(1).created_at)}`);
    await waitFor(() => expect(where().textContent).toBe(`${NOTES_ADDRESS}?v=1`));
    expect(stateHere(), "a version of a document a link in Details opened").toEqual({
      outline: SPEC_VIEW,
    });
  } finally {
    fromDetails.unmount();
  }
  // A version picked in a document Documents' list opened, the list opened over the Spec view,
  // goes back to the list, and the list then to the Spec view.
  const fromList = drawPage(NOTES_ADDRESS, { listFrom: SPEC_VIEW, outline: DOCUMENTS });
  try {
    await screen.findByTestId("issue-version-control");
    await pick(user, "Version", `Version 1 — First notes · ${shortDay(version(1).created_at)}`);
    await waitFor(() => expect(where().textContent).toBe(`${NOTES_ADDRESS}?v=1`));
    expect(stateHere(), "a version of a document the list opened").toEqual({
      listFrom: SPEC_VIEW,
      outline: DOCUMENTS,
    });
  } finally {
    fromList.unmount();
  }
});
test("a chip's document keeps the pressed view's active control and filter rule", async () => {
  const user = userEvent.setup();
  for (const [from, active, filterable] of [
    [SPEC_VIEW, "spec", "true"],
    [presetPath("CORE-1", "dashboard"), "dashboard", "false"],
    [presetPath("CORE-1", "threads"), "threads", "false"],
  ] as const) {
    const view = drawPage(from);
    try {
      await user.click(screen.getByRole("link", { name: "The notes, in a row" }));
      await waitFor(() => expect(where().textContent).toBe(NOTES_ADDRESS));
      const tools = screen.getByTestId("row-tools");
      expect(tools.dataset.active, `active control from ${from}`).toBe(active);
      expect(tools.dataset.filterable, `filterable from ${from}`).toBe(filterable);
    } finally {
      view.unmount();
    }
  }
});

// The version control is each document's own: a version list the reader opened on one document
// is not open on the next, from one view to another and from one opened document to another.
test("a move to another document draws that document's version control fresh", async () => {
  const user = userEvent.setup();
  for (const [from, link, to] of [
    [SPEC_VIEW, "The Plan view", PLAN_VIEW],
    [NOTES_ADDRESS, "The spec, opened", SPEC_ADDRESS],
  ] as const) {
    const view = drawPage(from);
    try {
      await screen.findByTestId("issue-version-control");
      await openList(user, "Version");
      // The link's own press moves no focus, so nothing but the move closes the list.
      const follow = screen.getByRole("link", { name: link });
      act(() => follow.click());
      await waitFor(() => expect(where().textContent).toBe(to));
      expect(
        screen.queryByRole("listbox", { name: "Version options" }),
        `the version list after the move from ${from}`
      ).toBeNull();
      expect(
        within(screen.getByTestId("issue-version-control")).getByRole("button", {
          name: pickNamed("Version"),
        }),
        `the version picker after the move from ${from}`
      ).toHaveAttribute("aria-expanded", "false");
    } finally {
      view.unmount();
    }
  }
});
