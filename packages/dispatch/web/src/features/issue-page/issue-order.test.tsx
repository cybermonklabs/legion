import { expect, spyOn, test } from "bun:test";
import { MAX_ISSUE_MERGE_AFTER } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { primarySpec } from "../../api/issue-cache";
import { issueQuery, userStateQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type {
  DispatchEvent,
  GraphEdge,
  GraphReferences,
  IssueChild,
  IssueDetails,
} from "../../api/types";
import { stateForIssue } from "../issue/pins";
import { MarginProvider } from "../margin/margin-context";
import { issue as marginIssue } from "../margin/margin-fixture";
import { ReferencedBy } from "../refs/ReferencedBy";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { mergeAfterControlName } from "./details-names";
import { emptyDetailsReads } from "./details-reads-fixture";
import { ChildIssueFacts } from "./IssueChildren";
import type { IssueField } from "./IssueFieldForms";
import { IssueMarginPanel } from "./IssueMargin";
import { patchAnswer } from "./issue-fixtures";
import { type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { PROPERTY_LABELS } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";

/**
 * An issue's merge order on its page: the issues whose merge must
 * complete before its merge enters the merge queue (`merge_after`), which hold no start, apart
 * from the issues it waits on to start (`blocked_by`). Details draws and edits the order in a row
 * of its own on every issue, as it does Blocked by, and Add offers it where the issue holds none.
 * Where the issue's repository runs no merge window that enforces merge
 * order, Dispatch refuses the order (409 MERGE_ORDER_UNAVAILABLE), and the editor says so in
 * place. A child's row of the outline names the order beside what the child waits on, and the
 * issue it names lists the issues that merge after it, in Details and in Referenced by.
 */

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

/** An open Details drawer, whose `setOpen` and `setPage` do nothing. */
const OPEN_DRAWER: MarginDrawer = {
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

/** The reads Details makes of CORE-1: the issue's own, answered with `details`, every other
 *  read as `emptyDetailsReads` answers it, and the issue's PATCH answered as the server does. */
function stubIssueApi(details: IssueDetails = issue) {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const reads = emptyDetailsReads();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(details, input)
  );
  return {
    getIssue,
    patchIssue,
    restore: () => {
      getIssue.mockRestore();
      reads.restore();
      patchIssue.mockRestore();
    },
  };
}

function Details({ details }: { details: IssueDetails }) {
  const state = useQuery(userStateQuery()).data;
  const writes = useIssueHeaderWrites(details, stateForIssue(state, details.key));
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  return (
    <IssueMarginPanel
      documentArtifact={primarySpec(details)}
      editingField={editingField}
      isClosed={details.closed_at !== null}
      issue={details}
      onEditingField={setEditingField}
      state={state}
      writes={writes}
    />
  );
}

function CachedDetails() {
  const details = useQuery(issueQuery("CORE-1")).data;
  return details === undefined ? null : <Details details={details} />;
}

/** Details as the details slot draws it, on the cached issue CORE-1, in `drawer` where one is
 *  given (with none, Details makes none of the reads it makes only while open). */
function renderDetails(drawer?: MarginDrawer) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <MarginSlotProvider drawer={drawer}>
              <NoTooltips>
                <CachedDetails />
              </NoTooltips>
            </MarginSlotProvider>
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

/** One row of Details, by the name in its label column. */
function detailsRow(name: string): HTMLElement {
  const row = screen
    .getByText(name, { exact: true, selector: "[data-page-chrome]" })
    .closest(".grid");
  if (!(row instanceof HTMLElement)) throw new Error(`Details draws no ${name} row`);
  return row;
}

/** The keys of every issue `row` links to, in the order it draws them. */
function linkedKeys(row: HTMLElement): (string | null)[] {
  return within(row)
    .queryAllByRole("link")
    .map((link) => link.textContent);
}

/** The edge by which the issue `key` points at CORE-1 with `kind`, as a references read answers
 *  it. */
function edgeInto(kind: GraphEdge["kind"], key: string): GraphEdge {
  return {
    created_at: "2026-11-30T00:00:00Z",
    direction: "in",
    kind,
    node: graphNode({
      id: key,
      issue_key: key,
      kind: "issue",
      project: "CORE",
      ref: buildDispatchReference({ key, kind: "issue" }),
    }),
    source_seq: 4,
  };
}

/** What references CORE-1 with `edges`. */
function referencesOfCore1(edges: GraphEdge[]): GraphReferences {
  return {
    edges,
    node: graphNode({
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: buildDispatchReference({ key: "CORE-1", kind: "issue" }),
    }),
  };
}

test("Details draws the issues this one merges after in a row of their own, apart from Blocked by", async () => {
  const { restore } = stubIssueApi({
    ...issue,
    blocked_by: ["CORE-3"],
    merge_after: ["CORE-5", "CORE-6"],
  });
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("link", { name: "CORE-5" });
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual(["CORE-5", "CORE-6"]);
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocked_by))).toEqual(["CORE-3"]);
    expect(
      within(detailsRow(PROPERTY_LABELS.merge_after)).getByRole("button", {
        name: mergeAfterControlName("CORE-1", 2),
      })
    ).toHaveTextContent(CONTROL_LABELS.edit);
  } finally {
    unmount();
    restore();
  }
});

test("Add offers Merges after on an issue that merges after none, and its entry opens the row's editor", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    // The row is drawn for every issue, as Blocked by is: None, and the control that adds one.
    expect(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 0) }),
      "Details drew no control that adds a merge order to an issue that holds none"
    ).toHaveTextContent(CONTROL_LABELS.add);
    expect(detailsRow(PROPERTY_LABELS.merge_after)).toHaveTextContent(CONTROL_LABELS.none);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.merge_after }));
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    await waitFor(() =>
      expect(box, "the menu's Merges after left the focus off its box").toHaveFocus()
    );
    expect(box.value).toBe("");
    await user.paste("CORE-5");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { merge_after: ["CORE-5"] },
        keyedAttempt
      )
    );
    await waitFor(() =>
      expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual(["CORE-5"])
    );
  } finally {
    unmount();
    restore();
  }
});

test("the merge-after editor of an issue that holds an order saves merge_after alone, and an empty box clears it", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi({
    ...issue,
    blocked_by: ["CORE-3"],
    merge_after: ["CORE-4"],
  });
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 1) })
    );
    const first = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    expect(first.value).toBe("CORE-4");
    await user.clear(first);
    await user.paste("CORE-5, core-6");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { merge_after: ["CORE-5", "CORE-6"] },
        keyedAttempt
      )
    );
    expect(
      Object.keys(patchIssue.mock.calls.at(-1)?.[1] ?? {}),
      "the merge-after save wrote another field beside merge_after"
    ).toEqual(["merge_after"]);
    // The editor closes on a landing, and the row draws the written list.
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 merges after")).not.toBeInTheDocument()
    );
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual(["CORE-5", "CORE-6"]);
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocked_by))).toEqual(["CORE-3"]);

    await user.click(screen.getByRole("button", { name: mergeAfterControlName("CORE-1", 2) }));
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    expect(box.value).toBe("CORE-5 CORE-6");
    await user.clear(box);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { merge_after: [] }, keyedAttempt)
    );
    expect(Object.keys(patchIssue.mock.calls.at(-1)?.[1] ?? {})).toEqual(["merge_after"]);
    // With the order cleared the issue holds none, and the row says so, with the control that
    // adds one.
    expect(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 0) })
    ).toHaveTextContent(CONTROL_LABELS.add);
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual([]);
    expect(detailsRow(PROPERTY_LABELS.merge_after)).toHaveTextContent(CONTROL_LABELS.none);
  } finally {
    unmount();
    restore();
  }
});

// Dispatch refuses the reopen of a closed issue that holds a merge order where the issue's
// repository's window does not enforce it (409 MERGE_ORDER_UNAVAILABLE), and the refusal tells the
// reader to clear the order, which a closed issue takes (merge_after: [], alone or beside the
// reopen). So the page offers that clear on a closed issue that holds an order: without it a
// person signed in at a browser cannot reopen the issue at all.
test("the merge-after editor of a closed issue that holds an order clears it, merge_after alone", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi({
    ...issue,
    status: "done",
    closed_at: "2026-12-06T08:00:00Z",
    merge_after: ["CORE-4"],
  });
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 1) })
    );
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    await user.clear(box);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { merge_after: [] }, keyedAttempt)
    );
    expect(Object.keys(patchIssue.mock.calls.at(-1)?.[1] ?? {})).toEqual(["merge_after"]);
  } finally {
    unmount();
    restore();
  }
});

/** Dispatch's refusal of a merge order on an issue whose repository runs no merge window that
 *  enforces merge order, with what the reader typed, and the page's sentence for it. */
const UNAVAILABLE = {
  error: new ApiError(409, {
    code: "MERGE_ORDER_UNAVAILABLE",
    error:
      "CORE-1 cannot hold a merge order (merge_after): its repository acme/widgets is not one this Dispatch runs a merge window for (DISPATCH_MERGE_WINDOW_REPOS). Record the wait as blocked_by instead, which holds the issue's start until the other issue is done, and write no more merge_after where no merge window enforces merge order",
  }),
  said: "This issue's repository has no merge window that enforces merge order, so keep the wait in Blocked by.",
  typed: ["CORE-5"],
} as const;

/** Each refusal of a merge-after list Dispatch answers, with what the reader typed, and the
 *  page's sentence for it. */
const REFUSALS: readonly {
  readonly error: ApiError;
  readonly said: string;
  readonly typed: readonly string[];
}[] = [
  {
    error: new ApiError(400, {
      code: "MERGE_AFTER_INPUT",
      error: "merge_after issue CORE-9 not found",
    }),
    said: "There is no issue CORE-9.",
    typed: ["CORE-9"],
  },
  {
    error: new ApiError(400, {
      code: "MERGE_AFTER_INPUT",
      error: "CORE-1 cannot merge after itself",
    }),
    said: "CORE-1 is this issue, and an issue cannot merge after itself.",
    typed: ["CORE-1"],
  },
  {
    error: new ApiError(400, {
      code: "MERGE_AFTER_INPUT",
      error: `merge_after is 1 over the ${MAX_ISSUE_MERGE_AFTER}-item limit`,
    }),
    said: `An issue can merge after at most ${MAX_ISSUE_MERGE_AFTER} issues.`,
    typed: Array.from({ length: MAX_ISSUE_MERGE_AFTER + 1 }, (_, index) => `CORE-${index + 10}`),
  },
  {
    error: new ApiError(409, {
      code: "DEPENDENCY_CYCLE",
      error: "CORE-1 would wait on itself through blocked_by, merge_after and parent links",
    }),
    said: "CORE-1 would then wait on itself, through the issues it waits on or merges after, its parent or its children.",
    typed: ["CORE-7"],
  },
  {
    error: new ApiError(409, {
      code: "DEPENDENCY_CYCLE",
      error: "the dependency graph is deeper than 64 links",
    }),
    said: "These issues wait on one another through more links than Dispatch follows, so it cannot check them for a loop.",
    typed: ["CORE-7"],
  },
  UNAVAILABLE,
];

test("each refusal of a merge-after list is the page's own sentence, and the list stays as it was", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi({
    ...issue,
    blocked_by: ["CORE-3"],
    merge_after: ["CORE-4"],
  });
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 1) })
    );
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    for (const { error, said, typed } of REFUSALS) {
      patchIssue.mockImplementationOnce(() => Promise.reject(error));
      await user.clear(box);
      await user.click(box);
      await user.paste(typed.join(" "));
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
      await waitFor(() =>
        expect(patchIssue).toHaveBeenLastCalledWith(
          "CORE-1",
          { merge_after: [...typed] },
          keyedAttempt
        )
      );
      const alert = await screen.findByRole("alert");
      await waitFor(() => expect(alert.textContent).toBe(said));
      expect(alert, `${error.code} named a wire token`).not.toHaveTextContent(/_/u);
      expect(box.value, `${error.code} took the typed list out of the box`).toBe(typed.join(" "));
      // Dispatch changed neither list, and the rows still draw the issue's own.
      expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual(["CORE-4"]);
      expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocked_by))).toEqual(["CORE-3"]);
    }
  } finally {
    unmount();
    restore();
  }
});

test("a first merge order the repository's merge window does not enforce is refused in its row, with the typed list kept and no order written", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 0) });
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.merge_after }));
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    patchIssue.mockImplementationOnce(() => Promise.reject(UNAVAILABLE.error));
    await user.click(box);
    await user.paste(UNAVAILABLE.typed.join(" "));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { merge_after: [...UNAVAILABLE.typed] },
        keyedAttempt
      )
    );
    const alert = await within(detailsRow(PROPERTY_LABELS.merge_after)).findByRole("alert");
    await waitFor(() => expect(alert.textContent).toBe(UNAVAILABLE.said));
    expect(box.value, "the refusal took the typed list out of the box").toBe(
      UNAVAILABLE.typed.join(" ")
    );
    // Dispatch changed neither list, and the rows still draw the issue's own: none.
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual([]);
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocked_by))).toEqual([]);
  } finally {
    unmount();
    restore();
  }
});

// A closed issue takes the clearing of its merge order and no other list (409 ISSUE_CLOSED), so
// the editor of a closed issue says so in the page's own sentence, with the typed list still in
// the box for the reader to empty.
test("the merge-after editor of a closed issue says a list that is not empty is refused, and keeps it in the box", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi({
    ...issue,
    status: "done",
    closed_at: "2026-12-06T08:00:00Z",
    blocked_by: ["CORE-3"],
    merge_after: ["CORE-4"],
  });
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: mergeAfterControlName("CORE-1", 1) })
    );
    const box = (await screen.findByLabelText("Issues CORE-1 merges after")) as HTMLInputElement;
    patchIssue.mockImplementationOnce(() =>
      Promise.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "issue is closed" }))
    );
    await user.clear(box);
    await user.click(box);
    await user.paste("CORE-5");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_merge_after }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { merge_after: ["CORE-5"] },
        keyedAttempt
      )
    );
    const alert = await screen.findByRole("alert");
    await waitFor(() =>
      expect(alert.textContent).toBe(
        "A closed issue can only have its merge order cleared, so empty the box and save before you reopen the issue."
      )
    );
    expect(alert, "ISSUE_CLOSED named a wire token").not.toHaveTextContent(/_/u);
    expect(box.value, "ISSUE_CLOSED took the typed list out of the box").toBe("CORE-5");
    // Dispatch changed neither list, and the rows still draw the issue's own.
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_after))).toEqual(["CORE-4"]);
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocked_by))).toEqual(["CORE-3"]);
  } finally {
    unmount();
    restore();
  }
});

// A closed issue takes no write of the issues it waits on, so its Blocked by row draws no
// control, even where the issue holds a merge order, whose row draws one for its clearing.
test("the Blocked by row of a closed issue draws no control", async () => {
  const { restore } = stubIssueApi({
    ...issue,
    status: "done",
    closed_at: "2026-12-06T08:00:00Z",
    blocked_by: ["CORE-3"],
    merge_after: ["CORE-4"],
  });
  const { unmount } = renderDetails();

  try {
    // The row draws its control in the render that draws the issue it waits on.
    await screen.findByRole("link", { name: "CORE-3" });
    const blockedBy = detailsRow(PROPERTY_LABELS.blocked_by);
    expect(linkedKeys(blockedBy)).toEqual(["CORE-3"]);
    expect(
      within(blockedBy)
        .queryAllByRole("button")
        .map((control) => control.getAttribute("aria-label") ?? control.textContent),
      "a closed issue's Blocked by row draws a control"
    ).toEqual([]);
  } finally {
    unmount();
    restore();
  }
});

test("a child's row names what it merges after apart from what it waits on", () => {
  const child: IssueChild = {
    active_at: "2026-11-30T00:00:00Z",
    external_links: [],
    key: "CORE-2",
    merge_after: ["CORE-8", "CORE-9"],
    needs: ["CORE-7"],
    status: "todo",
    subtree_done: 0,
    subtree_total: 1,
    title: "Land after the others",
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={client}>
        <NoTooltips>
          <ChildIssueFacts child={child} />
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getByTestId("issue-child-blocked-by").textContent).toBe(" · Blocked by CORE-7");
    const order = screen.getByTestId("issue-child-merge-after");
    expect(order.textContent).toBe(" · Merges after CORE-8, CORE-9");
    expect(linkedKeys(order)).toEqual(["CORE-8", "CORE-9"]);
    expect(within(order).getByRole("link", { name: "CORE-8" })).toHaveAttribute(
      "href",
      "/issues/CORE-8"
    );
  } finally {
    view.unmount();
  }
});

test("Details lists the issues that merge after this one in Merges before, apart from Blocks, and reads it again on their event", async () => {
  const { getIssue, restore } = stubIssueApi({ ...issue, merge_before: ["CORE-5"] });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(
    referencesOfCore1([edgeInto("blocked_by", "CORE-6")])
  );
  const { queryClient, unmount } = renderDetails(OPEN_DRAWER);

  try {
    await waitFor(() =>
      expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_before))).toEqual(["CORE-5"])
    );
    await waitFor(() => expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocks))).toEqual(["CORE-6"]));

    // CORE-7 starts merging after CORE-1: the server names CORE-1 among the references its write
    // moved, and the feed hands that event to the refresh.
    getIssue.mockResolvedValue({ ...issue, merge_before: ["CORE-5", "CORE-7"] });
    const event = mergeOrderMoved("CORE-7", "CORE-1", 4);
    refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
    await waitFor(() =>
      expect(linkedKeys(detailsRow(PROPERTY_LABELS.merge_before))).toEqual(["CORE-5", "CORE-7"])
    );
    expect(linkedKeys(detailsRow(PROPERTY_LABELS.blocks))).toEqual(["CORE-6"]);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("an issue nothing merges after draws no Merges before row", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    // Blocks is drawn for every issue, so its row says Details has drawn.
    await waitFor(() => detailsRow(PROPERTY_LABELS.blocks));
    expect(
      screen.queryByText(PROPERTY_LABELS.merge_before, {
        exact: true,
        selector: "[data-page-chrome]",
      }),
      "Details drew a Merges before row for an issue nothing merges after"
    ).toBeNull();
  } finally {
    unmount();
    restore();
  }
});

test("Referenced by labels a merge_after edge as its own kind, apart from a blocked_by edge", async () => {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(
    referencesOfCore1([edgeInto("merge_after", "CORE-5"), edgeInto("blocked_by", "CORE-6")])
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ReferencedBy reference="dispatch://CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const panel = await screen.findByRole("region", { name: "Referenced by" });
    expect(
      await within(panel).findByRole("link", { name: "Merges after it · CORE-5" })
    ).toBeDefined();
    expect(within(panel).getByRole("link", { name: "Blocked issue · CORE-6" })).toBeDefined();
  } finally {
    view.unmount();
    getReferences.mockRestore();
  }
});

/** The `issue.updated` event of `key` whose write set its merge order to `target` alone, at `seq`
 *  in the feed: the payload as the server writes it - the issue after the write, flat, with what
 *  the write moved, and `target` named in `references_changed`, since the edge into it moved. */
function mergeOrderMoved(key: string, target: string, seq: number): DispatchEvent {
  const payload: Record<string, unknown> = {
    ancestors: [],
    blocked_by: [],
    changed: ["merge_after"],
    key,
    merge_after: [target],
    parent: null,
    project: "CORE",
    references_changed: [{ id: target, kind: "issue" }],
    status: "todo",
    title: `Land after ${target}`,
  };
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-11-30T00:00:00Z",
    id: seq + 8,
    issue_key: key,
    notify: true,
    payload,
    project: "CORE",
    seq,
    type: "issue.updated",
  } as DispatchEvent;
}

test("a write that moves an issue's merge order reads its own references again", () => {
  const event = mergeOrderMoved("CORE-1", "CORE-5", 5);
  expect(eventRefreshTargets(event, "alice")).toContainEqual({
    exact: true,
    queryKey: ["issue", "CORE-1", "references"],
  });
});
